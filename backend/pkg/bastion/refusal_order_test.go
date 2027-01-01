package bastion

import (
	"context"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/guardrails"
)

// Four ways to ask one question: Refusal, which only asks, and Call, Watch and
// Handle, which make the call. Each has to give the refusals in the one order
// written out below, for every kind of access, and leave one row that says so.
// A dry answer that differs from the real one stops a Helm run half way, or stops
// one that would have been let through.
func TestEveryWayInGivesTheSameRefusal(t *testing.T) {
	snapshot, problems := guardrails.Compile([]db.GuardrailPolicy{
		{ID: 1, Name: "no deletes in b", Pattern: `^DELETE /api/v1/namespaces/b/`,
			Target: db.GuardrailTargetAPIRequest, Action: db.GuardrailActionBlock, Enabled: true},
		{ID: 2, Name: "watching secrets", Pattern: `/secrets`,
			Target: db.GuardrailTargetAPIRequest, Action: db.GuardrailActionWarn, Enabled: true},
		// It also covers what is refused for another reason first.
		{ID: 3, Name: "keep out", Pattern: `/namespaces/(kubemg-system|c)/pods`,
			Target: db.GuardrailTargetAPIRequest, Action: db.GuardrailActionBlock, Enabled: true},
	})
	if problems != nil {
		t.Fatal(problems)
	}
	h := newScopeHarness(t)
	engine := guardrails.New()
	engine.Store(snapshot)
	h.proxy.guard = engine
	h.proxy.SetAgentNamespaces("kubemg-system")
	cluster, _ := h.store.ClusterByID(context.Background(), 1)

	view, edit, admin := db.K8sRoleView, db.K8sRoleEdit, db.K8sRoleClusterAdmin
	people := map[string][]db.UserClusterAccess{
		"view":                       {directGrant(view, "")},
		"edit":                       {directGrant(edit, "")},
		"cluster-admin":              {directGrant(admin, "")},
		"edit in a":                  {directGrant(edit, "a")},
		"view, edit in a":            {directGrant(view, ""), teamGrant("payments", edit, "a")},
		"edit in a, view in b":       {directGrant(edit, "a"), directGrant(view, "b")},
		"edit, admin with the agent": {directGrant(edit, ""), directGrant(admin, "kubemg-system")},
		"admin in a, team in b":      {directGrant(admin, "a"), teamGrant("ops", view, "b")},
	}
	paths := []string{
		"/version", "/apis/apps/v1", "/api/v1/namespaces", "/api/v1/nodes/a", "/api/v1/secrets", "/api/v1/pods",
		"/api/v1/watch/secrets", "/apis/rbac.authorization.k8s.io/v1/clusterroles/x", "/api/v1/namespaces/kubemg-system",
	}
	for _, namespace := range []string{"a", "b", "c", "kubemg-system"} {
		paths = append(paths, "/api/v1/namespaces/"+namespace+"/pods", "/api/v1/namespaces/"+namespace+"/secrets/x",
			"/api/v1/watch/namespaces/"+namespace+"/pods", "/api/v1/namespaces/"+namespace+"/pods/web/exec?command=sh",
			"/api/v1/namespaces/"+namespace+"/configmaps/x?propagationPolicy=Background")
	}

	refusals, warned := map[string]int{}, 0
	for _, mode := range []string{"", db.ReadOnlyScopeAll} {
		h.setReadOnly(h.user, nil, mode)
		user, _ := h.store.UserByID(context.Background(), 10)
		for name, grants := range people {
			h.hold(grants...)
			held, _ := h.store.AccessForUser(context.Background(), 10)
			access, ok := db.EffectiveGrant(user, cluster, held, false, time.Now())
			if !ok {
				t.Fatalf("%s holds nothing", name)
			}
			for _, path := range paths {
				for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
					at := name + " (" + mode + "): " + method + " " + path

					// The order, one refusal at a time.
					parsed := ParsePath(path)
					here, want := grantForCall(access, method, parsed, path)
					why := "place"
					if want == "" {
						why, want = "read-only", readOnlyRefusal(here, method, path)
					}
					if want == "" {
						why, want = "agent", h.proxy.agentNamespaceRefusal(user, here, parsed)
					}
					policy := ""
					if want == "" {
						if decision := h.proxy.guardAPIRequest(1, method, path); decision != nil {
							policy = decision.Policy
							if decision.Blocked() {
								why, want = "guardrail", decision.Message()
							}
						}
					}
					if want != "" {
						refusals[why]++
					} else if policy != "" {
						warned++
					}

					check := func(way, said string, rows []Event) {
						t.Helper()
						if said != want {
							t.Errorf("%s: %s says %q, want %q", at, way, said, want)
						}
						if len(rows) != 1 {
							t.Fatalf("%s: %s left %d rows", at, way, len(rows))
						}
						row := rows[0]
						if (row.RefusedBy == RefusedByKubeMG) != (want != "") || row.GuardrailPolicy != policy ||
							row.Path != path || row.Method != method || row.Namespace != parsed.Namespace ||
							!slices.Equal(row.ImpersonatedGroups, ImpersonationGroups(here, cluster)) {
							t.Errorf("%s: %s recorded %+v", at, way, row)
						}
					}
					since := len(h.audit.events())
					added := func() []Event {
						rows := h.audit.events()[since:]
						since += len(rows)
						return rows
					}

					asked := h.proxy.Refusal(user, cluster, access, method, path)
					if rows := added(); len(rows) != 0 {
						t.Fatalf("%s: asking left a row: %+v", at, rows)
					}
					if said := message(asked); said != want {
						t.Errorf("%s: Refusal says %q, want %q", at, said, want)
					}
					_, err := h.proxy.Call(context.Background(), user, cluster, access, method, path, nil, nil)
					check("Call", refusedWith(err), added())
					if method == http.MethodGet {
						stream, err := h.proxy.Watch(context.Background(), user, cluster, access, path)
						if err == nil {
							stream.Close(nil)
						}
						check("Watch", refusedWith(err), added())
					}

					// kubectl's way refuses the same, and one thing more. A stream it
					// lets through has a row at each end, which other tests follow.
					if want == "" && clusterWideSecretRefusal(user, here, parsed) == "" &&
						(parsed.Subresource == "exec" || wantsBodyStream(parsed, path)) {
						continue
					}
					if want == "" {
						want = clusterWideSecretRefusal(user, here, parsed)
						if want != "" {
							refusals["every secret"]++
							policy = "" // Refused before the guardrails are asked.
						}
					}
					resp := h.proxyRequest(method, "/api/v1/clusters/1/proxy"+path, h.token(h.user))
					_, _ = io.Copy(io.Discard, resp.Body)
					waitFor(t, func() bool { return len(h.audit.events()) > since })
					rows := added()
					said := ""
					if rows[0].RefusedBy != "" {
						said = rows[0].Error
					}
					check("Handle", said, rows)
					if (resp.StatusCode == http.StatusForbidden) != (want != "") {
						t.Errorf("%s: Handle answered %d, want refused %v", at, resp.StatusCode, want != "")
					}
				}
			}
		}
	}
	for _, why := range []string{"place", "read-only", "agent", "guardrail", "every secret"} {
		if refusals[why] == 0 {
			t.Errorf("nothing was refused for %s, so it was not tested", why)
		}
	}
	if warned == 0 {
		t.Error("no guardrail warned")
	}
	t.Logf("refused %v, warned %d", refusals, warned)
}

func message(refused *CallError) string {
	if refused == nil {
		return ""
	}
	return refused.Message
}

// refusedWith is what a call was refused with, or "" when it was sent.
func refusedWith(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
