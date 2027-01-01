package bastion

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/guardrails"
)

// The spellings a Kubernetes client used before a watch was a query and a proxy
// a subresource. The API server still takes the word off the front and
// authorizes the call where the rest of the path points.

func TestParsePathReadsTheOlderSpellings(t *testing.T) {
	for path, want := range map[string]APIPath{
		"/api/v1/watch/secrets":                            {Resource: "secrets", Legacy: "watch"},
		"/api/v1/watch/namespaces/a/secrets?watch=0":       {Namespace: "a", Resource: "secrets", Legacy: "watch"},
		"/api/v1/watch/namespaces/a/secrets/db":            {Namespace: "a", Resource: "secrets", Name: "db", Legacy: "watch"},
		"/api/v1/watch/namespaces/a":                       {Resource: "namespaces", Name: "a", Legacy: "watch"},
		"/api/v1/watch/namespaces":                         {Resource: "namespaces", Legacy: "watch"},
		"/apis/apps/v1/watch/namespaces/a/deployments/web": {Namespace: "a", Resource: "deployments", Name: "web", Legacy: "watch"},
		"/apis/apps/v1/watch/deployments":                  {Resource: "deployments", Legacy: "watch"},
		"/api/v1/proxy/namespaces/a/pods/web/x/y":          {Namespace: "a", Resource: "pods", Name: "web", Subresource: "proxy", Legacy: "proxy"},
		"/api/v1/proxy/nodes/n1":                           {Resource: "nodes", Name: "n1", Subresource: "proxy", Legacy: "proxy"},
		"/api/v1/redirect/namespaces/a/services/web":       {Namespace: "a", Resource: "services", Name: "web", Subresource: "redirect", Legacy: "redirect"},

		// Not one of them: a resource, a namespace or an object with the word for
		// its name.
		"/apis/example.com/v1/watch":               {Resource: "watch"},
		"/apis/example.com/v1/redirect/x":          {Resource: "redirect", Name: "x"},
		"/api/v1/namespaces/watch/pods":            {Namespace: "watch", Resource: "pods"},
		"/api/v1/namespaces/a/configmaps/watch":    {Namespace: "a", Resource: "configmaps", Name: "watch"},
		"/api/v1/namespaces/a/services/web/proxy/": {Namespace: "a", Resource: "services", Name: "web", Subresource: "proxy"},
	} {
		if got := ParsePath(path); got != want {
			t.Errorf("ParsePath(%q) = %+v, want %+v", path, got, want)
		}
	}
}

func TestCurrentSpelling(t *testing.T) {
	for path, want := range map[string]string{
		"/api/v1/watch/namespaces/a/secrets":      "/api/v1/namespaces/a/secrets?watch=true",
		"/apis/apps/v1/watch/deployments?limit=1": "/apis/apps/v1/deployments?limit=1&watch=true",
		"/api/v1/proxy/namespaces/a/pods/web/x/y": "/api/v1/namespaces/a/pods/web/proxy/x/y",
		"/api/v1/proxy/nodes/n1/run?a=b":          "/api/v1/nodes/n1/proxy/run?a=b",
		"/api/v1/proxy/pods":                      "/api/v1/pods/proxy",
		"/api/v1/namespaces/a/pods?watch=true":    "/api/v1/namespaces/a/pods?watch=true",
		"/version":                                "/version",
	} {
		if got := currentSpelling(path); got != want {
			t.Errorf("currentSpelling(%q) = %q, want %q", path, got, want)
		}
	}
}

// The proxied half of an old proxy path may say proxy again. That must not end
// the check of the segments that address the object.
func TestAnOlderProxyPathIsCheckedToItsEnd(t *testing.T) {
	for _, path := range []string{
		"/api/v1/proxy/namespaces/proxy/%70ods/x",
		"/api/v1/proxy/namespaces/proxy/../kube-system/pods/x",
		"/api/v1/watch/namespaces/a%2F..%2Fb/pods",
	} {
		if ambiguousPath(path) == "" {
			t.Errorf("%s was accepted", path)
		}
	}
}

// Both refusals in agentns.go hold for every spelling, and so does the row: it
// names the verb, namespace, resource and object the cluster acted on.
func TestAnOlderSpellingMeetsTheSameRefusals(t *testing.T) {
	const own, open = "/api/v1/namespaces/kubemg-system", "/api/v1/namespaces/a"
	h := newScopeHarness(t)
	h.proxy.SetAgentNamespaces("kubemg-system")
	edit, admin := groups(db.K8sRoleEdit), groups(db.K8sRoleClusterAdmin)

	for _, tc := range []struct {
		path                            string
		reachable                       bool // by edit on the whole cluster
		verb, namespace, resource, name string
	}{
		{own + "/secrets", false, "list", "kubemg-system", "secrets", ""},
		{"/api/v1/secrets", false, "list", "", "secrets", ""},
		{"/api/v1/watch/secrets?timeoutSeconds=1", false, "watch", "", "secrets", ""},
		{"/api/v1/watch/namespaces/kubemg-system/secrets?timeoutSeconds=1", false, "watch", "kubemg-system", "secrets", ""},
		{"/api/v1/watch/namespaces/kubemg-system/secrets/kubemg-agent", false, "watch", "kubemg-system", "secrets", "kubemg-agent"},
		{"/api/v1/watch/namespaces/kubemg-system/pods", false, "watch", "kubemg-system", "pods", ""},
		{"/apis/apps/v1/watch/namespaces/kubemg-system/deployments", false, "watch", "kubemg-system", "deployments", ""},
		{"/api/v1/proxy/namespaces/kubemg-system/pods/kubemg-agent/x", false, "get", "kubemg-system", "pods", "kubemg-agent"},
		{"/api/v1/redirect/namespaces/kubemg-system/pods/kubemg-agent", false, "get", "kubemg-system", "pods", "kubemg-agent"},
		{open + "/secrets?watch=true", true, "watch", "a", "secrets", ""},
		{"/api/v1/watch/namespaces/a/secrets", true, "watch", "a", "secrets", ""},
		{"/api/v1/watch/namespaces/a/secrets/db", true, "watch", "a", "secrets", "db"},
		{"/api/v1/watch/pods", true, "watch", "", "pods", ""},
	} {
		check := func(role string, want []string) {
			t.Helper()
			h.hold(directGrant(role, ""))
			if got := h.call(wayKubectl, http.MethodGet, tc.path); !slices.Equal(got, want) {
				t.Errorf("%s as %s: sent as %v, want %v", tc.path, role, got, want)
			}
			rows := h.audit.events()
			row := rows[len(rows)-1]
			if row.Verb != tc.verb || row.Namespace != tc.namespace || row.Resource != tc.resource || row.Name != tc.name {
				t.Errorf("%s as %s: recorded %s %q %s %q", tc.path, role, row.Verb, row.Namespace, row.Resource, row.Name)
			}
		}
		if tc.reachable {
			check(db.K8sRoleEdit, edit)
		} else {
			check(db.K8sRoleEdit, nil)
		}
		check(db.K8sRoleClusterAdmin, admin)
	}
}

// An old watch is a body that keeps arriving, for a named object too. Taken for
// a bounded read it would be buffered until it timed out.
func TestAnOlderWatchIsCarriedAsAStream(t *testing.T) {
	h := newScopeHarness(t)
	h.hold(directGrant(db.K8sRoleView, "a"))
	for _, path := range []string{"/api/v1/watch/namespaces/a/pods", "/api/v1/watch/namespaces/a/pods/web"} {
		opens := len(h.agent.streamOpens())
		h.call(wayKubectl, http.MethodGet, path)
		if len(h.agent.streamOpens()) != opens+1 {
			t.Errorf("%s was not opened as a stream", path)
		}
	}
}

func TestAGuardrailHoldsForAnOlderSpelling(t *testing.T) {
	snapshot, problems := guardrails.Compile([]db.GuardrailPolicy{{
		Name: "no-secret-watch", Enabled: true, Target: db.GuardrailTargetAPIRequest, Action: db.GuardrailActionBlock,
		Pattern: `^GET /api/v1/namespaces/[^/]+/secrets`,
	}})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	engine := guardrails.New()
	engine.Store(snapshot)
	proxy := &Proxy{guard: engine}
	if !proxy.guardAPIRequest(1, http.MethodGet, "/api/v1/watch/namespaces/a/secrets").Blocked() {
		t.Error("the older spelling stepped around the rule")
	}
	if decision := proxy.guardAPIRequest(1, http.MethodGet, "/api/v1/watch/namespaces/a/pods"); decision != nil {
		t.Errorf("a call the rule does not name matched it: %s", strings.TrimSpace(decision.Message()))
	}
}
