package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

const day = 24 * time.Hour

// certificate is a Certificate as the API server sends one. A zero offset leaves
// the time out.
func certificate(namespace, name string, now time.Time, expiry, renewal time.Duration, ready string) map[string]any {
	status := map[string]any{}
	if expiry != 0 {
		status["notAfter"] = now.Add(expiry).UTC().Format(time.RFC3339)
	}
	if renewal != 0 {
		status["renewalTime"] = now.Add(renewal).UTC().Format(time.RFC3339)
	}
	if ready != "" {
		status["conditions"] = []any{
			map[string]any{"type": "Issuing", "status": "True", "message": "not this one"},
			map[string]any{"type": "Ready", "status": ready, "message": "the issuer said " + ready},
		}
	}
	return map[string]any{
		"metadata": map[string]any{"namespace": namespace, "name": name},
		"spec": map[string]any{
			"dnsNames":   []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com"},
			"secretName": "tls-of-" + name,
			"issuerRef":  map[string]any{"name": "letsencrypt", "kind": "ClusterIssuer"},
		},
		"status": status,
	}
}

func TestCertificateState(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) *time.Time {
		if offset == 0 {
			return nil
		}
		moment := now.Add(offset)
		return &moment
	}
	for _, test := range []struct {
		name            string
		expiry, renewal time.Duration
		ready           string
		want            string
	}{
		{"healthy, far away", 80 * day, 50 * day, "True", certFine},
		{"in the window, renews first", 20 * day, 5 * day, "True", certRenews},
		{"in the window, no renewal planned", 20 * day, 0, "True", certExpiring},
		{"renewal planned for after the expiry", 20 * day, 21 * day, "True", certExpiring},
		{"far away with no renewal planned", 300 * day, 0, "True", certFine},
		{"renewal a few hours overdue", 29 * day, -5 * time.Hour, "True", certRenews},
		{"renewal two days overdue, still Ready", 28 * day, -2 * day, "True", certRenewalLate},
		{"late says more than not ready", 28 * day, -2 * day, "False", certRenewalLate},
		// A certificate that lives an hour: a day's grace would outlast it.
		{"short-lived, renewal just due", 19 * time.Minute, -time.Minute, "True", certRenews},
		{"short-lived, renewal overdue", 12 * time.Minute, -8 * time.Minute, "True", certRenewalLate},
		{"expired though cert-manager says Ready", -time.Minute, -30 * day, "True", certExpired},
		{"expires this very moment", 1, 0, "True", certExpiring},
		{"valid but not ready", 80 * day, 50 * day, "False", certNotReady},
		{"ready unknown", 80 * day, 50 * day, "Unknown", certNotReady},
		{"never issued", 0, 0, "False", certNotReady},
		{"no status at all", 0, 0, "", certNotReady},
		{"says ready with nothing issued", 0, 0, "True", certNotReady},
	} {
		t.Run(test.name, func(t *testing.T) {
			var object certificateObject
			object.Status.NotAfter, object.Status.RenewalTime = at(test.expiry), at(test.renewal)
			if test.ready != "" {
				object.Status.Conditions = append(object.Status.Conditions, struct {
					Type    string `json:"type"`
					Status  string `json:"status"`
					Message string `json:"message"`
				}{Type: "Ready", Status: test.ready})
			}
			if got := certificateState(object, now, 30*day); got != test.want {
				t.Errorf("state = %s, want %s", got, test.want)
			}
		})
	}
}

type certificatesAnswer struct {
	Available bool              `json:"available"`
	Reason    string            `json:"reason"`
	Scoped    bool              `json:"scoped"`
	Truncated bool              `json:"truncated"`
	Total     int               `json:"total"`
	Counts    map[string]int    `json:"counts"`
	Items     []certificateLine `json:"items"`
}

func certificatesEnv(t *testing.T, answer func(string, url.Values) (int, any)) (*testEnv, *scriptedAgent, string, func(...string) string) {
	t.Helper()
	env := newTestEnv(t)
	cluster := env.store.addAgentCluster("edge", db.EnvProd, "kmg_agent")
	agent := attachAgent(t, env, cluster, answer)
	token := func(namespaces ...string) string {
		user := env.store.addUser(fmt.Sprintf("dev%d", len(namespaces)), "pw", db.RoleUser)
		env.store.grant(user.ID, cluster.ID, db.K8sRoleView, namespaces)
		return env.tokenFor(t, user)
	}
	return env, agent, "/api/v1/clusters/" + itoa(cluster.ID) + "/resources/certificates?all_namespaces=true", token
}

func TestCertificatesAreCountedAndSortedByNeed(t *testing.T) {
	now := time.Now()
	env, agent, path, token := certificatesEnv(t, func(string, url.Values) (int, any) {
		return 200, map[string]any{"items": []any{
			certificate("a", "fine", now, 80*day, 50*day, "True"),
			certificate("a", "renews", now, 20*day, 5*day, "True"),
			certificate("a", "pending", now, 0, 0, "False"),
			certificate("a", "gone", now, -day, -30*day, "True"),
			certificate("a", "manual", now, 20*day, 0, "True"),
		}}
	})
	rec := env.do(t, http.MethodGet, path, token(), nil)
	got := decode[certificatesAnswer](t, rec)
	names := []string{}
	for _, item := range got.Items {
		names = append(names, item.Name)
	}
	if strings.Join(names, " ") != "gone pending manual renews" {
		t.Fatalf("order = %v", names)
	}
	if !got.Available || got.Scoped || got.Total != 5 || got.Counts[certFine] != 1 || got.Counts[certRenews] != 1 {
		t.Fatalf("%+v", got)
	}
	if pending := got.Items[1]; pending.Message != "the issuer said False" || pending.NotAfter != nil {
		t.Fatalf("pending = %+v", pending)
	}
	if first := got.Items[0]; len(first.Names) != 3 || first.NameCount != 4 || first.Issuer != "letsencrypt" {
		t.Fatalf("names = %+v", first)
	}
	// Neither read nor named: the Secret is where the private key is.
	for _, asked := range agent.paths() {
		if strings.Contains(asked, "secrets") {
			t.Fatalf("a Secret was read: %s", asked)
		}
	}
	if strings.Contains(rec.Body.String(), "tls-of-") {
		t.Fatalf("the answer names a Secret: %s", rec.Body.String())
	}
}

func TestCertificatesStayInsideTheGrant(t *testing.T) {
	now := time.Now()
	env, agent, path, token := certificatesEnv(t, func(path string, _ url.Values) (int, any) {
		namespace := strings.Split(path, "/")[5]
		return 200, map[string]any{"items": []any{certificate(namespace, "web", now, 20*day, 0, "True")}}
	})
	got := decode[certificatesAnswer](t, env.do(t, http.MethodGet, path, token("team-a", "team-b"), nil))
	if !got.Scoped || got.Total != 2 {
		t.Fatalf("%+v", got)
	}
	want := "/apis/cert-manager.io/v1/namespaces/team-a/certificates /apis/cert-manager.io/v1/namespaces/team-b/certificates"
	if asked := strings.Join(agent.paths(), " "); asked != want {
		t.Fatalf("asked %s", asked)
	}
}

// Not being able to look is never "nothing is about to expire".
func TestCertificatesThatCannotBeReadAreUnavailable(t *testing.T) {
	for _, test := range []struct {
		status int
		reason string
	}{{404, "cert-manager is not installed"}, {403, "certificates is forbidden"}} {
		env, _, path, token := certificatesEnv(t, func(string, url.Values) (int, any) {
			return test.status, map[string]any{"message": "certificates is forbidden"}
		})
		rec := env.do(t, http.MethodGet, path, token(), nil)
		got := decode[certificatesAnswer](t, rec)
		if rec.Code != 200 || got.Available || !strings.Contains(got.Reason, test.reason) {
			t.Errorf("%d: %d %+v", test.status, rec.Code, got)
		}
	}
	env, _, path, token := certificatesEnv(t, func(string, url.Values) (int, any) { return 500, map[string]any{} })
	if rec := env.do(t, http.MethodGet, path, token(), nil); rec.Code == 200 {
		t.Errorf("a failing cluster answered 200: %s", rec.Body.String())
	}
}

// A list cut short says so, whatever the part that was read looks like.
func TestCertificatesReadInPartSaySo(t *testing.T) {
	now := time.Now()
	env, _, path, token := certificatesEnv(t, func(_ string, query url.Values) (int, any) {
		if query.Get("continue") != "" {
			return 410, map[string]any{}
		}
		return 200, map[string]any{
			"metadata": map[string]any{"continue": "next"},
			"items":    []any{certificate("a", "fine", now, 80*day, 50*day, "True")},
		}
	})
	got := decode[certificatesAnswer](t, env.do(t, http.MethodGet, path, token(), nil))
	if !got.Truncated || got.Total != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestCertificatesRefusesAnotherWindow(t *testing.T) {
	env, _, path, token := certificatesEnv(t, emptyCluster)
	if rec := env.do(t, http.MethodGet, path+"&days=31", token(), nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
}
