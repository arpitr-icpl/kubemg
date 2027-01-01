package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	helmchart "helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

func configMapIn(name, namespace string) string {
	return "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name + "\n  namespace: " + namespace + "\n"
}

// helmAnswers is a cluster holding the release shop in namespace a, one stored
// revision per manifest. The revision's chart renders that same manifest.
func helmAnswers(t *testing.T, manifests ...string) func(method, path string) string {
	t.Helper()
	stored := []string{}
	for i, manifest := range manifests {
		revision := itoa(uint(i + 1))
		stored = append(stored, `{"metadata":{"name":"sh.helm.release.v1.shop.v`+revision+`","namespace":"a",`+
			`"labels":{"owner":"helm","name":"shop"}},"data":{"release":"`+helmSecretData(t, map[string]any{
			"name": "shop", "namespace": "a", "version": i + 1, "info": map[string]any{"status": "deployed"},
			"chart": map[string]any{
				"metadata":  map[string]any{"apiVersion": "v2", "name": "shop", "version": "1.0.0"},
				"templates": []map[string]any{{"name": "templates/all.yaml", "data": []byte(manifest)}},
			},
			"manifest": manifest,
		})+`"}}`)
	}
	return func(method, path string) string {
		switch {
		case method == http.MethodGet && path == "/api/v1/namespaces/a/secrets":
			return `{"items":[` + strings.Join(stored, ",") + `]}`
		case path == "/version":
			return `{"major":"1","minor":"31","gitVersion":"v1.31.0"}`
		case path == "/apis":
			return `{"groups":[{"versions":[{"groupVersion":"rbac.authorization.k8s.io/v1"}]}]}`
		case path == "/api/v1":
			return `{"resources":[{"name":"configmaps","kind":"ConfigMap","namespaced":true}]}`
		case path == "/apis/rbac.authorization.k8s.io/v1":
			return `{"resources":[{"name":"clusterroles","kind":"ClusterRole","namespaced":false}]}`
		}
		return `{}`
	}
}

// helmCluster is helmAnswers with the built-in roles bound.
func helmCluster(t *testing.T, manifests ...string) func(role, method, path string) (int, string) {
	t.Helper()
	return withBuiltInRoles(helmAnswers(t, manifests...))
}

// serveChart publishes a chart called web that renders one manifest.
func serveChart(t *testing.T, env *testEnv, manifest string) {
	t.Helper()
	dir := t.TempDir()
	path, err := chartutil.Save(&helmchart.Chart{
		Metadata:  &helmchart.Metadata{APIVersion: "v2", Name: "web", Version: "1.0.0"},
		Templates: []*helmchart.File{{Name: "templates/cm.yaml", Data: []byte(strings.TrimPrefix(manifest, "---\n"))}},
	}, dir)
	if err != nil {
		t.Fatal(err)
	}
	files := httptest.NewServer(http.FileServer(http.Dir(dir)))
	t.Cleanup(files.Close)
	env.store.helmRepos["charts"] = &db.HelmRepository{ID: 4, Name: "charts", URL: files.URL}
	env.store.helmCharts[4] = []db.HelmChart{{RepositoryID: 4, Name: "web",
		Versions: `[{"version":"1.0.0","urls":["` + files.URL + "/" + filepath.Base(path) + `"]}]`}}
}

func writes(calls []string) []string {
	return slices.DeleteFunc(slices.Clone(calls), func(call string) bool { return strings.Contains(call, " GET ") })
}

// A run that could not be finished is refused before its first write, naming the
// place, and one that could be goes out as the role held at each object.
func TestHelmChecksEveryNamespaceBeforeTheFirstWrite(t *testing.T) {
	const role = "---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: reader\n"
	here, both := configMapIn("here", "a"), configMapIn("here", "a")+configMapIn("there", "b")
	cases := []struct {
		name           string
		own, inherited db.UserClusterAccess
		// first is revision 1, which a rollback restores; second is what runs now
		// and what an uninstall removes.
		first, second string
		confirmed     string // the team groups the agent may assert
		rollback      string // what the refusal names, "" when it is not refused
		others        string // the same for an upgrade, a values edit and an uninstall
	}{
		{"view and edit in a, writing to b", grantOn("view", ""), grantOn("edit", "a"), both, both, "",
			"namespace b", "namespace b"},
		{"edit in a and view in b", grantOn("edit", "a"), grantOn("view", "b"), both, both, "",
			"namespace b", "namespace b"},
		{"a removal in b", grantOn("view", ""), grantOn("edit", "a"), here, both, "", "namespace b", "namespace b"},
		{"cluster-wide edit", grantOn("edit", ""), grantOn("view", "a"), both, both, "", "", ""},
		{"only a", grantOn("view", ""), grantOn("edit", "a"), here, configMapIn("other", "a"), "", "", ""},
		{"edit in both", grantOn("edit", "a"), grantOn("edit", "b"), both, here, "", "", ""},
		{"a cluster-scoped object", grantOn("view", ""), grantOn("edit", "a"), here + role, here + role, "",
			"on the cluster itself", "on the cluster itself"},
		{"a cluster-scoped object with the role for it", grantOn("cluster-admin", ""), grantOn("view", "a"),
			here + role, here + role, "", "", ""},
		// The team may be bound to more in b than view. The cluster decides.
		{"a team group in b", grantOn("edit", "a"), grantOn("view", "b"), both, both, "team", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := newRefusalEnv(t)
			cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
			cluster.AgentTeamGroups = tc.confirmed
			user := env.store.addUser("dana", "pw", db.RoleUser)
			holdBoth(env, user, cluster, "team", tc.own, tc.inherited)
			agent := serveCluster(t, env, cluster, helmCluster(t, tc.first, tc.second))
			at := "/api/v1/clusters/" + itoa(cluster.ID) + "/resources/helm/releases/shop"

			check := func(op, refusal string, rec *httptest.ResponseRecorder) {
				t.Helper()
				sent := writes(agent.take())
				if refusal != "" {
					if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), refusal) || len(sent) != 0 {
						t.Errorf("%s: %d, wrote %v, want 403 naming %q and nothing written: %s", op, rec.Code, sent, refusal, rec.Body.String())
					}
					return
				}
				if rec.Code == http.StatusForbidden || len(sent) == 0 {
					t.Errorf("%s was refused: %d %s", op, rec.Code, rec.Body.String())
				}
				for _, call := range sent {
					if tc.confirmed == "" && strings.HasPrefix(call, "view ") {
						t.Errorf("%s wrote as view: %s", op, call)
					}
				}
				if tc.name == "cluster-wide edit" && !slices.ContainsFunc(sent, func(call string) bool {
					return strings.HasPrefix(call, "edit ") && strings.Contains(call, "/namespaces/b/")
				}) {
					t.Errorf("%s did not write to b as edit: %v", op, sent)
				}
			}
			check("rollback", tc.rollback, env.do(t, http.MethodPost, at+"/rollback?namespace=a",
				env.tokenFor(t, user), map[string]any{"revision": 1}))
			check("upgrade", tc.others, env.do(t, http.MethodPost, at+"/upgrade?namespace=a",
				env.tokenFor(t, user), map[string]any{"reuse_values": true}))
			check("values", tc.others, env.do(t, http.MethodPut, at+"/values?namespace=a",
				env.tokenFor(t, user), map[string]any{"yaml": "size: 2\n"}))
			check("uninstall", tc.others, env.do(t, http.MethodDelete, at+"?namespace=a", env.tokenFor(t, user), nil))
		})
	}
}

// The chart writes only where the person holds edit, and the release's record
// would go where they hold view. Installed, it would run with nothing recorded.
func TestAnInstallNeedsToWriteItsOwnRecord(t *testing.T) {
	for _, tc := range []struct {
		name, namespace string
		create          bool
		own, inherited  db.UserClusterAccess
		refusal         string
	}{
		{"record where only view is held", "a", false, grantOn("view", "a"), grantOn("edit", "b"), "namespace a"},
		{"record where edit is held", "b", false, grantOn("view", "a"), grantOn("edit", "b"), ""},
		{"a namespace to be created", "b", true, grantOn("view", ""), grantOn("edit", "b"), "creating it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := newRefusalEnv(t)
			cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
			user := env.store.addUser("dana", "pw", db.RoleUser)
			holdBoth(env, user, cluster, "team", tc.own, tc.inherited)

			serveChart(t, env, configMapIn("there", "b"))
			answer := helmCluster(t)
			agent := serveCluster(t, env, cluster, func(role, method, path string) (int, string) {
				if path == "/api/v1/namespaces/b" {
					return http.StatusNotFound, `{"kind":"Status","code":404,"message":"not found"}`
				}
				return answer(role, method, path)
			})
			rec := env.do(t, http.MethodPost, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/helm/releases", env.tokenFor(t, user),
				map[string]any{"repository": "charts", "chart": "web", "version": "1.0.0", "name": "web",
					"namespace": tc.namespace, "create_namespace": tc.create})
			sent := writes(agent.take())
			if tc.refusal == "" {
				if rec.Code != http.StatusOK || !slices.Contains(sent, "edit POST /api/v1/namespaces/b/secrets") {
					t.Fatalf("got %d, wrote %v: %s", rec.Code, sent, rec.Body.String())
				}
				return
			}
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), tc.refusal) || len(sent) != 0 {
				t.Fatalf("got %d, wrote %v, want 403 naming %q: %s", rec.Code, sent, tc.refusal, rec.Body.String())
			}
		})
	}
}

// Somebody whose grant writes nowhere may be bound to more inside the cluster,
// so the cluster is asked. When it refuses, the first write is the only one: no
// object, no failed revision. When it accepts, the run goes through.
func TestAViewGrantLeavesTheAnswerToTheCluster(t *testing.T) {
	both := configMapIn("here", "a") + configMapIn("there", "b")
	install := map[string]any{"repository": "charts", "chart": "web", "version": "1.0.0", "name": "web", "namespace": "a"}
	fresh := map[string]any{"repository": "charts", "chart": "web", "version": "1.0.0", "name": "web", "namespace": "new", "create_namespace": true}
	for _, op := range []struct {
		name, method, path string
		body               any
		record             string // the write that records it, when accepted
	}{
		{"install", http.MethodPost, "", install, "view POST /api/v1/namespaces/a/secrets"},
		{"install into a new namespace", http.MethodPost, "", fresh, "view POST /api/v1/namespaces/new/secrets"},
		{"upgrade", http.MethodPost, "/shop/upgrade?namespace=a", map[string]any{"reuse_values": true}, "view POST /api/v1/namespaces/a/secrets"},
		{"values", http.MethodPut, "/shop/values?namespace=a", map[string]any{"yaml": "size: 2\n"}, "view POST /api/v1/namespaces/a/secrets"},
		{"rollback", http.MethodPost, "/shop/rollback?namespace=a", map[string]any{"revision": 1}, "view POST /api/v1/namespaces/a/secrets"},
		{"uninstall", http.MethodDelete, "/shop?namespace=a", nil, "view DELETE /api/v1/namespaces/a/secrets/sh.helm.release.v1.shop.v2"},
	} {
		for _, accepts := range []bool{false, true} {
			t.Run(op.name+map[bool]string{false: " refused", true: " accepted"}[accepts], func(t *testing.T) {
				env, _ := newRefusalEnv(t)
				cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
				user := env.store.addUser("dana", "pw", db.RoleUser)
				env.store.grant(user.ID, cluster.ID, "view", nil)
				serveChart(t, env, both)
				answers := helmAnswers(t, both, both)
				if op.path == "" {
					answers = helmAnswers(t)
				}
				agent := serveCluster(t, env, cluster, func(_, method, path string) (int, string) {
					switch {
					case method != http.MethodGet && !accepts && !strings.HasSuffix(path, "/a/secrets"):
						return http.StatusForbidden, `{"kind":"Status","code":403,"reason":"Forbidden","message":"dana may not do that"}`
					case method == http.MethodGet && path == "/api/v1/namespaces/new":
						return http.StatusNotFound, `{"kind":"Status","code":404,"message":"not found"}`
					}
					// Refusing, it would still take a release record, so that a failed
					// revision written after the refusal would show.
					return http.StatusOK, answers(method, path)
				})

				rec := env.do(t, op.method, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/helm/releases"+op.path, env.tokenFor(t, user), op.body)
				sent := writes(agent.take())
				if !accepts {
					if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "dana may not do that") || len(sent) != 1 {
						t.Fatalf("got %d, tried %v, want 403 in the cluster's words after one write: %s", rec.Code, sent, rec.Body.String())
					}
					return
				}
				if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"applied":false`) || !slices.Contains(sent, op.record) {
					t.Fatalf("got %d, wrote %v, want it done and recorded: %s", rec.Code, sent, rec.Body.String())
				}
			})
		}
	}
}

// Read-only mode is refused by KubeMG at that same first write.
func TestReadOnlyModeStopsAHelmRunBeforeItStarts(t *testing.T) {
	env, _ := newRefusalEnv(t)
	cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
	user := env.store.addUser("dana", "pw", db.RoleUser)
	holdBoth(env, user, cluster, "team", grantOn("edit", ""), grantOn("edit", "a"))
	user.ReadOnlyScope = db.ReadOnlyScopeAll
	serveChart(t, env, configMapIn("here", "a"))
	answers := helmAnswers(t)
	agent := serveCluster(t, env, cluster, func(_, method, path string) (int, string) { return http.StatusOK, answers(method, path) })
	rec := env.do(t, http.MethodPost, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/helm/releases", env.tokenFor(t, user),
		map[string]any{"repository": "charts", "chart": "web", "version": "1.0.0", "name": "web", "namespace": "a"})
	if sent := writes(agent.take()); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Read-only mode is on") || len(sent) != 0 {
		t.Fatalf("got %d, wrote %v: %s", rec.Code, sent, rec.Body.String())
	}
}

// One read visits at most maxFanOut namespaces. The ones past it are named as
// left out, not dropped.
func TestAllNamespacesNamesTheOnesPastTheLimit(t *testing.T) {
	names := []string{}
	for i := range maxFanOut + 2 {
		names = append(names, "ns-"+string(rune('a'+i/10))+itoa(uint(i%10)))
	}
	env, _ := newRefusalEnv(t)
	cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
	user := env.store.addUser("dana", "pw", db.RoleUser)
	holdBoth(env, user, cluster, "team", grantOn("view", ""), grantOn("edit", strings.Join(names, ",")))
	agent := serveCluster(t, env, cluster, withBuiltInRoles(func(_, path string) string {
		if path == "/api/v1/namespaces" {
			return `{"items":[]}`
		}
		return `{"items":[{"metadata":{"name":"x"}}]}`
	}))
	rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/secrets?all_namespaces=true", env.tokenFor(t, user), nil)
	got := decode[struct {
		Secrets    []listMeta `json:"secrets"`
		Incomplete bool       `json:"incomplete"`
		Unreadable []string   `json:"unreadable_namespaces"`
	}](t, rec)
	read := slices.DeleteFunc(agent.take(), func(call string) bool { return !strings.HasPrefix(call, "edit GET ") })
	if len(read) != maxFanOut || len(got.Secrets) != maxFanOut || !got.Incomplete || !slices.Equal(got.Unreadable, names[maxFanOut:]) {
		t.Fatalf("read %d, listed %d, incomplete %v, left out %v, want %v left out", len(read), len(got.Secrets), got.Incomplete, got.Unreadable, names[maxFanOut:])
	}
}

// Secrets, and the releases kept in them, are read where the person may and the
// rest is named. A short list is never handed over as the whole.
func TestAllNamespacesSaysWhatItLeftOut(t *testing.T) {
	type answer struct {
		Secrets    []listMeta        `json:"secrets"`
		Releases   []helmReleaseView `json:"releases"`
		Incomplete bool              `json:"incomplete"`
		Unreadable []string          `json:"unreadable_namespaces"`
		Reason     string            `json:"reason"`
	}
	release := func(namespace string) string {
		return `{"metadata":{"name":"x","namespace":"` + namespace + `"},"data":{"release":"` + helmSecretData(t, map[string]any{
			"name": "shop", "namespace": namespace, "version": 1, "info": map[string]any{"status": "deployed"}}) + `"}}`
	}
	builtIn := withBuiltInRoles(func(_, path string) string {
		switch path {
		case "/api/v1/namespaces":
			return `{"items":[{"metadata":{"name":"a"}},{"metadata":{"name":"b"}},{"metadata":{"name":"c"}}]}`
		case "/api/v1/namespaces/a/secrets", "/api/v1/namespaces/b/secrets":
			return `{"items":[` + release(strings.Split(path, "/")[4]) + `]}`
		}
		return `{"items":[` + release("a") + `,` + release("b") + `,` + release("c") + `]}`
	})
	noNamespaces := func(role, method, path string) (int, string) {
		if path == "/api/v1/namespaces" {
			return http.StatusForbidden, `{"kind":"Status","code":403,"message":"no"}`
		}
		return builtIn(role, method, path)
	}
	broken := func(role, method, path string) (int, string) {
		if path == "/api/v1/namespaces/a/secrets" {
			return http.StatusInternalServerError, `{"kind":"Status","code":500,"message":"etcd is away"}`
		}
		return builtIn(role, method, path)
	}

	for _, tc := range []struct {
		name           string
		own, inherited db.UserClusterAccess
		answer         func(role, method, path string) (int, string)
		status, found  int
		unreadable     []string // nil is a complete answer
	}{
		{"edit in a and view in b", grantOn("edit", "a"), grantOn("view", "b"), builtIn, 200, 1, []string{"b"}},
		{"cluster-wide view and edit in a", grantOn("view", ""), grantOn("edit", "a"), builtIn, 200, 1, []string{"b", "c"}},
		{"the rest cannot be named", grantOn("view", ""), grantOn("edit", "a"), noNamespaces, 200, 1, []string{}},
		{"edit in both", grantOn("edit", "a"), grantOn("edit", "b"), builtIn, 200, 2, nil},
		{"cluster-wide edit", grantOn("edit", ""), grantOn("view", "a"), builtIn, 200, 3, nil},
		{"view alone", grantOn("view", ""), grantOn("view", "a"), builtIn, 403, 0, nil},
		{"a failure is not a refusal", grantOn("edit", "a"), grantOn("view", "b"), broken, 500, 0, nil},
		{"nor after a refusal", grantOn("view", ""), grantOn("edit", "a"), broken, 500, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := newRefusalEnv(t)
			cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
			user := env.store.addUser("dana", "pw", db.RoleUser)
			holdBoth(env, user, cluster, "team", tc.own, tc.inherited)
			serveCluster(t, env, cluster, tc.answer)
			for _, kind := range []string{"secrets", "helm/releases"} {
				rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/"+kind+"?all_namespaces=true", env.tokenFor(t, user), nil)
				if rec.Code != tc.status {
					t.Fatalf("%s: got %d, want %d (%s)", kind, rec.Code, tc.status, rec.Body.String())
				}
				if tc.status != http.StatusOK {
					continue
				}
				got := decode[answer](t, rec)
				if found := len(got.Secrets) + len(got.Releases); found != tc.found {
					t.Errorf("%s: %d rows, want %d", kind, found, tc.found)
				}
				short := tc.unreadable != nil
				if got.Incomplete != short || !slices.Equal(got.Unreadable, tc.unreadable) || (got.Reason != "") != short {
					t.Errorf("%s: incomplete %v, unreadable %v, reason %q; want %v", kind, got.Incomplete, got.Unreadable, got.Reason, tc.unreadable)
				}
				if short && got.Unreadable == nil {
					t.Errorf("%s: unreadable_namespaces is missing: %s", kind, rec.Body.String())
				}
			}
		})
	}
}

func TestACountSaysWhenANamespaceRefused(t *testing.T) {
	view := countOver(func(paths []string) countResult {
		if strings.Contains(paths[0], "/b/") {
			return countResult{ok: true, reason: "forbidden in b"}
		}
		one := int64(1)
		return countResult{ok: true, found: true, count: &one}
	}, [][]string{{"/namespaces/a/secrets"}, {"/namespaces/b/secrets"}}, "secrets")
	if view.Count == nil || *view.Count != 1 || view.Reason != "forbidden in b" {
		t.Fatalf("got %+v, want the count with the refusal beside it", view)
	}
}

// The review says what the proxy enforces now. What was stored stays on the
// grants.
func TestTheAccessReviewShowsTheRoleEnforcedNow(t *testing.T) {
	env := newTestEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	user := env.store.addUser("dana", "pw", db.RoleUser)
	cluster := env.store.addAgentCluster("edge", db.EnvProd, "agent-token")
	holdBoth(env, user, cluster, "team", grantOn("edit", ""), grantOn("cluster-admin", "a"))
	env.store.grant(admin.ID, cluster.ID, "view", []string{"a"})

	read := func(of *db.User) clusterAccess {
		t.Helper()
		got := decode[userAccessResponse](t, env.do(t, http.MethodGet, "/api/v1/users/"+itoa(of.ID)+"/access", env.tokenFor(t, admin), nil))
		if len(got.Clusters) != 1 {
			t.Fatalf("clusters = %+v", got.Clusters)
		}
		return got.Clusters[0]
	}
	enforced := func(access clusterAccess) (roles []string) {
		for _, scope := range access.Scopes {
			roles = append(roles, scope.Role)
		}
		slices.Sort(roles)
		return append(roles, access.K8sRole)
	}

	if got := enforced(read(user)); !slices.Equal(got, []string{"cluster-admin", "edit", "edit"}) {
		t.Fatalf("before read-only mode: %v", got)
	}
	user.ReadOnlyScope = db.ReadOnlyScopeAll
	lowered := read(user)
	if got := enforced(lowered); !slices.Equal(got, []string{"view", "view", "view"}) {
		t.Fatalf("in read-only mode: %v", got)
	}
	stored := []string{}
	for _, grant := range lowered.Grants {
		stored = append(stored, grant.K8sRole)
	}
	if slices.Sort(stored); !slices.Equal(stored, []string{"cluster-admin", "edit"}) {
		t.Fatalf("stored roles = %v", stored)
	}
	// An administrator's grants are stored and do not count.
	if got := read(admin); got.K8sRole != "cluster-admin" || len(got.Scopes) != 1 || got.Scopes[0].Source != scopeSourceAdmin || got.Grants[0].K8sRole != "view" {
		t.Fatalf("an administrator: %+v", got)
	}
}

// A credential is described by the role it has in the namespace it opens on.
func TestACredentialNamesTheRoleInItsNamespace(t *testing.T) {
	env, _ := newRefusalEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
	user := env.store.addUser("dana", "pw", db.RoleUser)
	machine := env.store.addMachineAccount("jenkins")
	holdBoth(env, user, cluster, "team", grantOn("view", ""), grantOn("cluster-admin", "a"))
	holdBoth(env, machine, cluster, "bots", grantOn("view", "b"), grantOn("edit", "a"))
	type credential struct {
		K8sRole string `json:"k8s_role"`
	}

	for _, tc := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"namespace": "a"}, "cluster-admin"},
		{map[string]any{"namespace": "b"}, "view"},
		{map[string]any{}, "view"},
		{map[string]any{"namespace": "a", "read_only": true}, "view"},
	} {
		rec := env.do(t, http.MethodPost, "/api/v1/clusters/"+itoa(cluster.ID)+"/kubeconfig/generate", env.tokenFor(t, user), tc.body)
		if got := decode[credential](t, rec); rec.Code != http.StatusOK || got.K8sRole != tc.want {
			t.Errorf("kubeconfig %v: %d, role %q, want %q", tc.body, rec.Code, got.K8sRole, tc.want)
		}
		row := env.store.issuances[len(env.store.issuances)-1]
		if row.K8sRole != tc.want {
			t.Errorf("register row %v: role %q, want %q", tc.body, row.K8sRole, tc.want)
		}
	}
	for namespace, want := range map[string]string{"a": "edit", "b": "view"} {
		rec := env.do(t, http.MethodPost, "/api/v1/machine-accounts/"+itoa(machine.ID)+"/tokens", env.tokenFor(t, admin),
			map[string]any{"cluster_id": cluster.ID, "name": "ci-" + namespace, "namespace": namespace, "expires_in_days": 30})
		if got := decode[credential](t, rec); rec.Code != http.StatusCreated || got.K8sRole != want {
			t.Errorf("machine token in %s: %d, role %q, want %q (%s)", namespace, rec.Code, got.K8sRole, want, rec.Body.String())
		}
	}
}
