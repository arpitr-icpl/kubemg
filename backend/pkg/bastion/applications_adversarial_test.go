package bastion

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/internal/fakecluster"
	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/guardrails"
)

// These come from trying to break application access. The strongest of them
// compares two clusters, one with "pay" in it and one without: whatever Dana
// asks, she must not be able to tell which of the two she is looking at.

type object = fakecluster.Object

// inNamespace moves an object out of "data".
func inNamespace(o object, namespace string) object {
	o["metadata"].(map[string]any)["namespace"] = namespace
	return o
}

func withUID(o object, uid string) object {
	o["metadata"].(map[string]any)["uid"] = uid
	return o
}

func owners(o object, refs ...object) object {
	list := []any{}
	for _, ref := range refs {
		list = append(list, ref)
	}
	o["metadata"].(map[string]any)["ownerReferences"] = list
	return o
}

func about(event, subject object) object {
	event["involvedObject"] = fakecluster.Owner(subject)
	event["involvedObject"].(object)["namespace"] = "data"
	return event
}

// everyKind puts one object of each readable kind in the cluster for a release.
func everyKind(c *fakecluster.Cluster, release string) {
	made := func(o object) object { return fakecluster.Release(o, release) }
	stateful := made(fakecluster.Workload("apps/v1", "StatefulSet", release+"-db", nil))
	daemon := made(fakecluster.Workload("apps/v1", "DaemonSet", release+"-node", nil))
	cron := made(fakecluster.Make("batch/v1", "CronJob", release+"-nightly", nil))
	cron["spec"] = object{"schedule": "0 1 * * *", "jobTemplate": object{
		"metadata": object{"annotations": object{"x": "ANNOTATION-VALUE"}},
		"spec":     object{"template": object{"spec": fakecluster.PodSpec()}}}}
	job := fakecluster.Workload("batch/v1", "Job", release+"-nightly-1", cron)
	ingress := made(fakecluster.Make("networking.k8s.io/v1", "Ingress", release+"-in", nil))
	ingress["spec"] = object{"rules": []any{object{"host": release + ".example"}}}
	scaler := made(fakecluster.Make("autoscaling/v2", "HorizontalPodAutoscaler", release+"-hpa", nil))
	scaler["spec"] = object{"maxReplicas": 3, "metrics": []any{object{"type": "External", "external": object{
		"metric": object{"name": "q", "selector": object{"matchLabels": object{"k": "BRAND-NEW-FIELD"}}}}}}}
	c.Add(stateful, daemon, cron, job, ingress, scaler,
		fakecluster.Pod(release+"-db-0", stateful), fakecluster.Pod(release+"-node-x", daemon),
		fakecluster.Pod(release+"-nightly-1-z", job),
		about(fakecluster.Make("v1", "Event", release+"-db.9", nil), stateful))
}

// shopAlone is the same cluster with nothing in it but shop.
func shopAlone(full *fakecluster.Cluster, names []string) *fakecluster.Cluster {
	alone := fakecluster.New()
	for _, collection := range names {
		_, body := full.Get(collection, "application/json")
		var list struct{ Items []object }
		_ = json.Unmarshal(body, &list)
		for _, item := range list.Items {
			if strings.Contains(item["metadata"].(map[string]any)["name"].(string), "shop") {
				alone.Add(item)
			}
		}
	}
	return alone
}

var readable = []string{
	"/api/v1/namespaces/data/pods", "/api/v1/namespaces/data/services", "/api/v1/namespaces/data/events",
	"/apis/apps/v1/namespaces/data/deployments", "/apis/apps/v1/namespaces/data/statefulsets",
	"/apis/apps/v1/namespaces/data/daemonsets", "/apis/apps/v1/namespaces/data/replicasets",
	"/apis/batch/v1/namespaces/data/jobs", "/apis/batch/v1/namespaces/data/cronjobs",
	"/apis/networking.k8s.io/v1/namespaces/data/ingresses",
	"/apis/autoscaling/v2/namespaces/data/horizontalpodautoscalers",
}

// Criteria 1, 4, 5 and 6 together.
func TestNothingAnswersDifferentlyBecauseAnotherApplicationIsThere(t *testing.T) {
	accepts := []string{"", "*/*", "application/json", kubectlAccept, "application/json;as=Table;g=meta.k8s.io;v=v1beta1",
		"application/json;as=Table;v=v1;g=meta.k8s.io;includeObject=Object", "application/yaml, */*;q=0.1",
		"application/json;stream=watch", "application/json;as=APIGroupDiscoveryList;g=apidiscovery.k8s.io;v=v2,application/json"}
	queries := []string{"", "limit=1", "limit=2", "limit=3", "limit=0", "limit=-1", "limit=x", "limit=99999999999999999999",
		"limit=1&limit=500", "includeObject=Object", "includeObject=Metadata", "includeObject=None", "includeObject=Object&includeObject=None",
		"labelSelector=app%3Dpay", "labelSelector=app%21%3Dshop", "labelSelector=app%3Dshop", "labelSelector=%21app",
		"fieldSelector=metadata.name%3Dpay-web-1-a", "fieldSelector=metadata.name%3Dpay-db-0", "fieldSelector=metadata.name%3Dshop-web-1-a",
		"resourceVersion=0", "resourceVersion=0&limit=1", "resourceVersion=77&resourceVersionMatch=Exact", "resourceVersion=0&resourceVersionMatch=NotOlderThan",
		"watch=false", "watch=0&watch=1", "pretty=true", "sendInitialEvents=true", "timeoutSeconds=1", "allowWatchBookmarks=true",
		"continue=", "continue=cGF5LXdlYi0xLWE%3D", "continue=enc:v1:AAAA", "%6cimit=1", "limit=1;continue=x", "export=true"}
	for _, level := range []string{db.ApplicationLevelLogs, db.ApplicationLevelViewer} {
		both, alone := newAppHarness(t, level), newAppHarness(t, level)
		everyKind(both.cluster, "pay")
		everyKind(both.cluster, "shop")
		alone.cluster = shopAlone(both.cluster, append(slices.Clone(readable),
			"/apis/kafka.strimzi.io/v1/namespaces/data/kafkas", "/apis/core.strimzi.io/v1/namespaces/data/strimzipodsets"))
		both.proxy.limiter, alone.proxy.limiter = NewRateLimiter(RateLimit{PerSecond: 100000, Burst: 100000}), NewRateLimiter(RateLimit{PerSecond: 100000, Burst: 100000})
		served := 0
		for i, path := range readable {
			forms := accepts
			if i > 0 {
				// Every kind takes the same code; one is asked in every form.
				forms = []string{"application/json", kubectlAccept}
			}
			for _, accept := range forms {
				for _, query := range queries {
					ask := path + "?" + query
					gotStatus, got := both.ask(t, http.MethodGet, ask, accept)
					wantStatus, want := alone.ask(t, http.MethodGet, ask, accept)
					// A sealed token is different each time; where it points is
					// followed in the next test.
					if gotStatus != wantStatus || unsealed(got) != unsealed(want) {
						t.Fatalf("%s: %s as %q tells pay is there: %d %s\nwithout it %d %s", level, ask, accept, gotStatus, got, wantStatus, want)
					}
					if gotStatus == http.StatusOK {
						served++
					}
					clean(t, got)
					// A sealed token is random base64, and now and then spells "pay".
					if strings.Contains(strings.ReplaceAll(unsealed(got), "payload", ""), "pay") && gotStatus == http.StatusOK {
						t.Fatalf("%s: %s as %q names pay: %s", level, ask, accept, got)
					}
				}
			}
			for _, verb := range []string{"HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE", "TRACE", "PROPFIND"} {
				for _, name := range []string{"/pay-web-1-a", "/pay-web", "/pay-db", ""} {
					gotStatus, got := both.ask(t, verb, path+name, "application/json")
					wantStatus, want := alone.ask(t, verb, path+name, "application/json")
					if gotStatus != wantStatus || got != want || gotStatus < 400 {
						t.Errorf("%s %s%s: %d %s, without pay %d %s", verb, path, name, gotStatus, got, wantStatus, want)
					}
				}
			}
			for _, name := range []string{"pay-web-1-a", "pay-web", "pay-db", "pay-db-0", "pay-web-1", "pay-in", "pay-hpa", "pay-nightly", "pay-db.9"} {
				for _, accept := range accepts {
					gotStatus, got := both.ask(t, http.MethodGet, path+"/"+name, accept)
					wantStatus, want := alone.ask(t, http.MethodGet, path+"/"+name, accept)
					if gotStatus != wantStatus || got != want || gotStatus < 400 {
						t.Errorf("GET %s/%s as %q: %d %s, without pay %d %s", path, name, accept, gotStatus, got, wantStatus, want)
					}
				}
			}
		}
		if served < 200 {
			t.Fatalf("only %d answers were compared", served)
		}
	}
}

// unsealed blanks a continue token, leaving that there was one.
func unsealed(body string) string {
	before, after, ok := strings.Cut(body, `"continue":"`)
	if !ok {
		return body
	}
	_, rest, _ := strings.Cut(after, `"`)
	return before + `"continue":"X"` + rest
}

// Criterion 6 for every kind a Viewer reads, whole and as a table.
func TestAViewerReadsEveryKindMasked(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelViewer)
	everyKind(h.cluster, "shop")
	for path, name := range map[string]string{
		readable[0]: "shop-web-1-a", readable[1]: "shop-web", readable[2]: "shop-db.9", readable[3]: "shop-web",
		readable[4]: "shop-db", readable[5]: "shop-node", readable[6]: "shop-web-1", readable[7]: "shop-nightly-1",
		readable[8]: "shop-nightly", readable[9]: "shop-in", readable[10]: "shop-hpa",
	} {
		for _, accept := range []string{"application/json", kubectlAccept} {
			for _, ask := range []string{path, path + "/" + name, path + "?includeObject=Object"} {
				status, body := h.ask(t, http.MethodGet, ask, accept)
				if status != http.StatusOK || !strings.Contains(body, name) {
					t.Errorf("%s: %d %s", ask, status, body)
				}
				clean(t, body)
				for _, field := range []string{"annotations", "\"env\"", "\"command\"", "\"args\"", "Probe", "managedFields", "PASSWORD"} {
					if strings.Contains(body, field) {
						t.Errorf("%s holds %s: %s", ask, field, body)
					}
				}
			}
		}
	}
	for _, event := range h.audit.events() {
		row := fmt.Sprintf("%+v", event)
		for _, word := range fakecluster.Hidden {
			if strings.Contains(row, word) {
				t.Errorf("an audit row holds %q: %s", word, row)
			}
		}
	}
}

// A continue token works for the person, the list and the namespace it was made
// for, and altered it works for nobody.
func TestAContinueTokenCannotBeMovedOrAltered(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelViewer)
	next := func(path string) string {
		_, body := h.ask(t, http.MethodGet, path, "application/json")
		var list struct {
			Metadata struct{ Continue string } `json:"metadata"`
		}
		_ = json.Unmarshal([]byte(body), &list)
		return list.Metadata.Continue
	}
	token := next(podsPath + "?limit=1")
	if token == "" {
		t.Fatal("no token")
	}
	use := func(path, token string) (int, string) {
		joined := "?"
		if strings.Contains(path, "?") {
			joined = "&"
		}
		return h.ask(t, http.MethodGet, path+joined+"continue="+url.QueryEscape(token), "application/json")
	}
	if status, body := use(podsPath, token); status != 200 || !slices.Equal(podNames(t, body), shopPods[1:]) {
		t.Fatalf("her own: %d %s", status, body)
	}
	for name, path := range map[string]string{"another kind": readable[3], "another selector": podsPath + "?labelSelector=app%3Dshop",
		"another field": podsPath + "?fieldSelector=metadata.name%3Dpay-web-1-a", "services": readable[1]} {
		if status, body := use(path, token); status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	for i := 7; i < len(token); i += 5 {
		letter := "A"
		if token[i] == 'A' {
			letter = "B"
		}
		if status, _ := use(podsPath, token[:i]+letter+token[i+1:]); status != http.StatusBadRequest {
			t.Errorf("altered at %d: %d", i, status)
		}
	}
	eve := h.addUser(10, "eve", db.SystemRoleUser)
	h.apps.set(10, releaseGrant("pay", db.ApplicationLevelViewer))
	dana := h.dana
	h.dana = eve
	if status, body := use(podsPath, token); status != http.StatusBadRequest || strings.Contains(body, "shop") {
		t.Errorf("somebody else's token: %d %s", status, body)
	}
	h.dana = dana
	// Moved to another of her own applications it may start late, but never
	// shows what that access does not cover.
	h.apps.set(9, releaseGrant("pay", db.ApplicationLevelViewer))
	if status, body := use(podsPath, token); status == 200 && strings.Contains(body, "shop") {
		t.Errorf("shop's pods after shop was taken away: %s", body)
	}
	h.apps.set(9)
	if status, _ := use(podsPath, token); status != http.StatusForbidden {
		t.Errorf("with no access left: %d", status)
	}
}

// Criterion 4 and the ways an owner can be made up.
func TestAnOwnerThatDoesNotAddUpOwnsNothing(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	set := fakecluster.Make("apps/v1", "ReplicaSet", "shop-web-1", nil)
	ref := func(change func(object)) object {
		made := fakecluster.Owner(set)
		change(made)
		return made
	}
	pods := map[string]object{
		"no-uid":          owners(fakecluster.Pod("no-uid", nil), ref(func(o object) { delete(o, "uid") })),
		"empty-uid":       owners(fakecluster.Pod("empty-uid", nil), ref(func(o object) { o["uid"] = "" })),
		"not-controller":  owners(fakecluster.Pod("not-controller", nil), ref(func(o object) { o["controller"] = false })),
		"controller-gone": owners(fakecluster.Pod("controller-gone", nil), ref(func(o object) { delete(o, "controller") })),
		"wrong-kind":      owners(fakecluster.Pod("wrong-kind", nil), ref(func(o object) { o["kind"] = "StatefulSet" })),
		"wrong-group":     owners(fakecluster.Pod("wrong-group", nil), ref(func(o object) { o["apiVersion"] = "kafka.strimzi.io/v1" })),
		"wrong-name":      owners(fakecluster.Pod("wrong-name", nil), ref(func(o object) { o["name"] = "pay-web-1" })),
		"query-name":      owners(fakecluster.Pod("query-name", nil), ref(func(o object) { o["name"] = "shop-web-1?x=1" })),
		"pay-first": owners(fakecluster.Pod("pay-first", nil),
			fakecluster.Owner(fakecluster.Make("apps/v1", "ReplicaSet", "pay-web-1", nil)), ref(func(object) {})),
		"pod-without-uid": withUID(fakecluster.Pod("pod-without-uid", set), ""),
		"self":            owners(fakecluster.Pod("self", nil), fakecluster.Owner(fakecluster.Pod("self", nil))),
		// The release annotations on the pod itself name shop, but in the
		// namespace shop is not in.
		"elsewhere": fakecluster.Pod("elsewhere", nil),
		// Under a real owner its own annotations count for nothing.
		"pay-annotated": fakecluster.Release(fakecluster.Pod("pay-annotated", fakecluster.Make("apps/v1", "ReplicaSet", "pay-web-1", nil)), "shop"),
	}
	fakecluster.Release(pods["elsewhere"], "shop")["metadata"].(map[string]any)["annotations"].(map[string]any)["meta.helm.sh/release-namespace"] = "other"
	for _, pod := range pods {
		h.cluster.Add(pod)
	}
	_, body := h.ask(t, http.MethodGet, podsPath, "application/json")
	if names := podNames(t, body); !slices.Equal(names, shopPods) {
		t.Errorf("listed %v", names)
	}
	for name := range pods {
		if status, body := h.ask(t, http.MethodGet, podsPath+"/"+name+"/log", "*/*"); status != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
}

// The same release and object names in two namespaces: access in one says
// nothing about the other, even where a uid is repeated.
func TestTheSameNamesInAnotherNamespaceAreAnotherApplication(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelViewer)
	deployment := inNamespace(fakecluster.Release(fakecluster.Workload("apps/v1", "Deployment", "shop-web", nil), "shop"), "staging")
	h.cluster.Add(deployment, inNamespace(fakecluster.Workload("apps/v1", "ReplicaSet", "shop-web-1", deployment), "staging"),
		inNamespace(fakecluster.Pod("shop-web-1-a", fakecluster.Make("apps/v1", "ReplicaSet", "shop-web-1", nil)), "staging"))
	for _, path := range []string{"pods", "pods/shop-web-1-a", "pods/shop-web-1-a/log"} {
		if status, body := h.ask(t, http.MethodGet, "/api/v1/namespaces/staging/"+path, "application/json"); status != http.StatusForbidden {
			t.Errorf("staging %s: %d %s", path, status, body)
		}
	}
	// She also has something in staging, but not this. Its owners were read a
	// moment ago for "data", under the same uids.
	grant := releaseGrant("shop", db.ApplicationLevelViewer)
	grant.Targets = append(grant.Targets, db.ApplicationTarget{ID: 5, ApplicationID: 1, ClusterID: 7, Namespace: "staging",
		Kind: db.TargetHelmRelease, Value: "other-release"})
	h.apps.set(9, grant)
	h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a", "application/json")
	if status, body := h.ask(t, http.MethodGet, "/api/v1/namespaces/staging/pods/shop-web-1-a", "application/json"); status != http.StatusForbidden {
		t.Errorf("staging, warm cache: %d %s", status, body)
	}
	if _, body := h.ask(t, http.MethodGet, "/api/v1/namespaces/staging/pods", "application/json"); len(podNames(t, body)) != 0 {
		t.Errorf("staging list: %s", body)
	}
}

// Two clusters with the same names and uids, where the owner belongs to shop in
// one and to pay in the other.
func TestOwnersReadOnOneClusterSayNothingAboutAnother(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelViewer)
	h.addCluster(8, "core", "core-token")
	core := fakecluster.New()
	deployment := fakecluster.Release(fakecluster.Workload("apps/v1", "Deployment", "shop-web", nil), "pay")
	set := fakecluster.Workload("apps/v1", "ReplicaSet", "shop-web-1", deployment)
	core.Add(deployment, set, fakecluster.Pod("shop-web-1-a", set))
	if _, err := h.dialAgent("core-token", func(request Request) Response {
		status, body := core.Get(request.Path, headerValue(request.Header, "Accept"))
		return Response{Status: status, Body: body}
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return h.gateway.Registry().Connected(8) })
	there := releaseGrant("shop", db.ApplicationLevelViewer)
	there.ClusterID, there.Targets = 8, slices.Clone(there.Targets)
	there.Targets[0].ClusterID = 8
	h.apps.set(9, releaseGrant("shop", db.ApplicationLevelViewer), there)

	_, body := h.ask(t, http.MethodGet, podsPath+"?limit=1", "application/json")
	h.ask(t, http.MethodGet, podsPath, "application/json")
	var list struct {
		Metadata struct{ Continue string } `json:"metadata"`
	}
	_ = json.Unmarshal([]byte(body), &list)
	for _, path := range []string{"/shop-web-1-a", "/shop-web-1-a/log", "", "?continue=" + url.QueryEscape(list.Metadata.Continue)} {
		response := h.proxyRequest(http.MethodGet, "/api/v1/clusters/8/proxy"+podsPath+path, h.token(h.dana))
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if strings.HasPrefix(path, "/") && response.StatusCode != http.StatusForbidden ||
			response.StatusCode == 200 && strings.Contains(string(body), "shop-web-1-a") {
			t.Errorf("cluster 8 %s: %d %s", path, response.StatusCode, body)
		}
	}
}

// The name an owner had is used again by an object of pay's: a new uid, so the
// pod that names the old one is nobody's and the new pod is not shop's.
func TestARecreatedOwnerIsAnotherObject(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.ask(t, http.MethodGet, podsPath, "application/json")
	set := withUID(fakecluster.Workload("apps/v1", "ReplicaSet", "shop-web-1", fakecluster.Make("apps/v1", "Deployment", "pay-web", nil)), "a-new-uid")
	h.cluster.Add(set, fakecluster.Pod("made-later", set))
	if status, body := h.ask(t, http.MethodGet, podsPath+"/made-later/log", "*/*"); status != http.StatusForbidden {
		t.Errorf("inside the cache: %d %s", status, body)
	}
	if _, body := h.ask(t, http.MethodGet, podsPath, "application/json"); strings.Contains(body, "made-later") {
		t.Errorf("listed inside the cache: %s", body)
	}
}

// What is not asked for by name of a log is not passed on.
func TestALogRequestCarriesOnlyWhatALogTakes(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.cluster.Forget()
	if status, body := h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a/log?insecureSkipTLSVerifyBackend=true&container=app&container=other&tailLines=3&x=%26follow%3Dtrue&pretty=1", "*/*"); status != 200 {
		t.Fatalf("%d %s", status, body)
	}
	calls := h.cluster.Calls()
	if last := calls[len(calls)-1]; last != podsPath+"/shop-web-1-a/log?container=app&tailLines=3" {
		t.Errorf("asked for %s", last)
	}
	for _, sub := range []string{"/ephemeralcontainers", "/resize", "/binding", "/status", "/logs", "/LOG", "/log/", "/log/x"} {
		if status, body := h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a"+sub, "application/json"); status != http.StatusForbidden {
			t.Errorf("%s: %d %s", sub, status, body)
		}
	}
	for _, method := range []string{"POST", "HEAD", "PUT", "DELETE"} {
		if status, body := h.ask(t, method, podsPath+"/shop-web-1-a/log", "*/*"); status != http.StatusForbidden {
			t.Errorf("%s of a log: %d %s", method, status, body)
		}
	}
}

// Read-only discovery is the only thing passed through unread, so nothing that
// can hold an object may look like it.
func TestNoPathToAnObjectPassesAsDiscovery(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.proxy.limiter = NewRateLimiter(RateLimit{PerSecond: 100000, Burst: 100000})
	reached := map[string]bool{}
	for _, root := range []string{"/api/v1", "/apis/apps/v1", "/api", "/apis", "/apis/apps", "/api/v1/watch", "/api/v1/proxy", "/api/v1/redirect", "", "/API/v1", "/openapi/../api/v1", "/version/../api/v1", "/.well-known/../api/v1"} {
		for _, tail := range []string{"/namespaces/data/pods", "/namespaces/data/pods/pay-web-1-a", "/namespaces/data/pods/pay-web-1-a/log",
			"/namespaces/data/secrets", "/namespaces/data", "/namespaces", "/pods", "/nodes", "/nodes/n/proxy/pods", "/namespaces/data/pods/", "/watch/pods",
			"/componentstatuses", "//namespaces/data/pods", "/./namespaces/data/pods", "/namespaces/data/%70ods", "/namespaces/data%2Fpods", "/metrics", "/logs/", "/debug/pprof/"} {
			h.cluster.Forget()
			status, body := h.ask(t, http.MethodGet, root+tail, "application/json")
			if strings.Contains(body, "pay-web") && status < 400 || strings.Contains(body, "RELEASE-CONTENT") {
				t.Errorf("%s%s: %d %s", root, tail, status, body)
			}
			for _, call := range h.cluster.Calls() {
				path, _, _ := strings.Cut(call, "?")
				if path == root+tail && !strings.HasPrefix(path, podsPath) {
					reached[path] = true
				}
			}
		}
	}
	for path := range reached {
		// What did go down is under /api or /apis with no version, where the API
		// server has no objects.
		if ParsePath(path).Resource != "" {
			t.Errorf("%s was passed on", path)
		}
		t.Logf("passed on as discovery: %s", path)
	}
}

// A guardrail and the agent's namespace apply to application access as to any.
func TestGuardrailsAndTheAgentsNamespaceApply(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.proxy.SetAgentNamespaces("data")
	for _, path := range []string{podsPath, podsPath + "/shop-web-1-a/log"} {
		if status, body := h.ask(t, http.MethodGet, path, "application/json"); status != http.StatusForbidden || !strings.Contains(body, "agent") {
			t.Errorf("the agent's namespace: %d %s", status, body)
		}
	}
	h.proxy.SetAgentNamespaces()
	snapshot, problems := guardrails.Compile([]db.GuardrailPolicy{{ID: 1, Name: "no logs today", Enabled: true,
		Pattern: `^GET .*/pods/[^/]+/log`, Target: db.GuardrailTargetAPIRequest, Action: db.GuardrailActionBlock}})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	h.proxy.guard = guardrails.New()
	h.proxy.guard.Store(snapshot)
	h.cluster.Forget()
	// The refusal comes before the pod is looked at, so it is the same for any.
	for _, name := range []string{"shop-web-1-a", "pay-web-1-a", "made-up"} {
		if status, body := h.ask(t, http.MethodGet, podsPath+"/"+name+"/log", "*/*"); status != http.StatusForbidden || !strings.Contains(body, "no logs today") {
			t.Errorf("a guardrail on %s: %d %s", name, status, body)
		}
	}
	if asked := h.cluster.Calls(); len(asked) != 0 {
		t.Errorf("a blocked log asked the cluster for %v", asked)
	}
	if status, _ := h.ask(t, http.MethodGet, podsPath, "application/json"); status != http.StatusOK {
		t.Errorf("a call the guardrail does not name: %d", status)
	}
}

// A cluster whose agent is gone, and calls made at the same time.
func TestADisconnectedAgentAndCallsAtOnce(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.proxy.limiter = NewRateLimiter(RateLimit{PerSecond: 100000, Burst: 100000})
	eve := h.addUser(10, "eve", db.SystemRoleUser)
	h.apps.set(10, releaseGrant("pay", db.ApplicationLevelLogs))
	var wrong atomic.Int32
	done := make(chan struct{})
	for i := range 40 {
		go func() {
			defer func() { done <- struct{}{} }()
			who, mine, theirs := h.dana, "shop-web-1-a", "pay-web-1-a"
			if i%2 == 1 {
				who, mine, theirs = eve, theirs, mine
			}
			response := h.proxyRequest(http.MethodGet, "/api/v1/clusters/7/proxy"+podsPath, h.token(who))
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != 200 || !strings.Contains(string(body), mine) || strings.Contains(string(body), theirs) {
				wrong.Add(1)
			}
		}()
	}
	for range 40 {
		<-done
	}
	if wrong.Load() != 0 {
		t.Errorf("%d answers were wrong", wrong.Load())
	}
	h.agent.close()
	waitFor(t, func() bool { return !h.gateway.Registry().Connected(7) })
	for _, path := range []string{podsPath, podsPath + "/shop-web-1-a", podsPath + "/shop-web-1-a/log?follow=true", podsPath + "/pay-web-1-a", "/api/v1"} {
		if status, body := h.ask(t, http.MethodGet, path, "application/json"); status != http.StatusServiceUnavailable {
			t.Errorf("%s: %d %s", path, status, body)
		}
	}
}

// An open log whose time runs out by itself, while it is busy.
func TestABusyLogEndsWhenItsTimeRunsOut(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.proxy.recheck = 50 * time.Millisecond
	h.agent.mu.Lock()
	h.agent.onStream = func(agent *fakeAgent, id string, _ StreamOpen) {
		_ = agent.send(Message{Type: MessageStreamStart, ID: id, StreamStart: &StreamStart{Status: 200}})
		for range 2000 {
			if agent.send(Message{Type: MessageStreamData, ID: id, StreamData: &StreamData{Data: []byte("busy\n")}}) != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	h.agent.mu.Unlock()
	ends := time.Now().Add(400 * time.Millisecond)
	grant := releaseGrant("shop", db.ApplicationLevelLogs)
	grant.ExpiresAt = &ends
	h.apps.set(9, grant)
	response := h.proxyRequest(http.MethodGet, "/api/v1/clusters/7/proxy"+podsPath+"/shop-web-1-a/log?follow=", h.token(h.dana))
	defer response.Body.Close()
	_, _ = io.ReadAll(response.Body)
	if late := time.Since(ends); late > time.Second || late < 0 {
		t.Errorf("the log ended %s after the access", late)
	}
}
