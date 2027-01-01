package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/internal/fakecluster"
	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/jit"
)

// The route walk in applications_test.go sees the server without just-in-time
// access and with the shell switched off. This one adds both, and also asks as
// somebody who has an ordinary grant on another cluster, so that a list has
// something to answer with.
func TestTheRestOfTheServerRefusesApplicationAccessToo(t *testing.T) {
	env := newAppEnvWith(t, func(opts *Options) {
		opts.ShellEnabled = true
		opts.JIT = jit.New(jit.Options{Store: opts.Store.(*fakeStore), Auditor: opts.Auditor, CallbackSecret: []byte("s")})
	})
	other := env.store.addAgentCluster("hers", db.EnvDev, "other-token")
	env.store.grant(env.dana.ID, other.ID, "view", nil)
	id := itoa(env.edge.ID)
	walked := 0
	for _, route := range env.router.Routes() {
		if slices.Contains(applicationRoutes, route.Path) || strings.HasPrefix(route.Path, "/api/v1/auth/") {
			continue
		}
		path := route.Path
		for _, param := range [][2]string{{":kind", "pods"}, {":namespace", "data"}, {":pod", "shop-web-1-a"}, {":name", "shop-web-1-a"},
			{"*path", "x"}, {"*filepath", "x"}, {"*any", "x"}} {
			path = strings.ReplaceAll(path, param[0], param[1])
		}
		segments := strings.Split(path, "/")
		for i, segment := range segments {
			if strings.HasPrefix(segment, ":") {
				segments[i] = id
			}
		}
		walked++
		env.kube.Forget()
		var body any
		if route.Method != http.MethodGet {
			body = map[string]any{"cluster_id": env.edge.ID, "namespace": "data", "name": "shop-web-1-a", "kind": "Pod", "role": "view",
				"container": "app", "replicas": 1, "command": []string{"sh"}, "question": "why", "token_ttl_seconds": 3600}
		}
		rec := env.do(t, route.Method, strings.Join(segments, "/")+"?namespace=data&cluster_id="+id+"&pod=shop-web-1-a&container=app", env.token, body)
		if asked := env.kube.Calls(); len(asked) > 0 {
			t.Errorf("%s %s asked the cluster for %v", route.Method, route.Path, asked)
		}
		if strings.Contains(rec.Body.String(), secretClusterName) || strings.Contains(rec.Body.String(), "pay-web") {
			t.Errorf("%s %s: %d %s", route.Method, route.Path, rec.Code, rec.Body)
		}
	}
	for _, wanted := range []string{"/api/v1/jit/requests", "/api/v1/clusters/:id/kubeconfig/generate"} {
		if !slices.ContainsFunc(env.router.Routes(), func(route gin.RouteInfo) bool { return route.Path == wanted }) {
			t.Errorf("%s was not walked", wanted)
		}
	}
	t.Logf("%d routes", walked)
	for _, call := range [][2]string{{"POST", "/api/v1/clusters/" + id + "/kubeconfig/generate"}, {"POST", "/api/v1/clusters/" + id + "/shell"},
		{"GET", "/api/v1/clusters/" + id + "/metrics"}, {"GET", "/api/v1/clusters/" + id + "/resources/pods"}} {
		if rec := env.do(t, call[0], call[1], env.token, map[string]any{"namespace": "data"}); rec.Code < 400 || rec.Code >= 500 {
			t.Errorf("%s %s: %d %s", call[0], call[1], rec.Code, rec.Body)
		}
	}
}

// newAppEnvWith is newAppEnv on a server with more switched on.
func newAppEnvWith(t *testing.T, adjust func(*Options)) *appEnv {
	t.Helper()
	auditor := &recordingAuditor{}
	env := newTestEnvWith(t, func(opts *Options) {
		opts.Auditor = auditor
		adjust(opts)
	})
	out := &appEnv{testEnv: env, audit: auditor, kube: fakecluster.ShopAndPay(),
		edge:  env.store.addAgentCluster(secretClusterName, db.EnvProd, "agent-token"),
		admin: env.store.addUser("admin", "pw", db.RoleAdmin), dana: env.store.addUser("dana", "pw", db.RoleUser)}
	out.adminToken, out.token = env.tokenFor(t, out.admin), env.tokenFor(t, out.dana)
	out.attach(t, out.edge)
	out.shop = out.create(t, "shop", "shop")
	out.give(t, out.shop, map[string]any{"cluster_id": out.edge.ID, "user_id": out.dana.ID, "level": "logs"})
	return out
}

// Criterion 10 for the account itself, and what an ordinary grant does to the
// console's own pages: nothing.
func TestTheAccountDecidesBeforeTheApplication(t *testing.T) {
	env := newAppEnv(t)
	paths := []string{"/api/v1/my/applications", env.mine(env.shop, "/pods"), env.mine(env.shop, "/pods/shop-web-1-a/logs")}
	proxied := "/api/v1/clusters/" + itoa(env.edge.ID) + "/proxy/api/v1/namespaces/data/pods"
	env.store.grant(env.dana.ID, env.edge.ID, "cluster-admin", nil)
	for _, path := range paths {
		if rec := env.do(t, http.MethodGet, path, env.token, nil); rec.Code != 200 || strings.Contains(rec.Body.String(), "pay") {
			t.Errorf("with a wider grant %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := env.do(t, http.MethodGet, env.mine(env.shop, "/pods/pay-web-1-a/logs"), env.token, nil); rec.Code != 404 {
		t.Errorf("the application's page opened another's log under a wider grant: %d", rec.Code)
	}
	env.store.users[env.dana.ID].IsActive = false
	env.store.access = map[uint]map[uint]db.UserClusterAccess{}
	for _, path := range append(paths, proxied) {
		if rec := env.do(t, http.MethodGet, path, env.token, nil); rec.Code != 401 && rec.Code != 403 {
			t.Errorf("a disabled account %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	env.store.users[env.dana.ID].IsActive = true
	for _, token := range []string{"", "not-a-token", env.token + "x"} {
		for _, path := range append(paths, proxied) {
			if rec := env.do(t, http.MethodGet, path, token, nil); rec.Code != 401 {
				t.Errorf("token %q %s: %d", token, path, rec.Code)
			}
		}
	}
	env.store.users[env.dana.ID].AccountType = db.AccountTypeMachine
	for _, path := range append(paths, proxied) {
		if rec := env.do(t, http.MethodGet, path, env.token, nil); rec.Code != 403 {
			t.Errorf("a machine account %s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

// A refused change of targets changes nothing, and taking the targets away takes
// the pages away. Two changes at once are tested on PostgreSQL, in pkg/db.
func TestTargetsRefusedAndTakenAway(t *testing.T) {
	env := newAppEnv(t)
	pay := env.create(t, "pay", "pay")
	for app, release := range map[uint]string{env.shop: "pay", pay: "shop"} {
		if rec := env.do(t, http.MethodPut, "/api/v1/applications/"+itoa(app)+"/targets", env.adminToken, env.targets(release)); rec.Code != http.StatusConflict {
			t.Errorf("app %d took %s: %d %s", app, release, rec.Code, rec.Body)
		}
	}
	rec := env.do(t, http.MethodGet, env.mine(env.shop, "/pods"), env.token, nil)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "pay") {
		t.Errorf("afterwards: %d %s", rec.Code, rec.Body)
	}
	// With the release taken out she reaches nothing.
	if rec := env.do(t, http.MethodPut, "/api/v1/applications/"+itoa(env.shop)+"/targets", env.adminToken, map[string]any{"targets": []any{}}); rec.Code != 200 {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body)
	}
	if rec := env.do(t, http.MethodGet, env.mine(env.shop, "/pods"), env.token, nil); rec.Code != 404 {
		t.Errorf("with no targets: %d %s", rec.Code, rec.Body)
	}
}

// Nothing secret in the pages, in a log's record or in an administrator's list.
func TestTheConsolePagesHoldNothingHidden(t *testing.T) {
	env := newAppEnv(t)
	env.give(t, env.shop, map[string]any{"cluster_id": env.edge.ID, "user_id": env.dana.ID, "level": "viewer"})
	for _, rest := range []string{"/pods", "/workloads", "/pods/shop-web-1-a/logs"} {
		rec := env.do(t, http.MethodGet, env.mine(env.shop, rest), env.token, nil)
		if rec.Code != 200 {
			t.Errorf("%s: %d %s", rest, rec.Code, rec.Body)
		}
		for _, word := range append(slices.Clone(fakecluster.Hidden), "pay", "RELEASE-CONTENT", "annotations") {
			if strings.Contains(rec.Body.String(), word) {
				t.Errorf("%s holds %q: %s", rest, word, rec.Body)
			}
		}
	}
	rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(env.edge.ID)+"/application-candidates?namespace=data", env.adminToken, nil)
	for _, event := range env.audit.all() {
		row := event.Path + event.Error + string(event.Diff)
		for _, word := range append(slices.Clone(fakecluster.Hidden), "RELEASE-CONTENT") {
			if strings.Contains(row, word) || strings.Contains(rec.Body.String(), word) {
				t.Errorf("%q is in %s or the candidates", word, row)
			}
		}
	}
	// A page token made for one application is no use on another, and an altered
	// one is a 400 and not a 500.
	for _, token := range []string{"x", "enc:v1:AAAA", strconv.Itoa(1)} {
		if rec := env.do(t, http.MethodGet, env.mine(env.shop, "/pods?continue="+token), env.token, nil); rec.Code != 400 {
			t.Errorf("token %q: %d %s", token, rec.Code, rec.Body)
		}
	}
	past := time.Now().Add(-time.Minute)
	env.store.appAccess[0].ExpiresAt = &past
	if rec := env.do(t, http.MethodGet, env.mine(env.shop, "/workloads"), env.token, nil); rec.Code != 404 {
		t.Errorf("expired: %d", rec.Code)
	}
}
