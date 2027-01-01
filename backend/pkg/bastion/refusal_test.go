package bastion

import (
	"net/http"
	"testing"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/guardrails"
)

// Refusal answers for a call nobody has made: as Call would, with no record of
// it and none of the caller's rate used.
func TestRefusalAsksWithoutCalling(t *testing.T) {
	snapshot, err := guardrails.Compile([]db.GuardrailPolicy{{ID: 1, Name: "keep out", Pattern: `^DELETE .*/configmaps/x`,
		Target: db.GuardrailTargetAPIRequest, Action: db.GuardrailActionBlock, Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	engine := guardrails.New()
	engine.Store(snapshot)
	audit := &recordingAuditor{}
	limiter := NewRateLimiter(RateLimit{PerSecond: 1, Burst: 1})
	p := NewProxy(ProxyOptions{Registry: NewRegistry(), Auditor: audit, Guard: engine, RateLimit: limiter,
		AgentNamespaces: []string{"kubemg-system"}})
	user, cluster := &db.User{ID: 4, Username: "dana"}, &db.Cluster{ID: 9, Name: "edge"}
	edit := db.UserClusterAccess{K8sRole: db.K8sRoleEdit}
	inA := db.UserClusterAccess{K8sRole: db.K8sRoleEdit, Namespaces: "a"}
	readOnly := db.UserClusterAccess{K8sRole: db.K8sRoleView, ReadOnly: &db.ReadOnlyLimit{Mode: true}}

	for _, tc := range []struct {
		name         string
		grant        db.UserClusterAccess
		method, path string
		refused      bool
	}{
		{"allowed", edit, http.MethodPost, "/api/v1/namespaces/a/configmaps", false},
		{"the agent's namespace", edit, http.MethodPost, "/api/v1/namespaces/kubemg-system/configmaps", true},
		{"outside the scope", inA, http.MethodPost, "/api/v1/namespaces/b/configmaps", true},
		{"cluster-scoped for a scope", inA, http.MethodPost, "/api/v1/namespaces", true},
		{"a path read two ways", edit, http.MethodDelete, "/api/v1/namespaces/a/../b/configmaps/y", true},
		{"read-only", readOnly, http.MethodPost, "/api/v1/namespaces/a/configmaps", true},
		{"a guardrail", edit, http.MethodDelete, "/api/v1/namespaces/a/configmaps/x?propagationPolicy=Background", true},
	} {
		asked := p.Refusal(user, cluster, tc.grant, tc.method, tc.path)
		if (asked != nil) != tc.refused || (asked != nil && (asked.Status != http.StatusForbidden || asked.Message == "")) {
			t.Errorf("%s: %+v, want refused %v", tc.name, asked, tc.refused)
		}
		if len(audit.events()) != 0 || len(limiter.buckets) != 0 {
			t.Fatalf("%s: asking left %d records and %d rate buckets", tc.name, len(audit.events()), len(limiter.buckets))
		}
		if !tc.refused {
			continue
		}
		if _, err := p.Call(t.Context(), user, cluster, tc.grant, tc.method, tc.path, nil, nil); err == nil || err.Error() != asked.Message {
			t.Errorf("%s: Call says %v, Refusal %q", tc.name, err, asked.Message)
		}
		audit.mu.Lock()
		audit.events_ = nil
		audit.mu.Unlock()
	}
}
