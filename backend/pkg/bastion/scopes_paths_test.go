package bastion

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

// Paths chosen to be read as another place than the one they address. Nothing
// that is not plainly inside namespace a may carry the role held there.
func TestNoSpellingOfAPathCarriesARoleElsewhere(t *testing.T) {
	const get, post, del = http.MethodGet, http.MethodPost, http.MethodDelete
	h := newScopeHarness(t)
	view, edit := groups(db.K8sRoleView), groups(db.K8sRoleEdit, "payments")

	// wide holds view on the cluster and edit in a through a team; narrow holds
	// the same edit and view in b.
	calls := []struct {
		method, path string
		wide, narrow []string // nil is refused by kubemg
	}{
		{get, "/api/v1/namespaces/a/pods", edit, edit},
		{del, "/apis/apps/v1/namespaces/a/deployments", edit, edit},
		{del, "/apis/apps/v1/namespaces/b/deployments/web", view, view},
		// The namespace object itself belongs to the cluster.
		{get, "/api/v1/namespaces/a", view, nil},
		{del, "/api/v1/namespaces/a", view, nil},
		{del, "/api/v1/namespaces/a/", view, nil},
		{post, "/api/v1/namespaces", view, nil},
		// A list across namespaces, however it is narrowed.
		{get, "/api/v1/pods?fieldSelector=metadata.namespace%3Da", view, nil},
		{get, "/api/v1/pods?namespace=a", view, nil},
		// The old spellings are the namespace they name, and no other.
		{get, "/api/v1/watch/namespaces/a/pods", edit, edit},
		{get, "/api/v1/watch/namespaces/a/secrets?timeoutSeconds=1", edit, edit},
		{get, "/apis/apps/v1/watch/namespaces/a/deployments/web", edit, edit},
		{get, "/api/v1/watch/namespaces/b/pods", view, view},
		{get, "/api/v1/watch/namespaces/c/pods", view, nil},
		{get, "/api/v1/watch/pods", view, nil},
		{get, "/api/v1/watch/namespaces/a", view, nil},
		{get, "/api/v1/proxy/namespaces/a/services/web/x", edit, edit},
		{get, "/api/v1/proxy/namespaces/b/services/web/namespaces/a/pods", view, view},
		{get, "/api/v1/proxy/nodes/a/x", view, nil},
		// What kubectl auth can-i asks, with and without a namespace.
		{post, "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", view, nil},
		{post, "/apis/authorization.k8s.io/v1/selfsubjectrulesreviews", view, nil},
		{post, "/apis/authorization.k8s.io/v1/subjectaccessreviews", view, nil},
		{post, "/apis/authorization.k8s.io/v1/namespaces/a/localsubjectaccessreviews", edit, edit},
		{post, "/apis/authorization.k8s.io/v1/namespaces/b/localsubjectaccessreviews", view, view},
		// Cluster objects named like the namespace.
		{get, "/api/v1/nodes/a", view, nil},
		{del, "/apis/rbac.authorization.k8s.io/v1/clusterroles/a", view, nil},
		{get, "/logs/namespaces/a/pods", view, nil},
		{get, "/metrics", view, nil},
		// Names that only look like a.
		{get, "/api/v1/namespaces/A/pods", view, nil},
		{get, "/api/v1/namespaces/a,b/pods", view, nil},
		{get, "/api/v1/namespaces/a%20/pods", view, nil},
		{get, "/api/v1/namespaces/c/pods", view, nil},
	}

	own, team := directGrant(db.K8sRoleView, ""), teamGrant("payments", db.K8sRoleEdit, "a")
	narrow := directGrant(db.K8sRoleView, "b")
	for _, tc := range calls {
		for name, person := range map[string]struct {
			grants []db.UserClusterAccess
			want   []string
		}{
			"view and edit in a":   {[]db.UserClusterAccess{own, team}, tc.wide},
			"edit in a, view in b": {[]db.UserClusterAccess{team, narrow}, tc.narrow},
		} {
			h.hold(person.grants...)
			if got := h.call(wayKubectl, tc.method, tc.path); !slices.Equal(got, person.want) {
				t.Errorf("%s: %s %s was sent as %v, want %v", name, tc.method, tc.path, got, person.want)
			}
		}
	}
}

// A path the API server might read another way is refused, though a is in it.
func TestAPathReadTwoWaysIsRefusedWithSeveralGrants(t *testing.T) {
	h := newScopeHarness(t)
	h.hold(directGrant(db.K8sRoleView, "b"), teamGrant("payments", db.K8sRoleEdit, "a"))
	for _, path := range []string{
		"/api/v1/namespaces/a//pods",
		"/api/v1/namespaces/a/%2E%2E/b/pods",
		"/api/v1/namespaces/a%252F..%252Fb/pods",
		"/api/v1/namespaces/a%23/pods",
		"/api/v1/namespaces/b/pods%3Fx=/namespaces/a/pods",
		"/api/v1/namespaces/a%5C/pods",
	} {
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			resp := h.proxyRequest(method, "/api/v1/clusters/1/proxy"+path, h.token(h.user))
			if resp.StatusCode != http.StatusForbidden || len(h.agent.requests()) != 0 {
				t.Fatalf("%s %s: %d, and the cluster saw %+v", method, path, resp.StatusCode, h.agent.requests())
			}
		}
	}
}

// A person with one grant is sent as before the grants were kept apart: the role
// and the team of that grant wherever it reaches, and nothing where it does not.
func TestOneGrantIsSentAsItAlwaysWas(t *testing.T) {
	h := newScopeHarness(t)
	for _, role := range []string{db.K8sRoleView, db.K8sRoleEdit, db.K8sRoleClusterAdmin} {
		for _, scope := range []string{"", "a", "a,b"} {
			for _, grant := range []db.UserClusterAccess{directGrant(role, scope), teamGrant("payments", role, scope)} {
				h.hold(grant)
				names := grant.NamespaceList()
				for _, place := range []string{"", "a", "b", "c"} {
					want := groups(role)
					if len(grant.TeamGroups) > 0 {
						want = groups(role, "payments")
					}
					if len(names) > 0 && !slices.Contains(names, place) {
						want = nil
					}
					for _, way := range []string{wayKubectl, wayConsole} {
						if got := h.call(way, http.MethodDelete, podsIn(place)); !slices.Equal(got, want) {
							t.Fatalf("%s: %s in %q, called at %q: sent as %v, want %v", way, role, scope, place, got, want)
						}
					}
				}
			}
		}
	}
}

// unreadableGrants is a store whose accounts and clusters answer and whose
// grants do not.
type unreadableGrants struct{ *tunnelStore }

func (unreadableGrants) AccessForUser(context.Context, uint) (map[uint]db.UserClusterAccess, error) {
	return nil, errors.New("the database is away")
}

// Grants that cannot be read are no grants, and nothing reaches the cluster.
func TestGrantsThatCannotBeReadRefuseTheCall(t *testing.T) {
	h := newScopeHarness(t)
	h.hold(directGrant(db.K8sRoleClusterAdmin, ""))
	h.proxy.store = unreadableGrants{h.store}
	resp := h.proxyRequest(http.MethodGet, "/api/v1/clusters/1/proxy"+podsIn("a"), h.token(h.user))
	if resp.StatusCode != http.StatusInternalServerError || len(h.agent.requests()) != 0 {
		t.Fatalf("got %d, and the cluster saw %+v", resp.StatusCode, h.agent.requests())
	}
}
