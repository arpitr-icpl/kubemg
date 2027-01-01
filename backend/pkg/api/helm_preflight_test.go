package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/guardrails"
	"github.com/kubemg/kubemg/backend/pkg/helm"
)

// newAgentNamespaceEnv is newRefusalEnv with the agent installed in namespace.
func newAgentNamespaceEnv(t *testing.T, namespace string) (*testEnv, *recordingAuditor) {
	t.Helper()
	auditor := &recordingAuditor{}
	env := newTestEnvWith(t, func(opts *Options) {
		opts.Auditor = auditor
		opts.Proxy = bastion.NewProxy(bastion.ProxyOptions{
			Store:           opts.Store.(bastion.ProxyStore),
			Registry:        opts.Bastion.Registry(),
			Auditor:         auditor,
			Guard:           opts.Guardrails,
			AgentNamespaces: []string{namespace},
		})
	})
	return env, auditor
}

// block makes one blocking guardrail the only one.
func block(t *testing.T, env *testEnv, pattern string) {
	t.Helper()
	snapshot, err := guardrails.Compile([]db.GuardrailPolicy{{ID: 1, Name: "keep out", Pattern: pattern,
		Target: db.GuardrailTargetAPIRequest, Action: db.GuardrailActionBlock, Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	env.guard.Store(snapshot)
}

type helmOp struct {
	name, method, path string
	body               any
}

func helmInstallOf(namespace string, create bool) map[string]any {
	return map[string]any{"repository": "charts", "chart": "web", "version": "1.0.0", "name": "web",
		"namespace": namespace, "create_namespace": create}
}

// helmOps is every operation that writes a release.
var helmOps = []helmOp{
	{"install", http.MethodPost, "", helmInstallOf("a", false)},
	{"install into a new namespace", http.MethodPost, "", helmInstallOf("new", true)},
	{"upgrade", http.MethodPost, "/shop/upgrade?namespace=a", map[string]any{"reuse_values": true}},
	{"values", http.MethodPut, "/shop/values?namespace=a", map[string]any{"yaml": "size: 2\n"}},
	{"rollback", http.MethodPost, "/shop/rollback?namespace=a", map[string]any{"revision": 1}},
	{"uninstall", http.MethodDelete, "/shop?namespace=a", nil},
}

// runHelm runs one operation as somebody with edit on the whole cluster, over a
// release whose revisions are first and second. A chart to install renders first.
func runHelm(t *testing.T, env *testEnv, op helmOp, first, second string,
	answer func(method, path string) (int, string, bool),
) (code int, body string, sent []string) {
	t.Helper()
	cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
	user := env.store.addUser("dana", "pw", db.RoleUser)
	env.store.grant(user.ID, cluster.ID, "edit", nil)
	serveChart(t, env, first)
	answers := helmAnswers(t, first, second)
	if op.path == "" {
		answers = helmAnswers(t)
	}
	agent := serveCluster(t, env, cluster, func(_, method, path string) (int, string) {
		if answer != nil {
			if status, body, ok := answer(method, path); ok {
				return status, body
			}
		}
		if method == http.MethodGet && path == "/api/v1/namespaces/new" {
			return http.StatusNotFound, `{"kind":"Status","code":404,"message":"not found"}`
		}
		return http.StatusOK, answers(method, path)
	})
	rec := env.do(t, op.method, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/helm/releases"+op.path, env.tokenFor(t, user), op.body)
	return rec.Code, rec.Body.String(), writes(agent.take())
}

// What KubeMG itself will refuse is known before the run starts, whatever the
// role, so it is said before the first write. One refusal is recorded, for the
// request; none of the calls that were never made is.
func TestHelmAsksForKubeMGsOwnRefusalsFirst(t *testing.T) {
	here, both := configMapIn("here", "a"), configMapIn("here", "a")+configMapIn("there", "b")
	for _, stop := range []struct {
		name, agentNamespace, pattern, says string
	}{
		{"the agent's namespace", "b", "", "namespace b is where KubeMG's agent runs"},
		{"a guardrail on one object", "kubemg-system", `^(POST|PUT|DELETE) /api/v1/namespaces/b/configmaps`, "keep out"},
		{"a guardrail on reading it", "kubemg-system", `/api/v1/namespaces/b/configmaps`, "keep out"},
	} {
		for _, op := range append(slices.Clone(helmOps),
			helmOp{"rollback that removes it", http.MethodPost, "/shop/rollback?namespace=a", map[string]any{"revision": 1}}) {
			t.Run(stop.name+"/"+op.name, func(t *testing.T) {
				env, auditor := newAgentNamespaceEnv(t, stop.agentNamespace)
				if stop.pattern != "" {
					block(t, env, stop.pattern)
				}
				first := both
				if op.name == "rollback that removes it" {
					first = here
				}
				code, body, sent := runHelm(t, env, op, first, both, nil)
				if code != http.StatusForbidden || !strings.Contains(body, "nothing was changed: ") ||
					!strings.Contains(body, stop.says) || !strings.Contains(body, "there") || len(sent) != 0 {
					t.Fatalf("got %d, wrote %v, want 403 naming the object and nothing written: %s", code, sent, body)
				}
				if guarded := strings.Contains(body, `"guardrail_blocked":true`); guarded != (stop.pattern != "") {
					t.Errorf("guardrail_blocked is %v: %s", guarded, body)
				}
				refused := 0
				for _, event := range auditor.all() {
					if event.RefusedBy == bastion.RefusedByKubeMG {
						refused++
					}
					if event.Method != http.MethodGet && !strings.Contains(event.Path, "/helm/releases") {
						t.Errorf("recorded a call nobody made: %s %s", event.Method, event.Path)
					}
				}
				if refused != 1 {
					t.Errorf("%d refusals recorded, want the request's own", refused)
				}
			})
		}
	}
}

// The release's record is a write like the others.
func TestHelmAsksAboutTheReleaseRecordFirst(t *testing.T) {
	manifest := configMapIn("here", "a")
	for pattern, ops := range map[string][]string{
		`^POST /api/v1/namespaces/[^/]+/secrets`:   {"install", "install into a new namespace", "upgrade", "values", "rollback"},
		`^PUT /api/v1/namespaces/[^/]+/secrets`:    {"upgrade", "values", "rollback"},
		`^DELETE /api/v1/namespaces/[^/]+/secrets`: {"uninstall"},
		`^POST /api/v1/namespaces$`:                {"install into a new namespace"},
	} {
		for _, op := range helmOps {
			if !slices.Contains(ops, op.name) {
				continue
			}
			t.Run(op.name+pattern, func(t *testing.T) {
				env, _ := newRefusalEnv(t)
				block(t, env, pattern)
				code, body, sent := runHelm(t, env, op, manifest, manifest, nil)
				if code != http.StatusForbidden || !strings.Contains(body, "nothing was changed: ") || len(sent) != 0 {
					t.Fatalf("got %d, wrote %v: %s", code, sent, body)
				}
			})
		}
	}
}

// Values on a release that carries no chart are two writes and no plan.
func TestValuesWithoutAChartAreCheckedFirst(t *testing.T) {
	env, _ := newRefusalEnv(t)
	block(t, env, `^PUT /api/v1/namespaces/a/secrets`)
	stored := `{"items":[{"metadata":{"name":"sh.helm.release.v1.shop.v1","namespace":"a","labels":{"owner":"helm","name":"shop"}},` +
		`"data":{"release":"` + helmSecretData(t, map[string]any{"name": "shop", "namespace": "a", "version": 1,
		"info": map[string]any{"status": "deployed"}}) + `"}}]}`
	code, body, sent := runHelm(t, env, helmOps[3], configMapIn("here", "a"), "", func(method, path string) (int, string, bool) {
		return http.StatusOK, stored, method == http.MethodGet && path == "/api/v1/namespaces/a/secrets"
	})
	if code != http.StatusForbidden || !strings.Contains(body, "nothing was changed: ") || len(sent) != 0 {
		t.Fatalf("got %d, wrote %v: %s", code, sent, body)
	}
}

// A guardrail stops the run only for a write the run would make: not for a
// create of an object that is there, nor for an object that would not change.
func TestAGuardrailOnAWriteThatIsNotNeededDoesNotStopHelm(t *testing.T) {
	manifest := configMapIn("here", "a") + configMapIn("there", "b")
	objects, err := helm.ManifestObjects(strings.TrimPrefix(manifest, "---\n"), "a")
	if err != nil || len(objects) != 2 {
		t.Fatalf("%d objects, %v", len(objects), err)
	}
	live, err := helm.ThreeWayMerge(nil, helm.WithOwnership(objects[1].Document, "shop", "a"), helm.WithOwnership(objects[1].Document, "shop", "a"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, pattern string
		live          string
		status        int
		refused       bool
	}{
		{"create blocked, object there", `^POST /api/v1/namespaces/b/configmaps`, `{}`, 200, false},
		{"create blocked, object absent", `^POST /api/v1/namespaces/b/configmaps`, `{}`, 404, true},
		{"update blocked, object absent", `^PUT /api/v1/namespaces/b/configmaps`, `{}`, 404, false},
		{"update blocked, object the same", `^PUT /api/v1/namespaces/b/configmaps`, string(live), 200, false},
		{"update blocked, object differs", `^PUT /api/v1/namespaces/b/configmaps`, `{}`, 200, true},
		{"update blocked, object unreadable", `^PUT /api/v1/namespaces/b/configmaps`, `{}`, 500, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := newRefusalEnv(t)
			block(t, env, tc.pattern)
			code, body, sent := runHelm(t, env, helmOps[2], manifest, manifest, func(method, path string) (int, string, bool) {
				return tc.status, tc.live, method == http.MethodGet && path == "/api/v1/namespaces/b/configmaps/there"
			})
			if tc.refused && (code != http.StatusForbidden || len(sent) != 0) {
				t.Fatalf("got %d, wrote %v, want 403 and nothing: %s", code, sent, body)
			}
			if !tc.refused && (code != http.StatusOK || !strings.Contains(body, `"applied":true`)) {
				t.Fatalf("got %d, wrote %v, want it done: %s", code, sent, body)
			}
		})
	}
}

// A namespace the install made is still there when the install is refused, and
// the answer says so.
func TestARefusedInstallNamesTheNamespaceItCreated(t *testing.T) {
	for _, tc := range []struct {
		name, role, refuses string // refuses is the path the cluster says no to
		code                int
	}{
		{"an object, access unproven", "view", "/api/v1/namespaces/new/configmaps", http.StatusForbidden},
		{"an object, with edit", "edit", "/api/v1/namespaces/new/configmaps", http.StatusOK},
		{"the release's record", "edit", "/api/v1/namespaces/new/secrets", http.StatusForbidden},
	} {
		for _, exists := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{true: ", namespace there already"}[exists], func(t *testing.T) {
				env, _ := newRefusalEnv(t)
				cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
				user := env.store.addUser("dana", "pw", db.RoleUser)
				env.store.grant(user.ID, cluster.ID, tc.role, nil)
				serveChart(t, env, configMapIn("here", "new"))
				answers := helmAnswers(t)
				agent := serveCluster(t, env, cluster, func(_, method, path string) (int, string) {
					switch {
					case method == http.MethodPost && path == tc.refuses:
						return http.StatusForbidden, `{"kind":"Status","code":403,"message":"dana may not do that"}`
					case method == http.MethodGet && (strings.HasSuffix(path, "/here") || path == "/api/v1/namespaces/new" && !exists):
						return http.StatusNotFound, `{"kind":"Status","code":404,"message":"not found"}`
					}
					return http.StatusOK, answers(method, path)
				})
				rec := env.do(t, http.MethodPost, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/helm/releases", env.tokenFor(t, user), helmInstallOf("new", true))
				body := decode[struct {
					Error string `json:"error"`
				}](t, rec)
				if rec.Code != tc.code || !strings.Contains(body.Error, "dana may not do that") ||
					strings.Contains(body.Error, "namespace new was created and remains") == exists {
					t.Fatalf("got %d, wrote %v: %s", rec.Code, writes(agent.take()), rec.Body.String())
				}
				if !exists && strings.Contains(body.Error, "nothing was changed") {
					t.Errorf("a namespace was created: %s", body.Error)
				}
			})
		}
	}
}

// k8s_role is the role in force, as the scopes beside it are.
func TestAMachineAccountShowsTheRoleEnforcedNow(t *testing.T) {
	env := newTestEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	machine := env.store.addMachineAccount("jenkins")
	machine.ReadOnlyScope = db.ReadOnlyScopeAll
	cluster := env.store.addCluster("dev-eu", db.EnvDev)
	env.store.grant(machine.ID, cluster.ID, "edit", []string{"payments"})
	body := env.do(t, http.MethodGet, "/api/v1/machine-accounts", env.tokenFor(t, admin), nil).Body.String()
	if !strings.Contains(body, `"k8s_role":"view","namespaces":["payments"],"scopes":[{"role":"view","namespaces":["payments"]`) {
		t.Fatalf("the summary and the scopes disagree: %s", body)
	}
}

// Both assistants are told what a list with namespaces left out means.
func TestAssistantsAreToldWhatIncompleteMeans(t *testing.T) {
	for name, told := range map[string]string{"mcp": mcpInstructions, "investigate": investigatePrompt} {
		if !strings.Contains(told, `"incomplete": true`) || !strings.Contains(told, "unreadable_namespaces") {
			t.Errorf("%s does not explain incomplete", name)
		}
	}
}
