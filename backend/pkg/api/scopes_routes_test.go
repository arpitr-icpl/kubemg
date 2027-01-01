package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

// A cluster with the built-in roles bound: view reads, and no Secrets.
func withBuiltInRoles(answer func(method, path string) string) func(role, method, path string) (int, string) {
	return func(role, method, path string) (int, string) {
		if role == db.K8sRoleView && (method != http.MethodGet || strings.HasSuffix(path, "/secrets")) {
			return http.StatusForbidden, `{"kind":"Status","code":403,"reason":"Forbidden","message":"view may not do that"}`
		}
		return http.StatusOK, answer(method, path)
	}
}

// A view over all namespaces is one read as the cluster-wide role, or one read
// per namespace as the role held in each.
func TestAllNamespacesIsReadAsTheRoleHeldForIt(t *testing.T) {
	env, _ := newRefusalEnv(t)
	cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
	agent := serveRoles(t, env, cluster, func(_, _ string) string { return `{"items":[]}` })
	for name, tc := range map[string]struct {
		own, inherited db.UserClusterAccess
		want           []string
	}{
		"first":  {grantOn("view", ""), grantOn("edit", "a"), []string{"view GET /api/v1/pods"}},
		"second": {grantOn("edit", "a"), grantOn("view", "b"), []string{"edit GET /api/v1/namespaces/a/pods", "view GET /api/v1/namespaces/b/pods"}},
		"third":  {grantOn("edit", ""), grantOn("view", "a"), []string{"edit GET /api/v1/pods"}},
	} {
		user := env.store.addUser(name, "pw", db.RoleUser)
		holdBoth(env, user, cluster, "team-"+name, tc.own, tc.inherited)
		rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/pods?all_namespaces=true", env.tokenFor(t, user), nil)
		if calls := agent.take(); rec.Code != http.StatusOK || !slices.Equal(calls, tc.want) {
			t.Errorf("%s: %d, sent %v, want %v", name, rec.Code, calls, tc.want)
		}
	}
}

// What was read during an elevation is not served once it has ended, though the
// entry itself is still fresh and nothing has swept the grant.
func TestAnAnswerReadDuringAnElevationEndsWithIt(t *testing.T) {
	probe := newCacheProbe(t, time.Hour, okPods)
	token := probe.tokenFor(t, 7)
	const path = "/api/v1/clusters/3/resources/pods?namespace=a"
	probe.store.access[7] = map[uint]db.UserClusterAccess{3: grantOn("view", "")}
	end := time.Now().Add(300 * time.Millisecond)
	probe.store.jitGrants = map[uint]map[uint]db.UserClusterAccess{7: {3: {
		UserID: 7, ClusterID: 3, K8sRole: "cluster-admin", Namespaces: "a", Source: db.GrantSourceJIT, ExpiresAt: &end,
	}}}

	probe.get(t, path, token, nil)
	probe.get(t, path, token, nil)
	if probe.calls != 1 && time.Now().Before(end) {
		t.Fatalf("read %d times during the elevation, want once", probe.calls)
	}
	before := probe.calls
	time.Sleep(time.Until(end) + 20*time.Millisecond)
	probe.get(t, path, token, nil)
	if probe.calls != before+1 {
		t.Fatal("an answer read during the elevation was served after it")
	}
}

// The scanner's findings cover every namespace, so they take cluster-admin over
// the cluster and not in one part of it.
func TestVulnerabilitiesNeedClusterAdminEverywhere(t *testing.T) {
	user := &db.User{ID: 1, SystemRole: db.SystemRoleUser}
	for name, tc := range map[string]struct {
		access db.UserClusterAccess
		want   bool
	}{
		"in one namespace only":        {db.MergeAccess(grantOn("view", ""), grantOn("cluster-admin", "a")), false},
		"edit everywhere, admin in a":  {db.MergeAccess(grantOn("cluster-admin", "a"), grantOn("edit", "")), false},
		"everywhere, and view in some": {db.MergeAccess(grantOn("cluster-admin", ""), grantOn("view", "a")), true},
	} {
		if got := vulnVisible(user, tc.access); got != tc.want {
			t.Errorf("%s: visible %v, want %v", name, got, tc.want)
		}
	}
}
