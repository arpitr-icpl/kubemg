package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/jit"
)

// Several grants on one cluster, as the console's own routes treat them.

// holdBoth gives a person one grant of their own and one through a new group.
func holdBoth(env *testEnv, user *db.User, cluster *db.Cluster, group string, own, inherited db.UserClusterAccess) {
	env.store.grant(user.ID, cluster.ID, own.K8sRole, own.NamespaceList())
	g := env.store.addGroup(group)
	env.store.members[g.ID] = map[uint]bool{user.ID: true}
	env.store.groupAccess[g.ID] = map[uint]db.GroupClusterAccess{cluster.ID: {
		GroupID: g.ID, ClusterID: cluster.ID, K8sRole: inherited.K8sRole, Namespaces: inherited.Namespaces,
	}}
}

func grantOn(role, namespaces string) db.UserClusterAccess {
	return db.UserClusterAccess{K8sRole: role, Namespaces: namespaces}
}

// roleAgent answers as a cluster would and keeps the role each call came with.
type roleAgent struct {
	mu    sync.Mutex
	calls []string // "<role> <method> <path without query>"
}

func (a *roleAgent) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.calls
	a.calls = nil
	return out
}

func serveRoles(t *testing.T, env *testEnv, cluster *db.Cluster, answer func(method, path string) string) *roleAgent {
	t.Helper()
	return serveCluster(t, env, cluster, func(_, method, path string) (int, string) {
		return http.StatusOK, answer(method, path)
	})
}

// serveCluster is serveRoles with the role in hand, for an answer that depends
// on it. An empty body is a 404.
func serveCluster(t *testing.T, env *testEnv, cluster *db.Cluster,
	answer func(role, method, path string) (int, string),
) *roleAgent {
	t.Helper()
	server := httptest.NewServer(env.router)
	t.Cleanup(server.Close)
	conn, err := dialAgent(t, server, cluster.AgentToken)
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	waitUntil(t, func() bool { return env.registry.Connected(cluster.ID) })

	agent := &roleAgent{}
	go func() {
		for {
			var msg bastion.Message
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type != bastion.MessageRequest || msg.Request == nil {
				continue
			}
			role := "nobody"
			for _, group := range msg.Request.Header["Impersonate-Group"] {
				if name := strings.TrimPrefix(group, bastion.GroupPrefix); slices.Contains(
					[]string{db.K8sRoleView, db.K8sRoleEdit, db.K8sRoleClusterAdmin}, name) {
					role = name
				}
			}
			path, _, _ := strings.Cut(msg.Request.Path, "?")
			agent.mu.Lock()
			agent.calls = append(agent.calls, role+" "+msg.Request.Method+" "+path)
			agent.mu.Unlock()

			status, body := answer(role, msg.Request.Method, path)
			if body == "" {
				status, body = http.StatusNotFound, `{"kind":"Status","code":404,"message":"not found"}`
			}
			if err := conn.WriteJSON(bastion.Message{Type: bastion.MessageResponse, ID: msg.ID,
				Response: &bastion.Response{Status: status, Body: []byte(body),
					Header: map[string][]string{"Content-Type": {"application/json"}}}}); err != nil {
				return
			}
		}
	}()
	return agent
}

func TestAConsoleActionIsSentAsTheRoleHeldThere(t *testing.T) {
	env, _ := newRefusalEnv(t)
	cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
	agent := serveRoles(t, env, cluster, func(_, _ string) string { return `{"spec":{"replicas":1}}` })

	for name, tc := range map[string]struct {
		own, inherited db.UserClusterAccess
		roles          map[string]string // "" is refused by kubemg
	}{
		"first":  {grantOn("view", ""), grantOn("edit", "a"), map[string]string{"a": "edit", "b": "view"}},
		"second": {grantOn("edit", "a"), grantOn("view", "b"), map[string]string{"a": "edit", "b": "view", "c": ""}},
		"third":  {grantOn("edit", ""), grantOn("view", "a"), map[string]string{"a": "edit", "b": "edit"}},
	} {
		user := env.store.addUser(name, "pw", db.RoleUser)
		holdBoth(env, user, cluster, "team-"+name, tc.own, tc.inherited)
		for namespace, role := range tc.roles {
			rec := env.do(t, http.MethodPost, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/scale", env.tokenFor(t, user),
				map[string]any{"kind": "deployments", "namespace": namespace, "name": "web", "replicas": 2})
			calls := agent.take()
			if role == "" {
				if rec.Code != http.StatusForbidden || len(calls) != 0 {
					t.Fatalf("%s in %s: %d, sent %v; want 403 and nothing sent", name, namespace, rec.Code, calls)
				}
				continue
			}
			path := "/apis/apps/v1/namespaces/" + namespace + "/deployments/web/scale"
			if want := []string{role + " GET " + path, role + " PUT " + path}; !slices.Equal(calls, want) {
				t.Fatalf("%s in %s: sent %v, want %v (%s)", name, namespace, calls, want, rec.Body.String())
			}
		}
	}
}

func TestEditInOneNamespaceMayRequestEditInAnother(t *testing.T) {
	now := time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)
	env := newJitEnv(t, func() time.Time { return now })
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	dev := env.store.addUser("dev", "pw", db.RoleUser)
	cluster := env.store.addCluster("prod-eu", db.EnvProd)
	holdBoth(env.testEnv, dev, cluster, "team", grantOn("view", ""), grantOn("edit", "a"))

	ask := func(namespaces ...string) *httptest.ResponseRecorder {
		body := requestBody(cluster.ID, db.K8sRoleEdit, 30)
		body["namespaces"] = namespaces
		return env.do(t, http.MethodPost, "/api/v1/jit/requests", env.tokenFor(t, dev), body)
	}
	if rec := ask("a"); rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("edit in a, already held: got %d (%s)", rec.Code, rec.Body.String())
	}
	rec := ask("b")
	if rec.Code != http.StatusCreated {
		t.Fatalf("edit in b: want 201, got %d (%s)", rec.Code, rec.Body.String())
	}
	created := decode[jitRequestResponse](t, rec)
	if rec := env.do(t, http.MethodPost, "/api/v1/jit/requests/"+created.ID+"/approve", env.tokenFor(t, admin), nil); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d (%s)", rec.Code, rec.Body.String())
	}
	assertAudited(t, env, jit.VerbApprove, admin.Username)

	role := func(namespace string) string {
		access, _ := env.store.AccessForUser(t.Context(), dev.ID)
		here, _ := access[cluster.ID].At(namespace)
		return here.K8sRole
	}
	if role("a") != "edit" || role("b") != "edit" || role("c") != "view" || role("") != "view" {
		t.Fatalf("during the elevation: a=%s b=%s c=%s cluster=%s", role("a"), role("b"), role("c"), role(""))
	}
	now = now.Add(30 * time.Minute)
	if role("a") != "edit" || role("b") != "view" {
		t.Fatalf("after it: a=%s b=%s", role("a"), role("b"))
	}
}

// Asking for several namespaces is refused only when the role is held in all.
func TestARequestIsCoveredOnlyWhenEveryNamespaceIs(t *testing.T) {
	env := newJitEnv(t, fixedClock(time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)))
	cluster := env.store.addCluster("prod-eu", db.EnvProd)
	for name, tc := range map[string]struct {
		namespaces []string
		created    bool
	}{
		"both held": {[]string{"a", "b"}, false}, "one not": {[]string{"a", "c"}, true}, "the whole cluster": {nil, true},
	} {
		dev := env.store.addUser(strings.ReplaceAll(name, " ", "-"), "pw", db.RoleUser)
		holdBoth(env.testEnv, dev, cluster, "team "+name, grantOn("edit", "a"), grantOn("edit", "b"))
		body := requestBody(cluster.ID, db.K8sRoleEdit, 30)
		body["namespaces"] = tc.namespaces
		rec := env.do(t, http.MethodPost, "/api/v1/jit/requests", env.tokenFor(t, dev), body)
		if (rec.Code == http.StatusCreated) != tc.created {
			t.Fatalf("%s: got %d (%s)", name, rec.Code, rec.Body.String())
		}
	}
}

type mergeImpactAnswer struct {
	Changes []mergeImpactRow `json:"changes"`
	Total   int              `json:"total"`
	Limit   int              `json:"limit"`
	Offset  int              `json:"offset"`
}

func TestMergeImpactListsWhoLosesARole(t *testing.T) {
	env := newTestEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	cluster := env.store.addCluster("prod-eu", db.EnvProd)
	add := func(name string, own, inherited db.UserClusterAccess) *db.User {
		user := env.store.addUser(name, "pw", db.RoleUser)
		holdBoth(env, user, cluster, "team "+name, own, inherited)
		return user
	}
	first := add("anna", grantOn("view", ""), grantOn("edit", "a"))
	second := add("bram", grantOn("edit", "a"), grantOn("view", "b"))
	add("cleo", grantOn("edit", ""), grantOn("view", "a"))
	add("gone", grantOn("view", ""), grantOn("edit", "a")).IsActive = false
	single := env.store.addUser("dirk", "pw", db.RoleUser)
	env.store.grant(single.ID, cluster.ID, "edit", []string{"a"})
	// An elevation that has ended changes nothing; one still live does.
	past, later := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	for name, end := range map[string]*time.Time{"ella": &past, "finn": &later} {
		user := env.store.addUser(name, "pw", db.RoleUser)
		env.store.grant(user.ID, cluster.ID, "view", nil)
		env.store.jitGrants = ensureJit(env.store.jitGrants, user.ID)
		env.store.jitGrants[user.ID][cluster.ID] = db.UserClusterAccess{UserID: user.ID, ClusterID: cluster.ID,
			K8sRole: "edit", Namespaces: "a", Source: db.GrantSourceJIT, ExpiresAt: end}
	}

	const path = "/api/v1/permissions/merge-impact"
	rec := env.do(t, http.MethodGet, path, env.tokenFor(t, admin), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d (%s)", rec.Code, rec.Body.String())
	}
	got := decode[mergeImpactAnswer](t, rec)
	if got.Total != 3 || got.Limit != mergeImpactPage || len(got.Changes) != 3 {
		t.Fatalf("got %+v, want anna, bram and finn", got)
	}
	want := mergeImpactRow{UserID: first.ID, Username: "anna", ClusterID: cluster.ID, Cluster: "prod-eu",
		Namespace: "", RoleBefore: "edit", RoleAfter: "view"}
	if got.Changes[0] != want {
		t.Fatalf("first row = %+v, want %+v", got.Changes[0], want)
	}
	want.UserID, want.Username, want.Namespace = second.ID, "bram", "b"
	if got.Changes[1] != want || got.Changes[2].Username != "finn" {
		t.Fatalf("rows = %+v", got.Changes)
	}

	page := decode[mergeImpactAnswer](t, env.do(t, http.MethodGet, path+"?limit=1&offset=1", env.tokenFor(t, admin), nil))
	if page.Total != 3 || len(page.Changes) != 1 || page.Changes[0].Username != "bram" {
		t.Fatalf("second page = %+v", page)
	}
	past3 := env.do(t, http.MethodGet, path+"?offset=9", env.tokenFor(t, admin), nil)
	if !strings.Contains(past3.Body.String(), `"changes":[]`) {
		t.Fatalf("past the end: %s", past3.Body.String())
	}

	if rec := env.do(t, http.MethodGet, path, env.tokenFor(t, first), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("a non-admin: want 403, got %d", rec.Code)
	}
	if rec := env.do(t, http.MethodGet, path, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: want 401, got %d", rec.Code)
	}
	// Empty would read as nobody being affected.
	env.store.accessErr = errors.New("the database is away")
	if rec := env.do(t, http.MethodGet, path, env.tokenFor(t, admin), nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("grants unreadable: want 500, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func ensureJit(grants map[uint]map[uint]db.UserClusterAccess, userID uint) map[uint]map[uint]db.UserClusterAccess {
	if grants == nil {
		grants = map[uint]map[uint]db.UserClusterAccess{}
	}
	grants[userID] = map[uint]db.UserClusterAccess{}
	return grants
}

func TestScopesOnTheClusterAndAccessResponses(t *testing.T) {
	env := newTestEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	user := env.store.addUser("dana", "pw", db.RoleUser)
	cluster := env.store.addAgentCluster("edge", "dev", "agent-token")
	holdBoth(env, user, cluster, "team", grantOn("view", ""), grantOn("edit", "a"))
	cluster.AgentTeamGroups = "team"

	const view = `{"role":"view","namespaces":[],"team_groups":[],"source":"local","expires_at":null}`
	const edit = `{"role":"edit","namespaces":["a"],"team_groups":["kubemg:g:team"],"source":"group","expires_at":null}`
	at := "/api/v1/clusters/" + itoa(cluster.ID)
	for path, token := range map[string]string{
		"/api/v1/clusters":                       env.tokenFor(t, user),
		at:                                       env.tokenFor(t, user),
		shellPath(cluster.ID):                    env.tokenFor(t, user),
		at + "/resources/access-review/identity": env.tokenFor(t, user),
		"/api/v1/users/" + itoa(user.ID) + "/access": env.tokenFor(t, admin),
	} {
		body := env.do(t, http.MethodGet, path, token, nil).Body.String()
		if !strings.Contains(body, view) || !strings.Contains(body, edit) {
			t.Errorf("%s has no scopes: %s", path, body)
		}
	}
	body := env.do(t, http.MethodGet, "/api/v1/clusters", env.tokenFor(t, admin), nil).Body.String()
	if !strings.Contains(body, `"scopes":[{"role":"cluster-admin","namespaces":[],"team_groups":[],"source":"admin","expires_at":null}]`) {
		t.Errorf("an administrator's scope: %s", body)
	}

	// Asked about one namespace, the identity is the one sent there.
	identity := func(query string) (int, string) {
		rec := env.do(t, http.MethodGet, at+"/resources/access-review/identity"+query, env.tokenFor(t, user), nil)
		return rec.Code, rec.Body.String()
	}
	if _, body := identity("?namespace=a"); !strings.Contains(body, `"kubemg:edit"`) {
		t.Errorf("identity in a: %s", body)
	}
	if _, body := identity(""); strings.Contains(body, `"kubemg:edit"`) {
		t.Errorf("identity on the cluster claims edit: %s", body)
	}
}

func TestAMachineAccountListsItsScopes(t *testing.T) {
	env := newTestEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	machine := env.store.addMachineAccount("jenkins")
	cluster := env.store.addCluster("dev-eu", db.EnvDev)
	env.store.grant(machine.ID, cluster.ID, "edit", []string{"payments"})
	body := env.do(t, http.MethodGet, "/api/v1/machine-accounts", env.tokenFor(t, admin), nil).Body.String()
	if !strings.Contains(body, `"scopes":[{"role":"edit","namespaces":["payments"],"team_groups":[],"source":"local","expires_at":null}]`) {
		t.Fatalf("no scopes: %s", body)
	}
}

// The cache may not outlive the access an answer was read with.
func TestCachedReadIsNotSharedAcrossScopes(t *testing.T) {
	probe := newCacheProbe(t, time.Minute, okPods)
	token := probe.tokenFor(t, 7)
	const path = "/api/v1/clusters/3/resources/pods?namespace=a"
	hold := func(grant db.UserClusterAccess) {
		probe.store.access[7] = map[uint]db.UserClusterAccess{3: grant}
	}

	hold(db.MergeAccess(grantOn("view", ""), grantOn("edit", "a")))
	probe.get(t, path, token, nil)
	probe.get(t, path, token, nil)
	if probe.calls != 1 {
		t.Fatalf("the same access read the cluster %d times", probe.calls)
	}
	// The summary is view on the whole cluster either way.
	hold(db.MergeAccess(grantOn("view", ""), grantOn("edit", "b")))
	probe.get(t, path, token, nil)
	if probe.calls != 2 {
		t.Fatal("an answer read with edit in a was served with edit in b")
	}

	probe.store.accessErr = errors.New("the database is away")
	if rec := probe.get(t, path, token, nil); rec.Code != http.StatusInternalServerError || probe.calls != 2 {
		t.Fatalf("grants unreadable: got %d after %d reads, want a refusal", rec.Code, probe.calls)
	}
}

func TestPostureAcknowledgementNeedsEditThere(t *testing.T) {
	env := newTestEnv(t)
	cluster := env.store.addAgentCluster("edge", "dev", "agent-token")
	wide := env.store.addUser("wide", "pw", db.RoleUser)
	holdBoth(env, wide, cluster, "one", grantOn("view", ""), grantOn("edit", "a"))
	narrow := env.store.addUser("narrow", "pw", db.RoleUser)
	holdBoth(env, narrow, cluster, "two", grantOn("edit", "a"), grantOn("view", "b"))

	path := "/api/v1/clusters/" + itoa(cluster.ID) + "/resources/posture/ack"
	for _, tc := range []struct {
		user      *db.User
		namespace string
		ack, un   int
	}{
		{wide, "a", http.StatusOK, http.StatusNoContent},
		{wide, "b", http.StatusForbidden, http.StatusForbidden},
		{wide, "", http.StatusForbidden, http.StatusForbidden},
		{narrow, "b", http.StatusForbidden, http.StatusForbidden},
		{narrow, "c", http.StatusForbidden, http.StatusForbidden},
	} {
		token := env.tokenFor(t, tc.user)
		rec := env.do(t, http.MethodPost, path, token, map[string]any{"kind": "Pod", "namespace": tc.namespace,
			"name": "debug", "rule": string(rulePrivileged), "reason": "a hardware test"})
		if rec.Code != tc.ack {
			t.Fatalf("%s acknowledges in %q: got %d, want %d (%s)", tc.user.Username, tc.namespace, rec.Code, tc.ack, rec.Body.String())
		}
		query := url.Values{"kind": {"Pod"}, "namespace": {tc.namespace}, "name": {"debug"}, "rule": {string(rulePrivileged)}}
		rec = env.do(t, http.MethodDelete, path+"?"+query.Encode(), token, nil)
		if rec.Code != tc.un {
			t.Fatalf("%s withdraws in %q: got %d, want %d (%s)", tc.user.Username, tc.namespace, rec.Code, tc.un, rec.Body.String())
		}
	}
}

func TestCanEditAnswersForOnePlace(t *testing.T) {
	access := db.MergeAccess(grantOn("view", ""), grantOn("edit", "a"))
	if !canEdit(access, "a") || canEdit(access, "b") || canEdit(access, "") {
		t.Fatal("edit in a must allow edit in a and nowhere else")
	}
	if canEdit(db.MergeAccess(grantOn("edit", "a"), grantOn("view", "b")), "") {
		t.Fatal("edit in one namespace is not edit on the cluster")
	}
}

func TestGitopsHidesASecretWhereOnlyViewIsHeld(t *testing.T) {
	record := gitopsRecord{Tool: gitopsArgoCD, Namespace: "argocd", Name: "shop", Resources: []gitopsResource{
		{Kind: "Secret", Namespace: "a", Name: "mine"}, {Kind: "Secret", Namespace: "b", Name: "theirs"},
	}}
	access := db.MergeAccess(grantOn("view", ""), grantOn("edit", "a"))
	got, visible := narrowGitopsRecord(record, access)
	if !visible || got.ResourcesHidden != 1 || len(got.Resources) != 1 || got.Resources[0].Name != "mine" {
		t.Fatalf("got %+v, want the Secret in a alone", got)
	}
	record.Remote = "elsewhere"
	if got, _ := narrowGitopsRecord(record, access); len(got.Resources) != 0 {
		t.Fatalf("another cluster's namespace a is not this one's: %+v", got.Resources)
	}
}

func TestPodOperationsAnswerForTheNamespaceAsked(t *testing.T) {
	env, _ := newRefusalEnv(t)
	cluster := env.store.addAgentCluster("edge", "dev", "kmg_agent-token")
	user := env.store.addUser("dana", "pw", db.RoleUser)
	holdBoth(env, user, cluster, "team", grantOn("view", "b"), grantOn("cluster-admin", "a"))
	serveRoles(t, env, cluster, func(_, _ string) string {
		return `{"resources":[{"name":"pods/resize","verbs":["update"]},{"name":"pods/dynamic","verbs":["get","update"]}]}`
	})
	for query, want := range map[string]bool{"": false, "?namespace=a": true, "?namespace=b": false} {
		rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/pod-operations"+query, env.tokenFor(t, user), nil)
		if got := decode[podOperations](t, rec); rec.Code != http.StatusOK || got.Containers != want {
			t.Errorf("%q: %d %+v, want containers %v", query, rec.Code, got, want)
		}
	}
	if rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(cluster.ID)+"/resources/pod-operations?namespace=c",
		env.tokenFor(t, user), nil); rec.Code != http.StatusForbidden {
		t.Errorf("a namespace outside the grants: want 403, got %d", rec.Code)
	}
}

// A scope names a team group only where the cluster is really told it.
func TestScopesNameOnlyTheTeamGroupsAsserted(t *testing.T) {
	env := newTestEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	user := env.store.addUser("dana", "pw", db.RoleUser)
	agent := env.store.addAgentCluster("edge", db.EnvDev, "agent-token")
	direct := env.store.addCluster("legacy", db.EnvDev)
	holdBoth(env, user, agent, "payments", grantOn("view", ""), grantOn("edit", "a"))
	holdBoth(env, user, direct, "ops", grantOn("view", ""), grantOn("edit", "a"))
	direct.AgentTeamGroups = "ops"

	type access struct {
		ID        uint        `json:"id"`
		ClusterID uint        `json:"cluster_id"`
		Scopes    []scopeView `json:"scopes"`
	}
	check := func(when string, cluster *db.Cluster, want []string) {
		t.Helper()
		byRoute := map[string][]access{
			"clusters": decode[struct {
				Clusters []access `json:"clusters"`
			}](t, env.do(t, http.MethodGet, "/api/v1/clusters", env.tokenFor(t, user), nil)).Clusters,
			"user access": decode[struct {
				Clusters []access `json:"clusters"`
			}](t, env.do(t, http.MethodGet, "/api/v1/users/"+itoa(user.ID)+"/access", env.tokenFor(t, admin), nil)).Clusters,
			"shell": {decode[access](t, env.do(t, http.MethodGet, shellPath(cluster.ID), env.tokenFor(t, user), nil))},
		}
		byRoute["shell"][0].ID = cluster.ID
		for route, rows := range byRoute {
			seen := 0
			for _, row := range rows {
				if row.ID != cluster.ID && row.ClusterID != cluster.ID {
					continue
				}
				for _, scope := range row.Scopes {
					seen++
					expect := []string{}
					if scope.Source == db.GrantSourceGroup {
						expect = want
					}
					if scope.TeamGroups == nil || !slices.Equal(scope.TeamGroups, expect) {
						t.Errorf("%s, %s: %+v, want team groups %v", when, route, scope, expect)
					}
				}
			}
			if seen != 2 {
				t.Errorf("%s, %s: %d scopes, want 2", when, route, seen)
			}
		}
	}

	check("not confirmed", agent, []string{})
	agent.AgentTeamGroups = "payments"
	check("confirmed", agent, []string{"kubemg:g:payments"})
	check("a direct-mode cluster", direct, []string{})
	user.ReadOnlyScope = db.ReadOnlyScopeAll
	check("read-only mode", agent, []string{})
}
