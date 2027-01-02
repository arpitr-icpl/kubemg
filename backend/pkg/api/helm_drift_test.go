package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
)

/*
 * What is pinned here is the promise a drift check makes: an object is in sync
 * only when it was read and compared. Every way a read can fail has to come out
 * as unknown, with its reason, and never as no drift.
 *
 * The cluster is a table of answers throughout; nothing here ran against a real
 * API server.
 */

// driftTable answers GETs from a table, several at a time.
type driftTable struct {
	mu      sync.Mutex
	answers map[string]func() (int, string, error)
	asked   []string
	// busy and most count reads in flight.
	busy, most int
}

func (f *driftTable) get(path string) (int, []byte, error) {
	f.mu.Lock()
	f.asked = append(f.asked, path)
	f.busy++
	f.most = max(f.most, f.busy)
	answer, ok := f.answers[path]
	f.mu.Unlock()
	time.Sleep(time.Millisecond)
	defer func() {
		f.mu.Lock()
		f.busy--
		f.mu.Unlock()
	}()
	if !ok {
		return http.StatusNotFound, []byte(driftNotFound), nil
	}
	status, body, err := answer()
	return status, []byte(body), err
}

func (f *driftTable) set(path string, status int, body string) {
	f.answers[path] = func() (int, string, error) { return status, body, nil }
}

const (
	driftNotFound = `{"kind":"Status","reason":"NotFound","message":"configmaps \"a\" not found"}`
	driftCoreAPI  = `{"resources":[{"name":"configmaps","kind":"ConfigMap","namespaced":true},
		{"name":"namespaces","kind":"Namespace","namespaced":false},
		{"name":"secrets","kind":"Secret","namespaced":true}]}`
	driftBatchAPI = `{"resources":[{"name":"jobs","kind":"Job","namespaced":true}]}`
	mapPath       = "/api/v1/namespaces/shop/configmaps/"
)

func newDriftTable() *driftTable {
	f := &driftTable{answers: map[string]func() (int, string, error){}}
	f.set("/api/v1", 200, driftCoreAPI)
	f.set("/apis/batch/v1", 200, driftBatchAPI)
	return f
}

func configMap(name, value string) string {
	return fmt.Sprintf(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":%q,"namespace":"shop"},"data":{"k":%q}}`, name, value)
}

func stored(revision int, status, manifest string) helmStoredRevision {
	return helmStoredRevision{revision: revision, secret: map[string]any{}, release: map[string]any{
		"name": "web", "namespace": "shop", "version": float64(revision),
		"info":     map[string]any{"status": status},
		"chart":    map[string]any{"metadata": map[string]any{"name": "web", "version": "1.0.0"}},
		"manifest": manifest,
	}}
}

func checkOne(f *driftTable, namespaces []string, revisions ...helmStoredRevision) helmDriftReport {
	return newHelmDriftCheck(f, namespaces).release("shop", revisions)
}

func TestHelmDriftStatuses(t *testing.T) {
	one := "---\n" + configMap("a", "1") + "\n"
	two := one + "---\n" + configMap("b", "1") + "\n"
	job := "---\napiVersion: batch/v1\nkind: Job\nmetadata: {name: j}\nspec: {ttlSecondsAfterFinished: 5}\n"

	tests := []struct {
		name       string
		manifest   string
		namespaces []string
		cluster    func(f *driftTable)
		status     string
		objects    string
		reason     string
	}{
		{"everything read and equal", two, nil, func(f *driftTable) {
			f.set(mapPath+"a", 200, configMap("a", "1"))
			f.set(mapPath+"b", 200, configMap("b", "1"))
		}, driftInSync, "a in_sync, b in_sync", ""},
		{"a changed value", one, nil, func(f *driftTable) {
			f.set(mapPath+"a", 200, configMap("a", "2"))
		}, driftDrifted, "a drifted", ""},
		{"an added key", one, nil, func(f *driftTable) {
			f.set(mapPath+"a", 200, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a"},"data":{"k":"1","x":"2"}}`)
		}, driftExtra, "a extra", ""},
		{"an object that is gone", one, nil, func(*driftTable) {}, driftDrifted, "a drifted absent", ""},
		{"a job that deleted itself", job, nil, func(*driftTable) {}, driftInSync, "j in_sync absent", "deleted after it finishes"},
		{"a refused read", two, nil, func(f *driftTable) {
			f.set(mapPath+"a", 200, configMap("a", "1"))
			f.set(mapPath+"b", 403, `{"message":"configmaps is forbidden"}`)
		}, driftUnknown, "a in_sync, b unknown", "configmaps is forbidden"},
		{"drift outranks unknown", two, nil, func(f *driftTable) {
			f.set(mapPath+"a", 200, configMap("a", "2"))
			f.set(mapPath+"b", 500, `{}`)
		}, driftDrifted, "a drifted, b unknown", "returned 500"},
		{"a tunnel that dropped", one, nil, func(f *driftTable) {
			f.answers[mapPath+"a"] = func() (int, string, error) { return 0, "", bastion.ErrTunnelClosed }
		}, driftUnknown, "a unknown", "could not be reached"},
		{"an answer that is too large", one, nil, func(f *driftTable) {
			f.answers[mapPath+"a"] = func() (int, string, error) {
				return 0, "", &bastion.CallError{Status: 502, Message: "the response is too large"}
			}
		}, driftUnknown, "a unknown", "too large"},
		{"a 404 that is not the API server's", one, nil, func(f *driftTable) {
			f.set(mapPath+"a", 404, "404 page not found")
		}, driftUnknown, "a unknown", "returned 404"},
		{"an answer that is not an object", one, nil, func(f *driftTable) {
			f.set(mapPath+"a", 200, `<html>`)
		}, driftUnknown, "a unknown", "could not be compared"},
		{"an API version that is gone", one, nil, func(f *driftTable) {
			f.set("/api/v1", 404, `{}`)
		}, driftUnknown, "a unknown", "does not serve v1"},
		{"discovery that failed", one, nil, func(f *driftTable) {
			f.set("/api/v1", 503, `{"message":"try later"}`)
		}, driftUnknown, "a unknown", "try later"},
		{"a kind that is not served", "---\napiVersion: v1\nkind: Widget\nmetadata: {name: w}\n", nil,
			func(*driftTable) {}, driftUnknown, "w unknown", "does not serve Widget"},
		{"a template nobody can read", one + "---\n# Source: web/templates/x.yaml\nkind: [\n", nil, func(f *driftTable) {
			f.set(mapPath+"a", 200, configMap("a", "1"))
		}, driftUnknown, "a in_sync, web/templates/x.yaml unknown", "could not be read"},
		{"outside the grant", "---\napiVersion: v1\nkind: Namespace\nmetadata: {name: zone}\n", []string{"shop"},
			func(*driftTable) {}, driftUnknown, "zone unknown", "outside the namespaces"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newDriftTable()
			tt.cluster(f)
			report := checkOne(f, tt.namespaces, stored(1, "deployed", tt.manifest))
			var objects, reasons []string
			for _, o := range report.Objects {
				line := o.Name + " " + o.Status
				if o.Absent {
					line += " absent"
				}
				objects = append(objects, line)
				reasons = append(reasons, o.Reason)
			}
			if got := strings.Join(objects, ", "); report.Status != tt.status || got != tt.objects {
				t.Errorf("%s: %s, want %s: %s", report.Status, got, tt.status, tt.objects)
			}
			if !strings.Contains(strings.Join(reasons, " "), tt.reason) {
				t.Errorf("reasons %q, want %q", reasons, tt.reason)
			}
			if tt.namespaces != nil && len(f.asked) != 1 {
				t.Errorf("an object outside the grant was asked for: %q", f.asked)
			}
		})
	}
}

func TestHelmDriftPicksTheRevisionThatSucceeded(t *testing.T) {
	older, newer := "---\n"+configMap("a", "1"), "---\n"+configMap("a", "2")
	failed := func(s helmStoredRevision) helmStoredRevision {
		s.release["info"].(map[string]any)["description"] = "Upgrade failed: ConfigMap/a"
		return s
	}
	bare := stored(1, "deployed", "")
	delete(bare.release, "manifest")

	tests := map[string]struct {
		revisions []helmStoredRevision
		compared  int
		status    string
		notices   int
	}{
		"the newest":                     {[]helmStoredRevision{stored(2, "deployed", older), stored(1, "superseded", newer)}, 2, driftInSync, 0},
		"a failed upgrade by Helm":       {[]helmStoredRevision{stored(2, "failed", newer), stored(1, "deployed", older)}, 1, driftInSync, 1},
		"a failed upgrade by KubeMG":     {[]helmStoredRevision{failed(stored(3, "failed", newer)), failed(stored(2, "superseded", newer)), stored(1, "superseded", older)}, 1, driftInSync, 1},
		"an upgrade that is running":     {[]helmStoredRevision{stored(2, "pending-upgrade", newer), stored(1, "deployed", older)}, 1, driftInSync, 1},
		"a failed install":               {[]helmStoredRevision{stored(1, "failed", older)}, 0, driftUnknown, 1},
		"an uninstalled release":         {[]helmStoredRevision{stored(2, "uninstalled", older), stored(1, "superseded", older)}, 0, driftUnknown, 1},
		"a release without its manifest": {[]helmStoredRevision{bare}, 1, driftUnknown, 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newDriftTable()
			f.set(mapPath+"a", 200, configMap("a", "1"))
			report := checkOne(f, nil, tt.revisions...)
			if report.ComparedRevision != tt.compared || report.Status != tt.status || len(report.Notices) != tt.notices {
				t.Errorf("revision %d, %s, %q", report.ComparedRevision, report.Status, report.Notices)
			}
		})
	}
}

func TestHelmDriftOptionsComeFromTheReleaseSecret(t *testing.T) {
	entry := func(name, at string) map[string]any { return map[string]any{"manager": name, "time": at} }
	revision := stored(1, "deployed", "")
	revision.release["apply_method"] = "ssa"
	revision.secret["metadata"] = map[string]any{"managedFields": []any{
		entry("helm", "2026-05-01T10:00:00Z"), entry("helm", "2026-05-01T10:02:00Z"),
		entry("kubectl-label", "2026-05-09T10:00:00Z"),
	}}
	opts := helmDriftOptions(revision)
	if !opts.ServerSide || opts.Gateway || !opts.Written.Equal(time.Date(2026, 5, 1, 10, 2, 0, 0, time.UTC)) {
		t.Errorf("got %+v", opts)
	}
	revision.secret["metadata"] = map[string]any{"managedFields": []any{entry("Go-http-client", "2026-05-01T10:00:00Z")}}
	if opts = helmDriftOptions(revision); !opts.Gateway {
		t.Errorf("a release KubeMG wrote is not known as one: %+v", opts)
	}
}

// One release must not take the agent for itself, however large it is.
func TestHelmDriftBoundsItsReads(t *testing.T) {
	f := newDriftTable()
	var manifest strings.Builder
	for i := 0; i < maxDriftObjects+3; i++ {
		name := fmt.Sprintf("m%d", i)
		manifest.WriteString("---\n" + configMap(name, "1") + "\n")
		f.set(mapPath+name, 200, configMap(name, "1"))
	}
	report := checkOne(f, nil, stored(1, "deployed", manifest.String()))
	if f.most > helmDriftReads || len(f.asked) != maxDriftObjects+1 {
		t.Errorf("%d reads, %d at once", len(f.asked), f.most)
	}
	if report.Status != driftUnknown || report.Counts.Unknown != 3 || report.Counts.InSync != maxDriftObjects {
		t.Errorf("%s %+v", report.Status, report.Counts)
	}
}

// The whole path: the route, the caller's impersonated tunnel, the answer.
func TestShowHelmReleaseDrift(t *testing.T) {
	env := newTestEnv(t)
	user := env.store.addUser("dana", "secret123", "user")
	cluster := env.store.addAgentCluster("edge", "dev", "agent-token")
	env.store.grant(user.ID, cluster.ID, "edit", []string{"shop"})

	manifest := "---\n" + configMap("a", "1") + "\n---\n" +
		`{"apiVersion":"v1","kind":"Secret","metadata":{"name":"s"},"data":{"password":"aHVudGVyMg=="}}` + "\n"
	release := stored(1, "deployed", manifest).release
	agent := attachAgent(t, env, cluster, func(path string, query url.Values) (int, any) {
		switch path {
		case "/api/v1/namespaces/shop/secrets":
			if query.Get("labelSelector") != "owner=helm,name=web" {
				return 400, "{}"
			}
			return 200, map[string]any{"items": []any{map[string]any{
				"metadata": map[string]any{"managedFields": []any{
					map[string]any{"manager": "helm", "time": "2026-05-01T10:00:00Z"},
				}},
				"data": map[string]any{"release": helmSecretData(t, release)},
			}}}
		case "/api/v1":
			return 200, driftCoreAPI
		case mapPath + "a":
			return 200, configMap("a", "1")
		case "/api/v1/namespaces/shop/secrets/s":
			return 200, `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"s"},"data":{"password":"c3dvcmRmaXNo"}}`
		}
		return 404, driftNotFound
	})

	write := driftWrite("2026-05-02T10:00:00Z", "dana", "secrets", "s")
	write.UserID, write.ClusterID = user.ID, cluster.ID
	other := driftWrite("2026-05-03T10:00:00Z", "somebody-else", "secrets", "s")
	other.UserID, other.ClusterID = user.ID+1, cluster.ID
	env.store.audit = append(env.store.audit, write, other)

	rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(cluster.ID)+
		"/resources/helm/releases/web/drift?namespace=shop", env.tokenFor(t, user), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	report := decode[helmDriftReport](t, rec)
	if report.Status != driftDrifted || report.Counts.Changed != 1 || report.Counts.InSync != 1 {
		t.Errorf("got %s %+v", report.Status, report.Counts)
	}
	if change := report.Objects[1].Change; change == nil || change.Username != "dana" {
		t.Errorf("their own change is not named: %+v", change)
	}
	// Neither a credential nor what a colleague did, which the trail would refuse.
	for _, secret := range []string{"somebody-else", "hunter2", "aHVudGVyMg", "swordfish", "c3dvcmRmaXNo", "manifest"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("%q is in the answer: %s", secret, rec.Body.String())
		}
	}
	agent.mu.Lock()
	defer agent.mu.Unlock()
	for _, request := range agent.asked {
		if request.Method != http.MethodGet {
			t.Errorf("a drift check sent %s %s", request.Method, request.Path)
		}
		if !strings.Contains(fmt.Sprint(request), "dana") {
			t.Errorf("a read was not the caller's own: %+v", request)
		}
	}
}

func TestHelmDriftRefusesAnotherNamespace(t *testing.T) {
	env := newTestEnv(t)
	user := env.store.addUser("dana", "secret123", "user")
	cluster := env.store.addAgentCluster("edge", "dev", "agent-token")
	env.store.grant(user.ID, cluster.ID, "edit", []string{"shop"})
	rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(cluster.ID)+
		"/resources/helm/releases/web/drift?namespace=other", env.tokenFor(t, user), nil)
	if rec.Code != http.StatusForbidden {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

// A failure the gateway reports in its own words keeps them.
func TestHelmDriftSaysWhyDiscoveryFailed(t *testing.T) {
	f := newDriftTable()
	f.answers["/api/v1"] = func() (int, string, error) { return 0, "", errors.New("boom") }
	report := checkOne(f, nil, stored(1, "deployed", "---\n"+configMap("a", "1")))
	if report.Status != driftUnknown || report.Objects[0].Reason != "the cluster could not be reached" {
		t.Errorf("got %+v", report)
	}
}
