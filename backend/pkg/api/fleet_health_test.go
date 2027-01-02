package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/observability"
)

type healthAnswer struct {
	Scoped  bool                       `json:"scoped"`
	Volumes observability.VolumeHealth `json:"volumes"`
	Alerts  observability.AlertHealth  `json:"alerts"`
}

// withPrometheus registers a metrics source answering one fixed vector, and
// returns the queries it was asked.
func (a alertingEnv) withPrometheus(t *testing.T, status int, body string) func() []string {
	t.Helper()
	var mu sync.Mutex
	asked := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Query().Get("query"))
		mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	_ = a.env.store.PutObservabilitySource(t.Context(), &db.ObservabilitySource{
		ClusterID: a.cluster.ID, Kind: db.SourceMetrics, Provider: db.ProviderPrometheus,
		AccessMode: db.AccessDirect, URL: server.URL, AuthMode: db.AuthNone, Enabled: true,
	})
	return func() []string { mu.Lock(); defer mu.Unlock(); return asked }
}

const oneReportingVolume = `{"status":"success","data":{"resultType":"vector","result":[
 {"metric":{"kubemg_health":"reporting"},"value":[1,"1"]}]}}`

func TestHealthIsNarrowedToTheGrant(t *testing.T) {
	a := newAlertingEnv(t, true)
	asked := a.withPrometheus(t, http.StatusOK, oneReportingVolume)
	scoped := a.user(t, "dev", db.K8sRoleView, "team-a")
	admin := a.env.tokenFor(t, a.env.store.addUser("admin", "pw", db.RoleAdmin))

	got := decode[healthAnswer](t, a.env.do(t, http.MethodGet, a.url("/observability/health"), scoped, nil))
	if !got.Scoped || got.Alerts.Critical != 0 || got.Alerts.Warning != 2 || got.Volumes.State != observability.HealthClear {
		t.Fatalf("scoped: %+v", got)
	}
	if queries := asked(); len(queries) != 1 || !strings.Contains(queries[0], `namespace=~"team-a"`) {
		t.Fatalf("the scoped caller's query: %v", queries)
	}

	got = decode[healthAnswer](t, a.env.do(t, http.MethodGet, a.url("/observability/health"), admin, nil))
	if got.Scoped || got.Alerts.Critical != 1 || got.Alerts.Warning != 2 {
		t.Fatalf("admin: %+v", got)
	}
}

func TestHealthIsRefusedWithoutAGrant(t *testing.T) {
	a := newAlertingEnv(t, true)
	stranger := a.env.tokenFor(t, a.env.store.addUser("stranger", "pw", db.RoleUser))
	rec := a.env.do(t, http.MethodGet, a.url("/observability/health"), stranger, nil)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
}

// A missing source is an ordinary answer, and no row in the trail.
func TestHealthWithoutSourcesIsUnknown(t *testing.T) {
	a := newAlertingEnv(t, false)
	token := a.user(t, "dev", db.K8sRoleView, "team-a")
	rec := a.env.do(t, http.MethodGet, a.url("/observability/health"), token, nil)
	got := decode[healthAnswer](t, rec)
	if rec.Code != http.StatusOK || got.Volumes.State != observability.HealthUnknown || got.Volumes.Reason == "" ||
		got.Alerts.State != observability.HealthUnknown || got.Alerts.Reason == "" {
		t.Fatalf("%d %+v", rec.Code, got)
	}
	if rows := len(a.auditor.all()); rows != 0 {
		t.Fatalf("%d rows recorded for a page that was only opened", rows)
	}
}

// One half that fails leaves the other standing.
func TestHealthHalvesAnswerForThemselves(t *testing.T) {
	a := newAlertingEnv(t, true)
	a.withPrometheus(t, http.StatusServiceUnavailable, "starting up")
	admin := a.env.tokenFor(t, a.env.store.addUser("admin", "pw", db.RoleAdmin))
	got := decode[healthAnswer](t, a.env.do(t, http.MethodGet, a.url("/observability/health"), admin, nil))
	if got.Volumes.State != observability.HealthUnknown || !strings.Contains(got.Volumes.Reason, "503") {
		t.Fatalf("volumes: %+v", got.Volumes)
	}
	if got.Alerts.State != observability.HealthProblem {
		t.Fatalf("alerts: %+v", got.Alerts)
	}
}
