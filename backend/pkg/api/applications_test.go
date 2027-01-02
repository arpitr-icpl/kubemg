package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/internal/fakecluster"
	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

type appEnv struct {
	*testEnv
	audit             *recordingAuditor
	kube              *fakecluster.Cluster
	edge              *db.Cluster
	admin, dana       *db.User
	adminToken, token string
	shop              uint
	// broken makes the agent fail a call with these words.
	broken atomic.Pointer[func(path string) string]
}

const secretClusterName = "edge-do-not-show"

// newAppEnv is a server with one attached cluster holding shop and pay, and Dana
// with Logs only on shop, given the way an administrator gives it.
func newAppEnv(t *testing.T) *appEnv {
	t.Helper()
	env, auditor := newRefusalEnv(t)
	out := &appEnv{testEnv: env, audit: auditor, kube: fakecluster.ShopAndPay(),
		edge:  env.store.addAgentCluster(secretClusterName, db.EnvProd, "agent-token"),
		admin: env.store.addUser("admin", "pw", db.RoleAdmin), dana: env.store.addUser("dana", "pw", db.RoleUser)}
	out.adminToken, out.token = env.tokenFor(t, out.admin), env.tokenFor(t, out.dana)
	out.attach(t, out.edge)
	out.shop = out.create(t, "shop", "shop")
	out.give(t, out.shop, map[string]any{"cluster_id": out.edge.ID, "user_id": out.dana.ID, "level": "logs"})
	return out
}

// attach connects an agent that also sees the headers of each request.
func (e *appEnv) attach(t *testing.T, cluster *db.Cluster) {
	t.Helper()
	server := httptest.NewServer(e.router)
	t.Cleanup(server.Close)
	conn, err := dialAgent(t, server, cluster.AgentToken)
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	go func() {
		for {
			var message bastion.Message
			if conn.ReadJSON(&message) != nil {
				return
			}
			if message.Type != bastion.MessageRequest || message.Request == nil {
				continue
			}
			if broken := e.broken.Load(); broken != nil {
				if words := (*broken)(message.Request.Path); words != "" {
					_ = conn.WriteJSON(bastion.Message{Type: bastion.MessageResponse, ID: message.ID,
						Response: &bastion.Response{Error: words}})
					continue
				}
			}
			accept := strings.Join(message.Request.Header["Accept"], ",")
			status, body := e.kube.Get(message.Request.Path, accept)
			if conn.WriteJSON(bastion.Message{Type: bastion.MessageResponse, ID: message.ID,
				Response: &bastion.Response{Status: status, Body: body}}) != nil {
				return
			}
		}
	}()
	waitUntil(t, func() bool { return e.registry.Connected(cluster.ID) })
}

func (e *appEnv) create(t *testing.T, name, release string) uint {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/api/v1/applications", e.adminToken, map[string]any{"name": name, "description": "d"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body)
	}
	id := decode[applicationResponse](t, rec).ID
	rec = e.do(t, http.MethodPut, "/api/v1/applications/"+itoa(id)+"/targets", e.adminToken, e.targets(release))
	if rec.Code != http.StatusOK {
		t.Fatalf("targets of %s: %d %s", name, rec.Code, rec.Body)
	}
	return id
}

func (e *appEnv) targets(release string) map[string]any {
	return map[string]any{"targets": []any{map[string]any{"cluster_id": e.edge.ID, "namespace": "data",
		"kind": "helm_release", "value": release}}}
}

func (e *appEnv) give(t *testing.T, app uint, body map[string]any) applicationAccessResponse {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/api/v1/applications/"+itoa(app)+"/access", e.adminToken, body)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("give access: %d %s", rec.Code, rec.Body)
	}
	return decode[applicationAccessResponse](t, rec)
}

func (e *appEnv) mine(app uint, rest string) string {
	return "/api/v1/my/applications/" + itoa(app) + "/clusters/" + itoa(e.edge.ID) + rest
}

// applicationRoutes are the only routes access to an application opens. A route
// that starts to answer such a person has to be added here on purpose.
var applicationRoutes = []string{
	"/api/v1/my/applications",
	"/api/v1/my/applications/:id/clusters/:cluster/pods",
	"/api/v1/my/applications/:id/clusters/:cluster/workloads",
	"/api/v1/my/applications/:id/clusters/:cluster/pods/:pod/logs",
	// Decided call by call; see the tests in pkg/bastion.
	"/api/v1/clusters/:id/proxy/*path",
}

// Criterion 7. Dana calls every route there is, addressed at the cluster her
// application is on. None but those above may ask the cluster anything or answer
// with anything of it, its name included.
func TestNoOtherRouteAnswersSomebodyWithOnlyApplicationAccess(t *testing.T) {
	env := newAppEnv(t)
	cli := signInCLI(t, env.testEnv, env.dana).RefreshToken
	routes, open := env.router.Routes(), 0
	if len(routes) < 150 {
		t.Fatalf("only %d routes: the walk is not seeing the server", len(routes))
	}
	body := map[string]any{"cluster_id": env.edge.ID, "namespace": "data", "kind": "Pod", "name": "shop-web-1-a",
		"replicas": 1, "resource": "pods", "verb": "get", "k8s_role": "view", "reason": "because", "manifest": "x"}
	for _, route := range routes {
		if slices.Contains(applicationRoutes, route.Path) {
			open++
			continue
		}
		path := route.Path
		for _, param := range []string{":kind", ":name", ":pod", ":namespace", "*path", "*filepath", "*any"} {
			value := map[string]string{":kind": "metrics", ":pod": "shop-web-1-a", ":name": "shop", ":namespace": "data"}[param]
			path = strings.ReplaceAll(path, param, value)
		}
		segments := strings.Split(path, "/")
		for i, segment := range segments {
			if strings.HasPrefix(segment, ":") {
				segments[i] = itoa(env.edge.ID)
			}
		}
		path = strings.Join(segments, "/") + "?namespace=data&kind=Pod&name=shop-web-1-a&pod=shop-web-1-a&release=shop&query=up&cluster_id=" + itoa(env.edge.ID)
		token := env.token
		// The CLI's own two routes accept her by contract, and say only which
		// cluster to dial. Its other ones are asked with the CLI's credential.
		if strings.HasPrefix(route.Path, "/api/v1/auth/cli/") {
			if route.Path == "/api/v1/auth/cli/clusters" || route.Path == "/api/v1/auth/cli/credential" ||
				route.Path == "/api/v1/auth/cli/logout" {
				continue
			}
			token = cli
		}
		env.kube.Forget()
		var payload any
		if route.Method != http.MethodGet {
			payload = body
		}
		rec := env.do(t, route.Method, path, token, payload)
		if asked := env.kube.Calls(); len(asked) > 0 {
			t.Errorf("%s %s asked the cluster for %v", route.Method, route.Path, asked)
		}
		for _, word := range []string{secretClusterName, "shop-web", "pay-web", "RELEASE-CONTENT", "a line from"} {
			// A refusal may repeat the name it was asked about.
			if strings.Contains(rec.Body.String(), word) && (rec.Code < 400 || word == secretClusterName) {
				t.Errorf("%s %s answered %d with %q: %s", route.Method, route.Path, rec.Code, word, rec.Body)
			}
		}
	}
	if open != len(applicationRoutes)+8 {
		// The proxy route is registered once for each of nine methods.
		t.Errorf("%d routes on the list were found", open)
	}
}

func TestTheAssistantEndpointGivesNoApplicationAccess(t *testing.T) {
	env := newAppEnv(t)
	token := mcpTokenFor(t, env.testEnv, signInCLI(t, env.testEnv, env.dana))
	env.kube.Forget()
	for _, tool := range []string{"clusters_list", "pods_list", "pod_logs"} {
		rec := rpc(t, env.testEnv, token, "tools/call", map[string]any{"name": tool,
			"arguments": map[string]any{"cluster": env.edge.ID, "namespace": "data", "name": "shop-web-1-a"}})
		if strings.Contains(rec.Body.String(), secretClusterName) || strings.Contains(rec.Body.String(), "a line from") {
			t.Errorf("%s: %s", tool, rec.Body)
		}
	}
	if asked := env.kube.Calls(); len(asked) > 0 {
		t.Errorf("an assistant asked the cluster for %v", asked)
	}
}

func TestMyApplicationsAnswerTheContract(t *testing.T) {
	env := newAppEnv(t)
	rec := env.do(t, http.MethodGet, "/api/v1/my/applications", env.token, nil)
	list := decode[struct{ Items []myApplication }](t, rec)
	if rec.Code != 200 || len(list.Items) != 1 || len(list.Items[0].Clusters) != 1 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	entry := list.Items[0].Clusters[0]
	if entry.ClusterName != secretClusterName || !entry.Connected || entry.Level != "logs" || entry.ExpiresAt != nil ||
		!slices.Equal(entry.Namespaces, []string{"data"}) || entry.Pods == nil || *entry.Pods != (bastion.PodCount{Ready: 2, Total: 2}) {
		t.Fatalf("entry: %+v %+v", entry, entry.Pods)
	}

	rec = env.do(t, http.MethodGet, env.mine(env.shop, "/pods"), env.token, nil)
	pods := decode[struct {
		Items    []bastion.ApplicationPod
		Continue string
	}](t, rec)
	if rec.Code != 200 || len(pods.Items) != 2 || pods.Continue != "" {
		t.Fatalf("pods: %d %s", rec.Code, rec.Body)
	}
	pod := pods.Items[1]
	if pod.Name != "shop-web-1-a" || !pod.Ready || pod.Workload == nil || *pod.Workload != "Deployment/shop-web" ||
		len(pod.Containers) != 2 || !pod.Containers[0].Init || pod.Containers[0].Reason != "Completed" ||
		pod.Containers[1].State != "running" || pod.Containers[1].Restarts != 2 {
		t.Fatalf("pod: %+v", pod)
	}
	for _, word := range fakecluster.Hidden {
		if strings.Contains(rec.Body.String(), word) {
			t.Errorf("the pods hold %q", word)
		}
	}

	if rec = env.do(t, http.MethodGet, env.mine(env.shop, "/workloads"), env.token, nil); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "Logs only") {
		t.Fatalf("workloads at Logs only: %d %s", rec.Code, rec.Body)
	}
	env.give(t, env.shop, map[string]any{"cluster_id": env.edge.ID, "user_id": env.dana.ID, "level": "viewer"})
	rec = env.do(t, http.MethodGet, env.mine(env.shop, "/workloads"), env.token, nil)
	workloads := decode[struct{ Items []bastion.ApplicationWorkload }](t, rec)
	if rec.Code != 200 || len(workloads.Items) != 1 || workloads.Items[0].Name != "shop-web" || *workloads.Items[0].Ready != 1 ||
		!slices.Equal(workloads.Items[0].Images, []string{"registry.example/setup:1", "registry.example/app:1"}) {
		t.Fatalf("workloads: %d %s", rec.Code, rec.Body)
	}
}

func TestMyApplicationLogs(t *testing.T) {
	env := newAppEnv(t)
	logs := func(pod, query string) *httptest.ResponseRecorder {
		return env.do(t, http.MethodGet, env.mine(env.shop, "/pods/"+pod+"/logs"+query), env.token, nil)
	}
	env.kube.Forget()
	if rec := logs("shop-web-1-a", "?container=app&previous=true"); rec.Code != 200 || rec.Body.String() != "a line from shop-web-1-a\n" {
		t.Fatalf("her own: %d %s", rec.Code, rec.Body)
	}
	calls := env.kube.Calls()
	if last := calls[len(calls)-1]; !strings.HasSuffix(last, "/log?container=app&previous=true&tailLines=500") {
		t.Errorf("asked for %s", last)
	}
	want := logs("made-up", "")
	if want.Code != http.StatusNotFound || want.Body.String() != `{"error":"pod not found in this application"}` {
		t.Fatalf("a made-up pod: %d %s", want.Code, want.Body)
	}
	for _, pod := range []string{"pay-web-1-a", "pay-fake", "pay-liar", "pay-loose"} {
		if rec := logs(pod, ""); rec.Code != want.Code || rec.Body.String() != want.Body.String() {
			t.Errorf("%s: %d %s", pod, rec.Code, rec.Body)
		}
	}
	if rec := logs("shop-web-1-a", "?namespace=other"); rec.Code != http.StatusNotFound {
		t.Errorf("another namespace: %d", rec.Code)
	}
	for _, tail := range []string{"0", "5001", "x"} {
		if rec := logs("shop-web-1-a", "?tail="+tail); rec.Code != http.StatusBadRequest {
			t.Errorf("tail=%s: %d", tail, rec.Code)
		}
	}
}

func TestSomebodyElsesApplicationIsNotFound(t *testing.T) {
	env := newAppEnv(t)
	pay := env.create(t, "pay", "pay")
	other := env.tokenFor(t, env.store.addUser("eve", "pw", db.RoleUser))
	for _, rest := range []string{"/pods", "/workloads", "/pods/pay-web-1-a/logs"} {
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"another application": env.do(t, http.MethodGet, env.mine(pay, rest), env.token, nil),
			"one not there":       env.do(t, http.MethodGet, env.mine(9999, rest), env.token, nil),
			"another cluster": env.do(t, http.MethodGet, "/api/v1/my/applications/"+itoa(env.shop)+"/clusters/9999"+rest,
				env.token, nil),
			"no access":               env.do(t, http.MethodGet, env.mine(env.shop, rest), other, nil),
			"an admin without access": env.do(t, http.MethodGet, env.mine(env.shop, rest), env.adminToken, nil),
		} {
			if rec.Code != http.StatusNotFound || rec.Body.String() != `{"error":"application not found"}` {
				t.Errorf("%s%s: %d %s", name, rest, rec.Code, rec.Body)
			}
		}
	}
}

// Criterion 10 on the console, and access through a group.
func TestAccessEndsOnTheNextCallAndIsInheritedThroughAGroup(t *testing.T) {
	env := newAppEnv(t)
	group := env.store.addGroup("shop people")
	eve := env.store.addUser("eve", "pw", db.RoleUser)
	env.store.members[group.ID] = map[uint]bool{eve.ID: true}
	given := env.give(t, env.shop, map[string]any{"cluster_id": env.edge.ID, "group_id": group.ID, "level": "logs"})
	if given.User != nil || given.Group == nil || given.Group.Name != "shop people" {
		t.Fatalf("given: %+v", given)
	}
	eveToken := env.tokenFor(t, eve)
	ask := func() int { return env.do(t, http.MethodGet, env.mine(env.shop, "/pods"), eveToken, nil).Code }
	if ask() != http.StatusOK {
		t.Fatal("a member of the group cannot see the application")
	}
	past := time.Now().Add(-time.Second)
	last := len(env.store.appAccess) - 1
	env.store.appAccess[last].ExpiresAt = &past
	if got := ask(); got != http.StatusNotFound {
		t.Errorf("after expiry: %d", got)
	}
	env.store.appAccess[last].ExpiresAt = nil
	rec := env.do(t, http.MethodDelete, "/api/v1/applications/"+itoa(env.shop)+"/access/"+itoa(given.ID), env.adminToken, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	if got := ask(); got != http.StatusNotFound {
		t.Errorf("after removal: %d", got)
	}
	env.store.appsErr = errors.New("down")
	if rec := env.do(t, http.MethodGet, env.mine(env.shop, "/pods"), env.token, nil); rec.Code != http.StatusInternalServerError {
		t.Errorf("with the store down: %d %s", rec.Code, rec.Body)
	}
}

// One cluster that never answers costs the page a bounded wait and its own count.
func TestASilentClusterNeitherFailsNorHoldsTheList(t *testing.T) {
	env := newAppEnv(t)
	quiet := env.store.addAgentCluster("quiet", db.EnvDev, "quiet-token")
	gone := env.store.addAgentCluster("gone", db.EnvDev, "gone-token")
	server := httptest.NewServer(env.router)
	t.Cleanup(server.Close)
	if _, err := dialAgent(t, server, "quiet-token"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return env.registry.Connected(quiet.ID) })
	for _, cluster := range []*db.Cluster{quiet, gone} {
		at := env.store.at(env.shop)
		env.store.apps[at].Targets = append(env.store.apps[at].Targets, db.ApplicationTarget{ID: 90 + cluster.ID,
			ApplicationID: env.shop, ClusterID: cluster.ID, Namespace: "data", Kind: "helm_release", Value: "shop"})
		env.give(t, env.shop, map[string]any{"cluster_id": cluster.ID, "user_id": env.dana.ID, "level": "logs"})
	}
	started := time.Now()
	rec := env.do(t, http.MethodGet, "/api/v1/my/applications", env.token, nil)
	if took := time.Since(started); took > 3*time.Second {
		t.Errorf("the list took %s", took)
	}
	clusters := decode[struct{ Items []myApplication }](t, rec).Items[0].Clusters
	if len(clusters) != 3 {
		t.Fatalf("got %s", rec.Body)
	}
	for _, cluster := range clusters {
		if (cluster.Pods != nil) != (cluster.ClusterID == env.edge.ID) || cluster.Connected != (cluster.ClusterID != gone.ID) {
			t.Errorf("%s: connected %v, pods %v", cluster.ClusterName, cluster.Connected, cluster.Pods)
		}
	}
	if !strings.Contains(rec.Body.String(), `"pods":null`) {
		t.Error("a count that was not read is not null")
	}
}

// What the agent says of a failure names other people's objects. It is not in what
// the pages answer, nor in what /audit gives the person who asked.
func TestAnAgentsErrorStaysOutOfThePagesAndTheTrail(t *testing.T) {
	// Not the pod asked for below: a name the person typed is on their own record.
	const words = `Get "https://10.43.0.1:443/api/v1/namespaces/data/pods/pay-db-0?continue=Q09OVElOVUU": connection refused`
	env := newAppEnv(t)
	env.give(t, env.shop, map[string]any{"cluster_id": env.edge.ID, "user_id": env.dana.ID, "level": "viewer"})
	clean := func(where, body string) {
		t.Helper()
		for _, word := range []string{"10.43.0.1", "pay-db", "Q09OVElOVUU", "https://"} {
			if strings.Contains(body, word) {
				t.Errorf("%s holds %q: %s", where, word, body)
			}
		}
	}
	for _, at := range []string{"/pods?", "/deployments?", "/replicasets?", "/log?"} {
		broken := func(path string) string {
			if strings.Contains(path, at) {
				return words
			}
			return ""
		}
		env.broken.Store(&broken)
		failed := 0
		for _, rest := range []string{"/pods", "/workloads", "/pods/shop-web-1-a/logs", "/pods/pay-web-1-a/logs"} {
			rec := env.do(t, http.MethodGet, env.mine(env.shop, rest), env.token, nil)
			clean("after "+at+" "+rest, rec.Body.String())
			if rec.Code >= 500 {
				failed++
				if decode[struct{ Error string }](t, rec).Error == "" {
					t.Errorf("%s says nothing: %s", rest, rec.Body)
				}
			}
		}
		if failed == 0 {
			t.Errorf("%s failed nothing", at)
		}
		clean("the list", env.do(t, http.MethodGet, "/api/v1/my/applications", env.token, nil).Body.String())
	}
	always := func(string) string { return words }
	env.broken.Store(&always)
	path := "/api/v1/clusters/" + itoa(env.edge.ID) + "/application-candidates?namespace=data"
	if rec := env.do(t, http.MethodGet, path, env.adminToken, nil); !strings.Contains(rec.Body.String(), "connection refused") {
		t.Errorf("an administrator is not told why: %s", rec.Body)
	}

	readers := 0
	for _, event := range env.audit.all() {
		if event.UserID == 0 {
			readers++
		}
		env.store.audit = append(env.store.audit, db.AuditEvent{UserID: event.UserID, Username: event.Username, ClusterID: event.ClusterID,
			At: event.At, Verb: event.Verb, Path: event.Path, Status: event.Status, Error: event.Error})
	}
	if readers == 0 {
		t.Fatal("kubemg's own reads were not recorded")
	}
	for _, query := range []string{"", "?user_id=0", "?user_id=" + itoa(env.admin.ID), "?q=pay-db&since=2020-01-01T00:00:00Z"} {
		for _, route := range []string{"/api/v1/audit", "/api/v1/audit/export"} {
			body := env.do(t, http.MethodGet, route+query, env.token, nil).Body.String()
			clean(route+query, body)
			if strings.Contains(body, "application-reader") {
				t.Errorf("%s%s shows kubemg's own reads: %s", route, query, body)
			}
		}
	}
	if body := env.do(t, http.MethodGet, "/api/v1/audit", env.adminToken, nil).Body.String(); !strings.Contains(body, "application-reader") {
		t.Errorf("an administrator cannot find them: %s", body)
	}
}

// Criterion 12.
func TestOnlyAnAdministratorManagesApplications(t *testing.T) {
	env := newAppEnv(t)
	base := "/api/v1/applications"
	one := base + "/" + itoa(env.shop)
	before, _ := json.Marshal([]any{env.store.apps, env.store.appAccess})
	for _, call := range [][2]string{{"GET", base}, {"POST", base}, {"PATCH", one}, {"DELETE", one}, {"PUT", one + "/targets"},
		{"GET", one + "/access"}, {"POST", one + "/access"}, {"DELETE", one + "/access/1"},
		{"GET", "/api/v1/clusters/" + itoa(env.edge.ID) + "/application-candidates?namespace=data"}} {
		rec := env.do(t, call[0], call[1], env.token, map[string]any{"name": "mine", "cluster_id": env.edge.ID,
			"user_id": env.dana.ID, "level": "viewer", "targets": []any{}})
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d %s", call[0], call[1], rec.Code, rec.Body)
		}
	}
	if after, _ := json.Marshal([]any{env.store.apps, env.store.appAccess}); string(after) != string(before) {
		t.Errorf("something changed: %s", after)
	}
}

func TestApplicationRequestsAreChecked(t *testing.T) {
	env := newAppEnv(t)
	pay := env.create(t, "pay", "pay")
	direct := env.store.addCluster("direct", db.EnvDev)
	machine := env.store.addUser("ci", "pw", db.RoleUser)
	machine.AccountType = db.AccountTypeMachine
	env.kube.Add(fakecluster.Make("v1", "Service", "x", nil), fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "x", nil))
	target := func(cluster uint, namespace, kind, value string) map[string]any {
		return map[string]any{"targets": []any{map[string]any{"cluster_id": cluster, "namespace": namespace, "kind": kind, "value": value}}}
	}
	base := "/api/v1/applications"
	targets, access := base+"/"+itoa(pay)+"/targets", base+"/"+itoa(pay)+"/access"
	for name, one := range map[string]struct {
		method, path string
		body         map[string]any
		want         int
	}{
		"no name":            {"POST", base, map[string]any{"name": " "}, 400},
		"a name in use":      {"POST", base, map[string]any{"name": "shop"}, 409},
		"renamed onto one":   {"PATCH", base + "/" + itoa(pay), map[string]any{"name": "shop"}, 409},
		"not there":          {"PATCH", base + "/9999", map[string]any{"name": "x"}, 404},
		"no targets":         {"PUT", targets, map[string]any{}, 400},
		"another's target":   {"PUT", targets, env.targets("shop"), 409},
		"direct mode":        {"PUT", targets, target(direct.ID, "data", "helm_release", "x"), 400},
		"no such cluster":    {"PUT", targets, target(9999, "data", "helm_release", "x"), 400},
		"a bad namespace":    {"PUT", targets, target(env.edge.ID, "Data", "helm_release", "x"), 400},
		"a bad kind":         {"PUT", targets, target(env.edge.ID, "data", "label", "x"), 400},
		"a bad release":      {"PUT", targets, target(env.edge.ID, "data", "helm_release", "a/b"), 400},
		"a bad object":       {"PUT", targets, target(env.edge.ID, "data", "object", "kafka"), 400},
		"both holders":       {"POST", access, map[string]any{"cluster_id": env.edge.ID, "user_id": env.dana.ID, "group_id": 1, "level": "logs"}, 400},
		"no holder":          {"POST", access, map[string]any{"cluster_id": env.edge.ID, "level": "logs"}, 400},
		"a bad level":        {"POST", access, map[string]any{"cluster_id": env.edge.ID, "user_id": env.dana.ID, "level": "admin"}, 400},
		"already over":       {"POST", access, map[string]any{"cluster_id": env.edge.ID, "user_id": env.dana.ID, "level": "logs", "expires_at": "2020-01-01T00:00:00Z"}, 400},
		"nothing there":      {"POST", access, map[string]any{"cluster_id": direct.ID, "user_id": env.dana.ID, "level": "logs"}, 400},
		"no such person":     {"POST", access, map[string]any{"cluster_id": env.edge.ID, "user_id": 9999, "level": "logs"}, 400},
		"a machine account":  {"POST", access, map[string]any{"cluster_id": env.edge.ID, "user_id": machine.ID, "level": "logs"}, 400},
		"access not there":   {"DELETE", access + "/9999", nil, 404},
		"object, core group": {"PUT", targets, target(env.edge.ID, "data", "object", "Service/x"), 200},
		"object, a group":    {"PUT", targets, target(env.edge.ID, "data", "object", "Kafka.kafka.strimzi.io/x"), 200},
	} {
		rec := env.do(t, one.method, one.path, env.adminToken, one.body)
		if rec.Code != one.want || (rec.Code >= 400 && decode[struct{ Error string }](t, rec).Error == "") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if name == "another's target" && !strings.Contains(rec.Body.String(), `"application":{"id":`+itoa(env.shop)+`,"name":"shop"}`) {
			t.Errorf("the 409 does not say whose: %s", rec.Body)
		}
	}
}

// What a Helm release made is the release's, down to what an operator made of it.
func TestAnObjectOfAHelmReleaseIsNotATarget(t *testing.T) {
	env := newAppEnv(t)
	env.kube.Add(fakecluster.Workload("apps/v1", "Deployment", "by-hand", nil), fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "mine", nil),
		fakecluster.Pod("orphan", fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "gone", nil)))
	pay := env.create(t, "pay", "pay")
	put := func(values ...string) *httptest.ResponseRecorder {
		list := []any{map[string]any{"cluster_id": env.edge.ID, "namespace": "data", "kind": "helm_release", "value": "pay"}}
		for _, value := range values {
			list = append(list, map[string]any{"cluster_id": env.edge.ID, "namespace": "data", "kind": "object", "value": value})
		}
		return env.do(t, http.MethodPut, "/api/v1/applications/"+itoa(pay)+"/targets", env.adminToken, map[string]any{"targets": list})
	}
	refused := func(name string, rec *httptest.ResponseRecorder, status int, words string) {
		t.Helper()
		if rec.Code != status || !strings.Contains(decode[struct{ Error string }](t, rec).Error, words) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if targets := env.store.apps[env.store.at(pay)].Targets; len(targets) != 1 {
			t.Errorf("%s changed the targets: %+v", name, targets)
		}
	}
	for _, value := range []string{"Deployment.apps/shop-web", "ReplicaSet.apps/shop-web-1", "Pod/shop-web-1-a", "Service/shop-web",
		"Kafka.kafka.strimzi.io/shop-bus", "StrimziPodSet.core.strimzi.io/shop-bus-kafka"} {
		refused(value, put(value), http.StatusConflict, value+" belongs to the Helm release shop; add that release instead")
	}
	refused("not there", put("Deployment.apps/nowhere"), http.StatusBadRequest, "there is no Deployment.apps/nowhere in data")
	refused("a group not there", put("Thing.example.com/x"), http.StatusBadRequest, "there is no")
	refused("an owner that is gone", put("Pod/orphan"), http.StatusBadGateway, "could not be followed")
	for _, broken := range []string{"/deployments/by-hand", "/apis/kafka.strimzi.io"} {
		env.kube.Fail = func(path string) int {
			if strings.HasSuffix(path, broken) {
				return http.StatusInternalServerError
			}
			return 0
		}
		value := map[bool]string{true: "Deployment.apps/by-hand", false: "Kafka.kafka.strimzi.io/mine"}[strings.HasPrefix(broken, "/deployments")]
		refused("unreadable "+value, put(value), http.StatusBadGateway, "could not check "+value)
	}
	env.kube.Fail = nil
	if rec := put("Deployment.apps/by-hand", "Kafka.kafka.strimzi.io/mine"); rec.Code != http.StatusOK {
		t.Fatalf("her own objects: %d %s", rec.Code, rec.Body)
	}
	// Already targets, they stay while they cannot be read, and are refused once a
	// release has taken them.
	env.kube.Fail = func(string) int { return http.StatusInternalServerError }
	if rec := put("Deployment.apps/by-hand"); rec.Code != http.StatusOK {
		t.Errorf("one that was there: %d %s", rec.Code, rec.Body)
	}
	env.kube.Fail = nil
	env.kube.Add(fakecluster.Release(fakecluster.Workload("apps/v1", "Deployment", "by-hand", nil), "shop"))
	if rec := put("Deployment.apps/by-hand"); rec.Code != http.StatusConflict {
		t.Errorf("one a release has taken: %d %s", rec.Code, rec.Body)
	}
	// A cluster that is not connected cannot say.
	gone := env.store.addAgentCluster("gone", db.EnvDev, "gone-token")
	rec := env.do(t, http.MethodPut, "/api/v1/applications/"+itoa(pay)+"/targets", env.adminToken, map[string]any{"targets": []any{
		map[string]any{"cluster_id": gone.ID, "namespace": "data", "kind": "object", "value": "Service/x"}}})
	if rec.Code != http.StatusBadGateway {
		t.Errorf("no agent: %d %s", rec.Code, rec.Body)
	}
}

// What is offered, what may be saved and what then gives access are one answer.
func TestOfferedSavedAndReachedAgree(t *testing.T) {
	env := newAppEnv(t)
	cases := map[string]struct {
		notes object
		want  bool
	}{
		"none": {object{}, true},
		"far":  {object{"meta.helm.sh/release-name": "tools", "meta.helm.sh/release-namespace": "tools"}, true},
		// The release's record is not there, so nothing else says it exists.
		"here":     {object{"meta.helm.sh/release-name": "unlisted", "meta.helm.sh/release-namespace": "data"}, false},
		"nameless": {object{"meta.helm.sh/release-namespace": "tools"}, false},
		"homeless": {object{"meta.helm.sh/release-name": "tools"}, false},
		"odd":      {object{"meta.helm.sh/release-name": "tools", "meta.helm.sh/release-namespace": "Not A Namespace"}, false},
	}
	for name, one := range cases {
		made := fakecluster.Workload("apps/v1", "Deployment", name, nil)
		made["metadata"].(object)["annotations"] = one.notes
		set := fakecluster.Workload("apps/v1", "ReplicaSet", name+"-1", made)
		env.kube.Add(made, set, fakecluster.Pod(name+"-1-a", set))
	}
	rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(env.edge.ID)+"/application-candidates?namespace=data", env.adminToken, nil)
	offered := map[string]bool{}
	for _, one := range decode[struct{ Objects []objectCandidate }](t, rec).Objects {
		offered[one.Name] = true
	}
	for name, one := range cases {
		app := decode[applicationResponse](t, env.do(t, http.MethodPost, "/api/v1/applications", env.adminToken, map[string]any{"name": "app-" + name})).ID
		status, body := env.putObjects(t, app, "Deployment.apps/"+name)
		if offered[name] != one.want || (status == http.StatusOK) != one.want || (!one.want && status != http.StatusConflict) {
			t.Errorf("%s: offered %v, saved %d %s", name, offered[name], status, body)
		}
		if !one.want {
			continue
		}
		env.give(t, app, map[string]any{"cluster_id": env.edge.ID, "user_id": env.dana.ID, "level": "logs"})
		if rec := env.do(t, http.MethodGet, env.mine(app, "/pods"), env.token, nil); !strings.Contains(rec.Body.String(), name+"-1-a") {
			t.Errorf("%s was saved and gives nothing: %d %s", name, rec.Code, rec.Body)
		}
		// What the object owns is not a target beside it, and the answer says whose it is.
		status, body = env.putObjects(t, app, "Pod/"+name+"-1-a")
		if status != http.StatusConflict || !strings.Contains(body, "Pod/"+name+"-1-a belongs to Deployment.apps/"+name+"; add that instead") {
			t.Errorf("a pod of %s: %d %s", name, status, body)
		}
	}
	if _, body := env.putObjects(t, env.shop, "Deployment.apps/here"); !strings.Contains(body, "Helm release unlisted; add that release instead") {
		t.Errorf("the release is not named: %s", body)
	}
	// A pod of an operator's resource, by hand.
	mine := fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "mine", nil)
	env.kube.Add(mine, fakecluster.Pod("mine-0", mine))
	if status, body := env.putObjects(t, env.shop, "Pod/mine-0"); status != http.StatusConflict || !strings.Contains(body, "belongs to Kafka.kafka.strimzi.io/mine") {
		t.Errorf("a pod of a custom resource: %d %s", status, body)
	}
}

// The same rule on PostgreSQL is TestRemovingTheLastTargetOnAClusterRemovesItsAccessPostgres.
func TestTheLastTargetOnAClusterTakesItsAccessAndIsRecorded(t *testing.T) {
	env := newAppEnv(t)
	other := env.store.addAgentCluster("second", db.EnvDev, "second-token")
	on := func(cluster uint, value string) map[string]any {
		return map[string]any{"cluster_id": cluster, "namespace": "data", "kind": "helm_release", "value": value}
	}
	put := func(targets ...any) {
		t.Helper()
		if rec := env.do(t, http.MethodPut, "/api/v1/applications/"+itoa(env.shop)+"/targets", env.adminToken,
			map[string]any{"targets": targets}); rec.Code != http.StatusOK {
			t.Fatalf("targets: %d %s", rec.Code, rec.Body)
		}
	}
	put(on(env.edge.ID, "shop"), on(other.ID, "shop"))
	env.give(t, env.shop, map[string]any{"cluster_id": other.ID, "user_id": env.dana.ID, "level": "viewer"})
	put(on(env.edge.ID, "another"), on(other.ID, "shop"))
	if len(env.store.appAccess) != 2 {
		t.Fatalf("swapping one target for another ended access: %+v", env.store.appAccess)
	}
	put(on(other.ID, "shop"))
	if left := env.store.appAccess; len(left) != 1 || left[0].ClusterID != other.ID {
		t.Fatalf("left: %+v", left)
	}
	put(on(other.ID, "shop"), on(env.edge.ID, "shop"))
	if rec := env.do(t, http.MethodGet, env.mine(env.shop, "/pods"), env.token, nil); rec.Code != http.StatusNotFound {
		t.Errorf("the target came back and the access with it: %d %s", rec.Code, rec.Body)
	}
	revoked := []bastion.Event{}
	for _, event := range env.audit.all() {
		if event.Verb == verbApplicationRevoke {
			revoked = append(revoked, event)
		}
	}
	if len(revoked) != 1 || revoked[0].UserID != env.admin.ID || revoked[0].ClusterID != env.edge.ID || revoked[0].Name != "shop" ||
		!strings.Contains(string(revoked[0].Diff), "user dana") {
		t.Errorf("recorded: %+v", revoked)
	}
}

func TestEveryApplicationChangeIsRecordedWithBeforeAndAfter(t *testing.T) {
	env := newAppEnv(t)
	one := "/api/v1/applications/" + itoa(env.shop)
	env.give(t, env.shop, map[string]any{"cluster_id": env.edge.ID, "user_id": env.dana.ID, "level": "viewer"})
	env.do(t, http.MethodPatch, one, env.adminToken, map[string]any{"description": "new words"})
	env.do(t, http.MethodDelete, one+"/access/"+itoa(env.store.appAccess[0].ID), env.adminToken, nil)
	env.do(t, http.MethodDelete, one, env.adminToken, nil)
	want := map[string]string{
		verbApplicationCreate: "shop", verbApplicationTargets: "helm_release shop", verbApplicationGrant: `"new":"viewer"`,
		verbApplicationUpdate: "new words", verbApplicationRevoke: "user dana", verbApplicationDelete: "removed",
	}
	seen := map[string]string{}
	for _, event := range env.audit.all() {
		if _, ours := want[event.Verb]; ours {
			if event.UserID != env.admin.ID || event.Name != "shop" || len(event.Verb) > 20 {
				t.Errorf("record: %+v", event)
			}
			seen[event.Verb] += string(event.Diff)
		}
	}
	for verb, words := range want {
		if !strings.Contains(seen[verb], words) {
			t.Errorf("%s does not say %q: %s", verb, words, seen[verb])
		}
	}
}

func TestCandidatesAreNamesOnly(t *testing.T) {
	env := newAppEnv(t)
	env.kube.Add(fakecluster.Workload("apps/v1", "Deployment", "by-hand", nil))
	path := "/api/v1/clusters/" + itoa(env.edge.ID) + "/application-candidates?namespace="
	rec := env.do(t, http.MethodGet, path+"data", env.adminToken, nil)
	body := rec.Body.String()
	want := `{"incomplete":false,"objects":[{"kind":"Deployment","group":"apps","name":"by-hand","namespace":"data"},` +
		`{"kind":"Pod","group":"","name":"pay-loose","namespace":"data"}],"reason":"","releases":[` +
		`{"name":"pay","namespace":"data","application":null},{"name":"shop","namespace":"data","application":{"id":` +
		itoa(env.shop) + `,"name":"shop"}}]}`
	if rec.Code != 200 || body != want {
		t.Fatalf("got %d %s\nwant %s", rec.Code, body, want)
	}
	env.kube.Fail = func(path string) int {
		if strings.HasSuffix(path, "/secrets") {
			return http.StatusForbidden
		}
		return 0
	}
	if rec = env.do(t, http.MethodGet, path+"data", env.adminToken, nil); !strings.Contains(rec.Body.String(), `"incomplete":true`) {
		t.Errorf("a read that failed: %s", rec.Body)
	}
	if rec = env.do(t, http.MethodGet, path, env.adminToken, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("no namespace: %d", rec.Code)
	}
}

func TestMeSaysWhichKindsOfAccessThereAre(t *testing.T) {
	env := newAppEnv(t)
	me := func(token string) (bool, bool) {
		out := decode[userResponse](t, env.do(t, http.MethodGet, "/api/v1/auth/me", token, nil))
		return *out.ApplicationAccess, *out.ClusterAccess
	}
	if apps, clusters := me(env.token); !apps || clusters {
		t.Errorf("dana: %v %v", apps, clusters)
	}
	if apps, clusters := me(env.adminToken); apps || !clusters {
		t.Errorf("admin: %v %v", apps, clusters)
	}
	env.store.grant(env.dana.ID, env.edge.ID, "view", []string{"data"})
	if apps, clusters := me(env.token); !apps || !clusters {
		t.Errorf("dana with a grant: %v %v", apps, clusters)
	}
}

// The console counts this list for the sidebar's "+N" chip, so an application's
// clusters must not be in it, however many there are.
func TestTheClusterListIsEmptyForSomebodyWithOnlyApplicationAccess(t *testing.T) {
	env := newAppEnv(t)
	out := decode[struct {
		Clusters []clusterResponse `json:"clusters"`
	}](t, env.do(t, http.MethodGet, "/api/v1/clusters", env.token, nil))
	if len(out.Clusters) != 0 {
		t.Errorf("dana is listed %+v", out.Clusters)
	}
}

func TestTheCLIReachesAnApplicationsCluster(t *testing.T) {
	env := newAppEnv(t)
	refresh := signInCLI(t, env.testEnv, env.dana).RefreshToken
	list := decode[struct{ Clusters []cliCluster }](t, env.do(t, http.MethodGet, "/api/v1/auth/cli/clusters", refresh, nil)).Clusters
	if len(list) != 1 || list[0].Role != "application" || !slices.Equal(list[0].Namespaces, []string{"data"}) || list[0].Server == "" ||
		!slices.Equal(list[0].Applications, []cliApplication{{"shop", "logs"}}) {
		t.Fatalf("clusters: %+v", list)
	}
	rec := cliCredential(t, env.testEnv, refresh, map[string]any{"cluster_id": env.edge.ID})
	if rec.Code != 200 {
		t.Fatalf("credential: %d %s", rec.Code, rec.Body)
	}
	token := decode[cliCredentialResponse](t, rec).Token
	proxy := "/api/v1/clusters/" + itoa(env.edge.ID) + "/proxy/api/v1/namespaces/data/"
	if rec = env.do(t, http.MethodGet, proxy+"pods/shop-web-1-a", token, nil); rec.Code != 200 {
		t.Errorf("kubectl with it: %d %s", rec.Code, rec.Body)
	}
	if rec = env.do(t, http.MethodGet, proxy+"secrets", token, nil); rec.Code != 403 {
		t.Errorf("helm with it: %d %s", rec.Code, rec.Body)
	}
	if rec = cliCredential(t, env.testEnv, refresh, map[string]any{"cluster_id": env.edge.ID, "namespace": "other"}); rec.Code != 403 {
		t.Errorf("another namespace: %d", rec.Code)
	}
	rec = cliCredential(t, env.testEnv, refresh, map[string]any{"cluster_id": env.edge.ID, "static": true, "ttl_seconds": 3600})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"namespace":"data"`) {
		t.Errorf("a file: %d %s", rec.Code, rec.Body)
	}
	env.store.appAccess = nil
	if rec = cliCredential(t, env.testEnv, refresh, map[string]any{"cluster_id": env.edge.ID}); rec.Code != 403 {
		t.Errorf("after removal: %d", rec.Code)
	}
	if rec = env.do(t, http.MethodGet, proxy+"pods/shop-web-1-a", token, nil); rec.Code != 403 {
		t.Errorf("the old credential after removal: %d", rec.Code)
	}
}
