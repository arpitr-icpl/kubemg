package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/observability"
)

/*
 * The background check. What is pinned is what would go wrong quietly: a read
 * nobody asked for, a cluster that could not be read shown as in sync, a result
 * shown to somebody the service identity must not read for.
 */

func secretPage(t *testing.T, cont string, revisions ...helmStoredRevision) string {
	t.Helper()
	items := []any{}
	for _, r := range revisions {
		info := r.release["info"].(map[string]any)
		items = append(items, map[string]any{
			"metadata": map[string]any{
				"namespace": r.release["namespace"],
				"labels":    map[string]any{"name": r.release["name"], "status": info["status"]},
			},
			"data": map[string]any{"release": helmSecretData(t, r.release)},
		})
	}
	return string(mustJSON(t, map[string]any{"metadata": map[string]any{"continue": cont}, "items": items}))
}

func named(name string, r helmStoredRevision) helmStoredRevision {
	r.release["name"] = name
	return r
}

const unfinishedStatuses = "failed,pending-install,pending-upgrade,pending-rollback"

func helmPage(path string, size int, cont string) string { return pagedPath(path, size, cont) }

// fleetTable is a cluster with two objects, one of them changed, and no release.
func fleetTable(t *testing.T) *driftTable {
	f := newDriftTable()
	f.set(mapPath+"a", 200, configMap("a", "1"))
	f.set(mapPath+"b", 200, configMap("b", "changed"))
	f.set(helmPage(helmStatusPath(unfinishedStatuses), helmPageSize, ""), 200, secretPage(t, ""))
	return f
}

func summary(rows []db.HelmDriftRelease) string {
	var out []string
	for _, row := range rows {
		out = append(out, fmt.Sprintf("%s@%d/%d %s %v", row.Name, row.ComparedRevision, row.Revision, row.Status, row.Drifted))
	}
	return strings.Join(out, "; ")
}

func TestCheckClusterHelmDrift(t *testing.T) {
	a, b := "---\n"+configMap("a", "1"), "---\n"+configMap("b", "1")
	deployed := helmStatusPath("deployed")
	f := fleetTable(t)
	f.set(helmPage(helmStatusPath(unfinishedStatuses), helmPageSize, ""), 200, secretPage(t, "",
		named("half", stored(3, "failed", a)), named("lost", stored(2, "failed", a))))
	// Two pages, and one release with a run that failed after its last good one.
	f.set(helmPage(deployed, helmPageSize, ""), 200, secretPage(t, "next",
		named("api", stored(4, "deployed", a)), named("half", stored(2, "deployed", b))))
	f.set(helmPage(deployed, helmPageSize, "next"), 200, secretPage(t, "", named("web", stored(1, "deployed", b))))
	// One with nothing marked deployed, whose history holds the last good one.
	f.set(helmPage(helmSecretsPath("shop", "lost"), helmPageSize, ""), 200, secretPage(t, "",
		named("lost", stored(1, "superseded", a)), named("lost", stored(2, "failed", a))))

	rows, err := checkClusterHelmDrift(f)
	if err != nil {
		t.Fatal(err)
	}
	want := "api@4/4 in_sync []; half@2/3 drifted [ConfigMap/b]; lost@1/2 in_sync []; web@1/1 drifted [ConfigMap/b]"
	if got := summary(rows); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
	discoveries := 0
	for _, path := range f.asked {
		if path == "/api/v1" {
			discoveries++
		}
	}
	if discoveries != 1 {
		t.Errorf("discovery was read %d times", discoveries)
	}
}

func TestCheckClusterHelmDriftPaging(t *testing.T) {
	deployed := helmStatusPath("deployed")
	page := secretPage(t, "", named("api", stored(1, "deployed", "---\n"+configMap("a", "1"))))

	t.Run("a page that is too large is halved", func(t *testing.T) {
		f := fleetTable(t)
		f.answers[helmPage(deployed, helmPageSize, "")] = func() (int, string, error) { return 0, "", tooLarge(t) }
		f.set(helmPage(deployed, helmPageSize/2, ""), 200, page)
		if rows, err := checkClusterHelmDrift(f); err != nil || len(rows) != 1 {
			t.Errorf("%v %s", err, summary(rows))
		}
	})
	t.Run("a list that expired is started again", func(t *testing.T) {
		f := fleetTable(t)
		f.set(helmPage(deployed, helmPageSize, ""), 200,
			secretPage(t, "old", named("api", stored(1, "deployed", "---\n"+configMap("a", "1")))))
		calls := 0
		f.answers[helmPage(deployed, helmPageSize, "old")] = func() (int, string, error) {
			if calls++; calls == 1 {
				return 410, `{}`, nil
			}
			return 200, secretPage(t, "", named("web", stored(1, "deployed", "---\n"+configMap("a", "1")))), nil
		}
		if rows, err := checkClusterHelmDrift(f); err != nil || len(rows) != 2 {
			t.Errorf("%v %s", err, summary(rows))
		}
	})
	for name, answer := range map[string]func() (int, string, error){
		"refused":    func() (int, string, error) { return 403, `{"message":"secrets is forbidden"}`, nil },
		"dropped":    func() (int, string, error) { return 0, "", bastion.ErrTunnelClosed },
		"unreadable": func() (int, string, error) { return 200, `<html>`, nil },
	} {
		t.Run("a list that is "+name+" fails the check", func(t *testing.T) {
			f := fleetTable(t)
			f.answers[helmPage(deployed, helmPageSize, "")] = answer
			if rows, err := checkClusterHelmDrift(f); err == nil {
				t.Errorf("no error, got %q", summary(rows))
			}
		})
	}
}

// tooLarge is the gateway's own error for an answer past its limit.
func tooLarge(t *testing.T) error {
	t.Helper()
	err := error(&bastion.CallError{Status: http.StatusBadGateway, Message: "too large", TooLarge: true})
	if !bastion.IsResponseTooLarge(err) {
		t.Fatal("this is not how the gateway says too large")
	}
	return err
}

func driftWatch(store Store, now *time.Time, hours int, read func(id uint) (trafficReader, bool)) *helmDriftWatch {
	return &helmDriftWatch{
		store:    store,
		interval: func(context.Context) time.Duration { return time.Duration(hours) * time.Hour },
		reader:   func(_ context.Context, cluster *db.Cluster) (trafficReader, bool) { return read(cluster.ID) },
		lease:    func(context.Context) bool { return true },
		rules:    func() []db.AlarmRule { return nil },
		observe:  func(observability.Signal) {},

		keepsEveryWrite: func(context.Context) bool { return true },
		log:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:             func() time.Time { return *now },
	}
}

func TestHelmDriftWatchReadsOnlyWhatIsDue(t *testing.T) {
	env := newTestEnv(t)
	cluster := env.store.addAgentCluster("edge", "dev", "agent-token")
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	reads, online := 0, true
	read := func(uint) (trafficReader, bool) {
		if !online {
			return nil, false
		}
		reads++
		f := fleetTable(t)
		f.set(helmPage(helmStatusPath("deployed"), helmPageSize, ""), 200,
			secretPage(t, "", named("web", stored(1, "deployed", "---\n"+configMap("b", "1")))))
		return f, true
	}
	pass := func(watch *helmDriftWatch) int {
		reads = 0
		watch.tick(context.Background())
		return reads
	}

	if off := driftWatch(env.store, &now, 0, read); pass(off) != 0 {
		t.Error("a cluster was read with the check off")
	}
	refused := driftWatch(env.store, &now, 6, read)
	refused.lease = func(context.Context) bool { return false }
	if pass(refused) != 0 {
		t.Error("a cluster was read without the lease")
	}

	watch := driftWatch(env.store, &now, 6, read)
	if pass(watch) == 0 {
		t.Fatal("a cluster never checked is due")
	}
	now = now.Add(5 * time.Hour)
	if pass(watch) != 0 {
		t.Error("read again before it was due")
	}
	now = now.Add(time.Hour)
	online = false
	pass(watch)
	row := env.store.driftClusters[cluster.ID]
	if row.Message == "" || row.CheckedAt == nil || len(env.store.driftReleases[cluster.ID]) != 1 {
		t.Errorf("an offline cluster did not keep its last answer, as a failure: %+v", row)
	}
	online = true
	now = now.Add(helmDriftRetry)
	if pass(watch) == 0 || env.store.driftClusters[cluster.ID].Message != "" {
		t.Error("a cluster that came back was not tried again")
	}
}

// A tunnel that drops during the check is a failed check: its half an answer
// must not replace a whole one.
func TestHelmDriftWatchThrowsAwayHalfACheck(t *testing.T) {
	env := newTestEnv(t)
	cluster := env.store.addAgentCluster("edge", "dev", "agent-token")
	now := time.Now().UTC()
	asked := 0
	watch := driftWatch(env.store, &now, 1, func(uint) (trafficReader, bool) {
		asked++
		f := fleetTable(t)
		f.set(helmPage(helmStatusPath("deployed"), helmPageSize, ""), 200,
			secretPage(t, "", named("web", stored(1, "deployed", "---\n"+configMap("a", "1")))))
		f.answers[mapPath+"a"] = func() (int, string, error) { return 0, "", errors.New("closed") }
		return f, asked == 1
	})
	watch.tick(context.Background())
	if row := env.store.driftClusters[cluster.ID]; row.Message == "" || row.CheckedAt != nil {
		t.Errorf("got %+v", row)
	}
}

type helmDriftPage struct {
	CheckHours int                    `json:"check_hours"`
	Clusters   []helmDriftClusterView `json:"clusters"`
	Releases   []helmDriftReleaseView `json:"releases"`
}

func TestListHelmDrift(t *testing.T) {
	env := newTestEnv(t)
	admin := env.store.addUser("admin", "secret123", "admin")
	owner := env.store.addUser("owner", "secret123", "user")
	scoped := env.store.addUser("scoped", "secret123", "user")
	viewer := env.store.addUser("viewer", "secret123", "user")
	cluster := env.store.addAgentCluster("edge", "dev", "agent-token")
	env.store.grant(owner.ID, cluster.ID, db.K8sRoleClusterAdmin, nil)
	env.store.grant(scoped.ID, cluster.ID, db.K8sRoleClusterAdmin, []string{"shop"})
	env.store.grant(viewer.ID, cluster.ID, db.K8sRoleView, nil)

	ask := func(user *db.User) helmDriftPage {
		t.Helper()
		rec := env.do(t, http.MethodGet, "/api/v1/helm/drift", env.tokenFor(t, user), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		return decode[helmDriftPage](t, rec)
	}
	stands := func(name string, page helmDriftPage, current bool, status string) {
		t.Helper()
		if len(page.Clusters) != 1 || page.Clusters[0].Current != current || (page.Clusters[0].Reason == "") != current {
			t.Errorf("%s: clusters %+v", name, page.Clusters)
		}
		if status == "" && len(page.Releases) != 0 || status != "" && (len(page.Releases) != 1 || page.Releases[0].Status != status) {
			t.Errorf("%s: releases %+v", name, page.Releases)
		}
	}

	stands("off and never checked", ask(admin), false, "")
	rec := env.do(t, http.MethodPut, "/api/v1/settings", env.tokenFor(t, admin), map[string]any{"helm_drift_check_hours": 6})
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	row := db.HelmDriftRelease{Namespace: "shop", Name: "web", Status: driftInSync, Drifted: []string{}}
	ctx := context.Background()
	_ = env.store.ReplaceHelmDrift(ctx, cluster.ID, time.Now(), []db.HelmDriftRelease{row})
	stands("administrator", ask(admin), true, driftInSync)
	stands("cluster admin", ask(owner), true, driftInSync)
	stands("cluster admin of a namespace", ask(scoped), false, "")
	stands("viewer", ask(viewer), false, "")

	_ = env.store.RecordHelmDriftFailure(ctx, cluster.ID, time.Now(), "the agent is not connected")
	page := ask(admin)
	stands("after a failure", page, false, driftUnknown)
	if page.Releases[0].LastStatus != driftInSync {
		t.Errorf("the last known answer is lost: %+v", page.Releases[0])
	}
	_ = env.store.ReplaceHelmDrift(ctx, cluster.ID, time.Now().Add(-13*time.Hour), []db.HelmDriftRelease{row})
	stands("a result nobody has renewed", ask(admin), false, driftUnknown)
}

func TestHelmDriftCheckHoursAreBounded(t *testing.T) {
	env := newTestEnv(t)
	token := env.tokenFor(t, env.store.addUser("admin", "secret123", "admin"))
	for hours, want := range map[int]int{0: 200, 1: 200, 168: 200, 169: 400, -1: 400} {
		rec := env.do(t, http.MethodPut, "/api/v1/settings", token, map[string]any{"helm_drift_check_hours": hours})
		if rec.Code != want {
			t.Errorf("%d hours: %d %s", hours, rec.Code, rec.Body.String())
		}
	}
}

// Through the gateway, as the service identity and with GET alone.
func TestHelmDriftServiceReaderIsReadOnlyAndNamed(t *testing.T) {
	s := &server{}
	env := newTestEnvWith(t, func(opts *Options) { s.proxy = opts.Proxy })
	cluster := env.store.addAgentCluster("edge", "dev", "agent-token")
	agent := attachAgent(t, env, cluster, func(path string, _ url.Values) (int, any) {
		if path == "/api/v1/secrets" {
			return 200, `{"items":[]}`
		}
		return 404, driftNotFound
	})
	read := helmDriftServiceReader{s: s, ctx: context.Background(), cluster: cluster}
	if _, err := checkClusterHelmDrift(read); err != nil {
		t.Fatal(err)
	}
	agent.mu.Lock()
	defer agent.mu.Unlock()
	if len(agent.asked) != 2 {
		t.Errorf("an empty cluster took %d reads", len(agent.asked))
	}
	for _, request := range agent.asked {
		if request.Method != http.MethodGet || !strings.Contains(fmt.Sprint(request), helmDriftReaderUser) {
			t.Errorf("got %+v", request)
		}
	}
}
