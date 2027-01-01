package api

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

// Two people with opposite roles in the same two namespaces, asking at once.
// Every call leaves with the role its own caller holds in its own namespace, and
// every answer is the caller's own, however the calls and the cache interleave.
func TestCallsAtOnceKeepTheirOwnRole(t *testing.T) {
	env, _ := newRefusalEnv(t)
	cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
	dana := env.store.addUser("dana", "pw", db.RoleUser)
	erin := env.store.addUser("erin", "pw", db.RoleUser)
	holdBoth(env, dana, cluster, "one", grantOn("edit", "a"), grantOn("view", "b"))
	holdBoth(env, erin, cluster, "two", grantOn("view", "a"), grantOn("edit", "b"))
	agent := serveCluster(t, env, cluster, withBuiltInRoles(func(_, _ string) string { return `{"items":[]}` }))

	type ask struct {
		token, namespace string
		status           int
	}
	asks := []ask{
		{env.tokenFor(t, dana), "a", http.StatusOK},
		{env.tokenFor(t, dana), "b", http.StatusForbidden},
		{env.tokenFor(t, erin), "a", http.StatusForbidden},
		{env.tokenFor(t, erin), "b", http.StatusOK},
	}
	var calls sync.WaitGroup
	for range 25 {
		for _, one := range asks {
			calls.Go(func() {
				rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(cluster.ID)+
					"/resources/secrets?namespace="+one.namespace, one.token, nil)
				if rec.Code != one.status {
					t.Errorf("secrets in %s: got %d, want %d (%s)", one.namespace, rec.Code, one.status, rec.Body.String())
				}
			})
		}
	}
	calls.Wait()

	sent := agent.take()
	for _, namespace := range []string{"a", "b"} {
		for _, role := range []string{"edit", "view"} {
			if !slices.Contains(sent, role+" GET /api/v1/namespaces/"+namespace+"/secrets") {
				t.Errorf("nothing was read in %s as %s: %v", namespace, role, sent)
			}
		}
	}
	if slices.ContainsFunc(sent, func(call string) bool { return !strings.HasSuffix(call, "/secrets") }) {
		t.Errorf("sent %v", sent)
	}
}
