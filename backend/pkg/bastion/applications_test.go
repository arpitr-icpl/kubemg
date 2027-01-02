package bastion

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/internal/fakecluster"
	"github.com/kubemg/kubemg/backend/pkg/auth"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

// Dana has Logs only on the application "shop", which shares the namespace
// "data" with "pay". Every test here is about what she can and cannot learn.

type fakeApplications struct {
	mu     sync.Mutex
	grants map[uint][]db.ApplicationGrant
	err    error
}

func (f *fakeApplications) ApplicationGrants(_ context.Context, userID, clusterID uint) ([]db.ApplicationGrant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := []db.ApplicationGrant{}
	for _, grant := range f.grants[userID] {
		if (clusterID == 0 || grant.ClusterID == clusterID) && (grant.ExpiresAt == nil || grant.ExpiresAt.After(time.Now())) {
			out = append(out, grant)
		}
	}
	return out, nil
}

func (f *fakeApplications) set(userID uint, grants ...db.ApplicationGrant) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grants[userID] = grants
}

func (f *fakeApplications) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func releaseGrant(app, level string) db.ApplicationGrant {
	id := uint(1)
	if app != "shop" {
		id = 2
	}
	return db.ApplicationGrant{ApplicationID: id, Name: app, ClusterID: 7, Level: level,
		Targets: []db.ApplicationTarget{{ID: id, ApplicationID: id, ClusterID: 7, Namespace: "data",
			Kind: db.TargetHelmRelease, Value: app}}}
}

type appHarness struct {
	*harness
	cluster *fakecluster.Cluster
	apps    *fakeApplications
	dana    *db.User
	agent   *fakeAgent
	// answer, when set, may answer a call in the cluster's place.
	answer func(Request) (Response, bool)
	// changed, when set, is what the Deployment cart has become.
	changed atomic.Pointer[object]
}

func newAppHarness(t *testing.T, level string) *appHarness {
	t.Helper()
	h := newHarness(t)
	apps := &fakeApplications{grants: map[uint][]db.ApplicationGrant{}}
	h.proxy.applications = apps
	h.addCluster(7, "edge", "agent-token")
	out := &appHarness{harness: h, cluster: fakecluster.ShopAndPay(), apps: apps,
		dana: h.addUser(9, "dana", db.SystemRoleUser)}
	apps.set(9, releaseGrant("shop", level))
	var err error
	out.agent, err = h.dialStreamingAgent("agent-token", func(request Request) Response {
		if out.answer != nil {
			if response, ok := out.answer(request); ok {
				return response
			}
		}
		if cart := out.changed.Load(); cart != nil && strings.HasSuffix(request.Path, "/deployments/cart") {
			if *cart == nil {
				return Response{Status: http.StatusInternalServerError}
			}
			body, _ := json.Marshal(*cart)
			return Response{Status: http.StatusOK, Header: map[string][]string{"Content-Type": {"application/json"}}, Body: body}
		}
		status, body := out.cluster.Get(request.Path, headerValue(request.Header, "Accept"))
		return Response{Status: status, Header: map[string][]string{"Content-Type": {"application/json"}}, Body: body}
	}, func(agent *fakeAgent, id string, _ StreamOpen) {
		_ = agent.send(Message{Type: MessageStreamStart, ID: id, StreamStart: &StreamStart{Status: 200}})
		_ = agent.send(Message{Type: MessageStreamData, ID: id, StreamData: &StreamData{Data: []byte("first line\n")}})
	})
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	waitFor(t, func() bool { return h.gateway.Registry().Connected(7) })
	return out
}

const podsPath = "/api/v1/namespaces/data/pods"

const kubectlAccept = "application/json;as=Table;v=v1;g=meta.k8s.io,application/json;as=Table;v=v1beta1;g=meta.k8s.io,application/json"

func (h *appHarness) ask(t *testing.T, method, path, accept string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, h.server.URL+"/api/v1/clusters/7/proxy"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+h.token(h.dana))
	request.Header.Set("Accept", accept)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

// clean fails when an answer holds anything that is never shown.
func clean(t *testing.T, body string) {
	t.Helper()
	for _, word := range fakecluster.Hidden {
		if strings.Contains(body, word) {
			t.Errorf("the answer holds %q: %s", word, body)
		}
	}
}

func podNames(t *testing.T, body string) []string {
	t.Helper()
	var list struct {
		Items []struct {
			Metadata struct{ Name string } `json:"metadata"`
		} `json:"items"`
		Rows []struct {
			Cells []any `json:"cells"`
		} `json:"rows"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("not a list: %v: %s", err, body)
	}
	names := []string{}
	for _, item := range list.Items {
		names = append(names, item.Metadata.Name)
	}
	for _, row := range list.Rows {
		names = append(names, row.Cells[0].(string))
	}
	return names
}

var shopPods = []string{"shop-bus-kafka-0", "shop-web-1-a"}

// Criteria 1, 4, 6 and 8: the table, and the JSON that yaml, name and jsonpath
// output are all printed from.
func TestApplicationPodListsHoldOnlyItsOwnPods(t *testing.T) {
	for _, level := range []string{db.ApplicationLevelLogs, db.ApplicationLevelViewer} {
		for form, accept := range map[string]string{"table": kubectlAccept, "json": "application/json"} {
			t.Run(level+" "+form, func(t *testing.T) {
				h := newAppHarness(t, level)
				status, body := h.ask(t, http.MethodGet, podsPath+"?limit=500", accept)
				if status != http.StatusOK || !slices.Equal(podNames(t, body), shopPods) {
					t.Fatalf("got %d %s", status, body)
				}
				clean(t, body)
				if strings.Contains(body, "pay") {
					t.Fatalf("the answer names pay: %s", body)
				}
				if form == "table" && strings.Contains(body, `"spec"`) {
					t.Fatalf("a table carries whole objects: %s", body)
				}
				wide := strings.Contains(body, "10.0.0.9") || strings.Contains(body, "IP of")
				if wide != (level == db.ApplicationLevelViewer) {
					t.Fatalf("%s sees the pod's address: %v", level, wide)
				}
			})
		}
	}
}

func TestApplicationPodCarriesWhatItsLevelIsShown(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	_, body := h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a", "application/json")
	clean(t, body)
	for _, wanted := range []string{`"kind":"Pod"`, `"apiVersion":"v1"`, `"containers":[{"name":"app"}]`, `"restartCount":2`} {
		if !strings.Contains(body, wanted) {
			t.Errorf("a reduced pod is missing %s: %s", wanted, body)
		}
	}
	if strings.Contains(body, "registry.example") || strings.Contains(body, "labels") {
		t.Errorf("Logs only is shown more than name, containers and status: %s", body)
	}
	h.apps.set(9, releaseGrant("shop", db.ApplicationLevelViewer))
	_, body = h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a", "application/json")
	clean(t, body)
	if !strings.Contains(body, "registry.example/app:1") || !strings.Contains(body, "node-1") {
		t.Errorf("a Viewer is not shown the image and node: %s", body)
	}
}

// Criterion 2, and 4 by name: every pod that is not hers answers like one that
// does not exist.
func TestAnotherApplicationsPodAnswersLikeOneThatDoesNotExist(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	if status, body := h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a/log?container=app", "*/*"); status != 200 ||
		body != "a line from shop-web-1-a\n" {
		t.Fatalf("her own log: %d %q", status, body)
	}
	for _, accept := range []string{"application/json", kubectlAccept} {
		for _, suffix := range []string{"", "/log", "/log?follow=true", "/log?previous=true"} {
			wantStatus, want := h.ask(t, http.MethodGet, podsPath+"/made-up"+suffix, accept)
			if wantStatus != http.StatusForbidden {
				t.Fatalf("a made-up pod answered %d", wantStatus)
			}
			for _, name := range []string{"pay-web-1-a", "pay-fake", "pay-liar", "pay-loose"} {
				status, body := h.ask(t, http.MethodGet, podsPath+"/"+name+suffix, accept)
				if status != wantStatus || strings.ReplaceAll(body, name, "made-up") != want {
					t.Errorf("%s%s tells itself apart: %d %s, want %s", name, suffix, status, body, want)
				}
			}
		}
	}
	if len(h.agent.streamOpens()) != 0 {
		t.Fatal("a refused log was opened on the cluster")
	}
}

// Criterion 3, and what this part leaves out.
func TestApplicationAccessRefusesEverythingElse(t *testing.T) {
	ns, pod := "/api/v1/namespaces/data", podsPath+"/shop-web-1-a"
	calls := [][2]string{
		{"POST", pod + "/exec?command=sh"}, {"GET", pod + "/exec?command=sh"}, {"POST", pod + "/attach"},
		{"POST", pod + "/portforward?ports=80"}, {"GET", pod + "/proxy/"}, {"GET", pod + "/status"},
		{"DELETE", pod}, {"PATCH", pod}, {"PUT", pod}, {"POST", podsPath}, {"DELETE", podsPath},
		{"POST", pod + "/eviction"}, {"HEAD", podsPath},
		{"PATCH", "/apis/apps/v1/namespaces/data/deployments/shop-web/scale"},
		{"GET", ns + "/secrets"}, {"GET", ns + "/secrets?labelSelector=owner%3Dhelm"},
		{"GET", ns + "/secrets/sh.helm.release.v1.shop.v1"}, {"GET", ns + "/configmaps"},
		{"GET", ns + "/serviceaccounts"}, {"GET", ns + "/persistentvolumeclaims"},
		{"GET", "/api/v1/pods"}, {"GET", "/api/v1/nodes"}, {"GET", "/api/v1/namespaces"}, {"GET", ns},
		{"GET", "/apis/apps/v1/deployments"}, {"GET", "/api/v1/namespaces/other/pods"},
		{"GET", "/api/v1/namespaces/other/pods/shop-web-1-a/log"},
		{"GET", podsPath + "?watch=true"}, {"GET", podsPath + "?watch=1"}, {"GET", "/api/v1/watch/namespaces/data/pods"},
		{"GET", "/api/v1/proxy/namespaces/data/pods/shop-web-1-a"},
		{"GET", "/apis/kafka.strimzi.io/v1/namespaces/data/kafkas"},
		{"GET", "/apis/metrics.k8s.io/v1beta1/namespaces/data/pods"},
		{"GET", "/apis/apps/v1beta1/namespaces/data/deployments"},
		{"GET", pod + "/log/extra"}, {"GET", podsPath + "/"}, {"GET", podsPath + "//"},
		{"GET", ns + "/pods%252Fpay-web-1-a"}, {"GET", podsPath + "/../secrets"}, {"GET", podsPath + "%3Fwatch=true"},
	}
	for _, level := range []string{db.ApplicationLevelLogs, db.ApplicationLevelViewer} {
		h := newAppHarness(t, level)
		for _, call := range calls {
			status, body := h.ask(t, call[0], call[1], "application/json")
			if status != http.StatusForbidden {
				t.Errorf("%s: %s %s answered %d %s", level, call[0], call[1], status, body)
			}
			if call[0] != http.MethodHead && !strings.Contains(body, `"message":"`) {
				t.Errorf("%s %s does not say why: %s", call[0], call[1], body)
			}
			clean(t, body)
		}
		if asked := h.cluster.Calls(); len(asked) != 0 {
			t.Errorf("%s: refused calls reached the cluster: %v", level, asked)
		}
	}
}

func TestLogsOnlyRefusesWorkloadsAndAViewerReadsThemMasked(t *testing.T) {
	paths := []string{"/apis/apps/v1/namespaces/data/deployments", "/apis/apps/v1/namespaces/data/replicasets",
		"/api/v1/namespaces/data/services", "/api/v1/namespaces/data/events"}
	logs, viewer := newAppHarness(t, db.ApplicationLevelLogs), newAppHarness(t, db.ApplicationLevelViewer)
	for _, path := range paths {
		if status, body := logs.ask(t, http.MethodGet, path, "application/json"); status != http.StatusForbidden ||
			!strings.Contains(body, "Logs only") {
			t.Errorf("Logs only on %s: %d %s", path, status, body)
		}
		for _, accept := range []string{"application/json", kubectlAccept} {
			status, body := viewer.ask(t, http.MethodGet, path, accept)
			if names := podNames(t, body); status != http.StatusOK || len(names) != 1 || !strings.HasPrefix(names[0], "shop") {
				t.Errorf("Viewer on %s: %d %s", path, status, body)
			}
			clean(t, body)
			if strings.Contains(body, "pay") {
				t.Errorf("%s names pay: %s", path, body)
			}
		}
	}
	if status, body := viewer.ask(t, http.MethodGet, paths[0]+"/pay-web", "application/json"); status != http.StatusForbidden {
		t.Errorf("another application's Deployment: %d %s", status, body)
	}
}

// Two levels in one namespace: each object is shown by its own application's.
func TestEachObjectIsShownAtItsOwnApplicationsLevel(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.apps.set(9, releaseGrant("shop", db.ApplicationLevelLogs), releaseGrant("pay", db.ApplicationLevelViewer))
	_, body := h.ask(t, http.MethodGet, "/apis/apps/v1/namespaces/data/deployments", "application/json")
	if names := podNames(t, body); !slices.Equal(names, []string{"pay-web"}) {
		t.Fatalf("deployments: %v", names)
	}
	_, body = h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a", "application/json")
	if strings.Contains(body, "registry.example") {
		t.Fatalf("pay's level leaked to shop: %s", body)
	}
	events := h.audit.events()
	if last := events[len(events)-1]; last.Application != "shop" || last.ApplicationLevel != "logs" {
		t.Fatalf("the record names %q %q", last.Application, last.ApplicationLevel)
	}
}

// Criterion 5.
func TestSelectorsLimitsAndTokensNeverRevealAnother(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	for _, query := range []string{"labelSelector=app%3Dpay", "fieldSelector=metadata.name%3Dpay-web-1-a"} {
		_, theirs := h.ask(t, http.MethodGet, podsPath+"?"+query, "application/json")
		_, nobodys := h.ask(t, http.MethodGet, podsPath+"?"+strings.ReplaceAll(query, "pay", "none"), "application/json")
		if theirs != nobodys {
			t.Errorf("%s tells pay from nothing: %s, want %s", query, theirs, nobodys)
		}
	}
	// pay-fake, pay-liar and pay-loose wear shop's label.
	_, body := h.ask(t, http.MethodGet, podsPath+"?labelSelector=app%3Dshop", "application/json")
	if names := podNames(t, body); !slices.Equal(names, []string{"shop-web-1-a"}) {
		t.Errorf("a label was trusted: %v", names)
	}

	for _, accept := range []string{"application/json", kubectlAccept} {
		names, token, pages := []string{}, "", 0
		for {
			pages++
			status, body := h.ask(t, http.MethodGet, podsPath+"?limit=1&continue="+url.QueryEscape(token), accept)
			if status != http.StatusOK || pages > 5 {
				t.Fatalf("page %d: %d %s", pages, status, body)
			}
			clean(t, body)
			page := podNames(t, body)
			if len(page) > 1 {
				t.Fatalf("a limit of 1 returned %v", page)
			}
			names = append(names, page...)
			var list struct {
				Metadata struct{ Continue string } `json:"metadata"`
			}
			_ = json.Unmarshal([]byte(body), &list)
			if token = list.Metadata.Continue; token == "" {
				break
			}
			if !strings.HasPrefix(token, "enc:") {
				t.Fatalf("the cluster's own token was passed on: %s", token)
			}
		}
		// Two of hers, four of theirs: one page each, and none for theirs.
		if !slices.Equal(names, shopPods) || pages != 2 {
			t.Fatalf("got %v in %d pages", names, pages)
		}
	}
	for _, token := range []string{"cGF5LXdlYi0xLWE=", "enc:v1:AAAA", "x"} {
		if status, _ := h.ask(t, http.MethodGet, podsPath+"?continue="+url.QueryEscape(token), "application/json"); status != http.StatusBadRequest {
			t.Errorf("token %q answered %d", token, status)
		}
	}
}

// A long namespace: owned objects behind hundreds that are not, and page
// boundaries that fall in the middle.
func TestAListContinuesPastPagesThatAreNotItsOwn(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	set := fakecluster.Workload("apps/v1", "ReplicaSet", "shop-web-1", nil)
	for i := range 600 {
		owner := fakecluster.Object(nil)
		if i%100 == 0 {
			owner = set
		}
		h.cluster.Add(fakecluster.Pod("m-"+strconv.Itoa(1000+i), owner))
	}
	_, body := h.ask(t, http.MethodGet, podsPath, "application/json")
	if names := podNames(t, body); len(names) != 8 || strings.Contains(body, `"continue"`) {
		t.Fatalf("got %d: %v", len(names), names)
	}
}

func TestAClientThatTakesNoJSONGets406(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	for _, accept := range []string{"application/vnd.kubernetes.protobuf", "application/yaml",
		"application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1"} {
		if status, _ := h.ask(t, http.MethodGet, podsPath, accept); status != http.StatusNotAcceptable {
			t.Errorf("%s answered %d", accept, status)
		}
	}
	if status, _ := h.ask(t, http.MethodGet, podsPath, "application/vnd.kubernetes.protobuf, application/json"); status != http.StatusOK {
		t.Errorf("a client that falls back to JSON answered %d", status)
	}
}

func TestDiscoveryPassesAndItsCallerIsAViewerWithNoTeam(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	if status, body := h.ask(t, http.MethodGet, "/apis/apps/v1", "application/json"); status != http.StatusOK {
		t.Fatalf("discovery: %d %s", status, body)
	}
	h.ask(t, http.MethodGet, podsPath, "application/json")
	owners := 0
	for _, request := range h.agent.requests() {
		user := headerValue(request.Header, "Impersonate-User")
		if user == "kubemg:application-reader" {
			owners++
			if accept := headerValue(request.Header, "Accept"); !strings.Contains(accept, "as=PartialObjectMetadata") &&
				strings.Contains(request.Path, "/namespaces/") {
				t.Errorf("an owner was read whole: %s %s", request.Path, accept)
			}
			continue
		}
		if groups := request.Header["Impersonate-Group"]; user != "kubemg:u:dana" ||
			!slices.Equal(groups, []string{"kubemg:view", "kubemg:users"}) {
			t.Errorf("%s went as %s %v", request.Path, user, groups)
		}
	}
	if owners == 0 {
		t.Error("no owner was read under kubemg's own identity")
	}
}

// Criterion 9.
func TestAGrantOnTheNamespaceWinsAndItsRemovalReturnsToTheApplication(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.grant(9, 7, "view", []string{"data"})
	_, body := h.ask(t, http.MethodGet, podsPath, "application/json")
	if len(podNames(t, body)) != 6 {
		t.Fatalf("a grant on the namespace was reduced: %s", body)
	}
	// A grant elsewhere covers nothing here, so the application still does.
	h.grant(9, 7, "edit", []string{"other"})
	if _, body = h.ask(t, http.MethodGet, podsPath, "application/json"); !slices.Equal(podNames(t, body), shopPods) {
		t.Fatalf("with a grant elsewhere: %s", body)
	}
	if status, body := h.ask(t, http.MethodGet, "/api/v1/pods", "application/json"); status != http.StatusForbidden ||
		!strings.Contains(body, "limited to other") {
		t.Fatalf("the grant's own refusal changed: %d %s", status, body)
	}
	h.store.mu.Lock()
	delete(h.store.access, 9)
	h.store.mu.Unlock()
	if _, body = h.ask(t, http.MethodGet, podsPath, "application/json"); !slices.Equal(podNames(t, body), shopPods) {
		t.Fatalf("after removal: %s", body)
	}
}

// Criterion 10, the next call.
func TestEndedAccessRefusesTheNextCall(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	if status, _ := h.ask(t, http.MethodGet, podsPath, "application/json"); status != http.StatusOK {
		t.Fatalf("before: %d", status)
	}
	ended := releaseGrant("shop", db.ApplicationLevelLogs)
	past := time.Now().Add(-time.Second)
	ended.ExpiresAt = &past
	for name, end := range map[string]func(){
		"expired":    func() { h.apps.set(9, ended) },
		"removed":    func() { h.apps.set(9) },
		"unreadable": func() { h.apps.fail(errors.New("the store is down")) },
	} {
		// The cases run in any order, and a store that failed stays failed.
		h.apps.fail(nil)
		end()
		status, body := h.ask(t, http.MethodGet, podsPath, "application/json")
		if status < 400 || strings.Contains(body, "shop-web") {
			t.Errorf("%s: %d %s", name, status, body)
		}
		// kubectl prints the reason only from a Status.
		if name != "unreadable" && (status != http.StatusForbidden || !strings.Contains(body, `"message":"no access to this cluster"`) ||
			!strings.Contains(body, `"kind":"Status"`)) {
			t.Errorf("%s: kubectl cannot show %d %s", name, status, body)
		}
	}
}

// Criterion 10, an open log.
func TestAnOpenLogEndsWithTheAccess(t *testing.T) {
	if applicationRecheck > 30*time.Second {
		t.Fatalf("an open log is asked about every %s", applicationRecheck)
	}
	for name, end := range map[string]func(*appHarness){
		"removed":    func(h *appHarness) { h.apps.set(9) },
		"unreadable": func(h *appHarness) { h.apps.fail(errors.New("the store is down")) },
		"disabled": func(h *appHarness) {
			h.store.mu.Lock()
			h.store.users[9] = &db.User{ID: 9, Username: "dana", SystemRole: db.SystemRoleUser}
			h.store.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newAppHarness(t, db.ApplicationLevelLogs)
			h.proxy.recheck = 20 * time.Millisecond
			response := h.proxyRequest(http.MethodGet, "/api/v1/clusters/7/proxy"+podsPath+"/shop-web-1-a/log?follow=true", h.token(h.dana))
			defer response.Body.Close()
			line := make([]byte, 11)
			if _, err := io.ReadFull(response.Body, line); err != nil || string(line) != "first line\n" {
				t.Fatalf("the log did not open: %v %q", err, line)
			}
			time.Sleep(100 * time.Millisecond)
			if events := h.audit.events(); events[len(events)-1].Phase != PhaseOpen {
				t.Fatal("the log ended while it was still allowed")
			}
			end(h)
			done := make(chan struct{})
			go func() { _, _ = io.ReadAll(response.Body); close(done) }()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("the log stayed open")
			}
			waitFor(t, func() bool {
				events := h.audit.events()
				last := events[len(events)-1]
				return last.Phase == PhaseClose && last.Error != "" && last.Application == "shop"
			})
		})
	}
}

// Criterion 11.
func TestLosingTheOwnersRefuses(t *testing.T) {
	for _, what := range []string{"replicasets", "deployments"} {
		h := newAppHarness(t, db.ApplicationLevelViewer)
		h.cluster.Fail = func(path string) int {
			if strings.Contains(path, "/"+what) {
				return http.StatusInternalServerError
			}
			return 0
		}
		if status, body := h.ask(t, http.MethodGet, podsPath, "application/json"); status != http.StatusBadGateway ||
			strings.Contains(body, "shop-web-1-a") {
			t.Errorf("%s lost, list: %d %s", what, status, body)
		}
		if status, _ := h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a/log", "*/*"); status != http.StatusBadGateway {
			t.Errorf("%s lost, log: %d", what, status)
		}
	}
	// An operator's kind that cannot be read costs its own pods and nobody else's.
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.cluster.Fail = func(path string) int {
		if strings.Contains(path, "strimzi") {
			return http.StatusInternalServerError
		}
		return 0
	}
	_, body := h.ask(t, http.MethodGet, podsPath, "application/json")
	if names := podNames(t, body); !slices.Equal(names, []string{"shop-web-1-a"}) {
		t.Errorf("got %v", names)
	}
}

// Criterion 13.
func TestAListCostsOneListForEachKindAndOneReadForEachUnknownOwner(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.ask(t, http.MethodGet, podsPath, "application/json")
	counts := map[string]int{}
	for _, call := range h.cluster.Calls() {
		path, _, _ := strings.Cut(call, "?")
		counts[path]++
	}
	for path, count := range counts {
		if count != 1 {
			t.Errorf("%s was read %d times", path, count)
		}
	}
	// pods, two kinds of workload, the false owner by name, and for the
	// operator's pod two objects and the discovery that finds each.
	if len(counts) != 8 {
		t.Errorf("one list cost %d reads: %v", len(counts), counts)
	}
	h.cluster.Forget()
	h.ask(t, http.MethodGet, podsPath, "application/json")
	// The false owner is known to be another object by now, so only the pods.
	if again := h.cluster.Calls(); len(again) != 1 {
		t.Errorf("inside the cache it cost %v", again)
	}
}

// The time an answer takes must not say whether a name is somebody else's, and
// what takes time is calls to the cluster. So each name is asked about on a server
// of its own, first with nothing remembered and then again inside the cache time,
// and the calls have to be the same ones.
func TestAnotherApplicationsNameCostsTheCallsOfOneThatDoesNotExist(t *testing.T) {
	const missing = "made-up"
	theirs := map[string][]string{
		podsPath: {"pay-web-1-a", "pay-fake", "pay-liar", "pay-loose", "pay-operated", "pay-node-x"},
		"/apis/apps/v1/namespaces/data/deployments": {"pay-web"},
		"/apis/apps/v1/namespaces/data/replicasets": {"pay-web-1"},
		"/api/v1/namespaces/data/services":          {"pay-web"},
		"/api/v1/namespaces/data/events":            {"pay-web-1-a.1"},
	}
	calls := func(path, name, accept string) (first, again []string) {
		h := newAppHarness(t, db.ApplicationLevelViewer)
		everyKind(h.cluster, "pay")
		operator := fakecluster.Release(fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "pay-bus", nil), "pay")
		h.cluster.Add(operator, fakecluster.Pod("pay-operated", operator))
		ask := func() []string {
			h.cluster.Forget()
			h.ask(t, http.MethodGet, strings.ReplaceAll(path, "NAME", name), accept)
			made := h.cluster.Calls()
			for i := range made {
				made[i] = strings.ReplaceAll(made[i], name, "NAME")
			}
			slices.Sort(made)
			return made
		}
		return ask(), ask()
	}
	for collection, names := range theirs {
		asks := []string{"/NAME", "?fieldSelector=metadata.name%3DNAME", "?limit=1&fieldSelector=metadata.name%3DNAME"}
		if collection == podsPath {
			asks = append(asks, "/NAME/log", "/NAME/log?follow=true", "/NAME/log?previous=true&container=app")
		}
		for _, ask := range asks {
			for _, accept := range []string{"application/json", kubectlAccept} {
				wantFirst, wantAgain := calls(collection+ask, missing, accept)
				if len(wantFirst) == 0 || len(wantAgain) == 0 {
					t.Fatalf("%s%s asked the cluster for nothing", collection, ask)
				}
				if strings.HasPrefix(ask, "/") && strings.Contains(strings.Join(wantFirst, " "), "NAME") {
					t.Errorf("%s%s: the cluster was asked about the name before it was decided: %v", collection, ask, wantFirst)
				}
				for _, name := range names {
					first, again := calls(collection+ask, name, accept)
					if !slices.Equal(first, wantFirst) {
						t.Errorf("%s%s for %s asked for\n%v, and for a made-up one\n%v", collection, ask, name, first, wantFirst)
					}
					if !slices.Equal(again, wantAgain) {
						t.Errorf("%s%s for %s asked, the second time, for\n%v, and for a made-up one\n%v", collection, ask, name, again, wantAgain)
					}
				}
			}
		}
	}
	// A label only pay's objects have, against one nothing has.
	first, again := calls(podsPath+"?labelSelector=app%3DNAME", "pay", "application/json")
	wantFirst, wantAgain := calls(podsPath+"?labelSelector=app%3DNAME", missing, "application/json")
	if len(first) != len(wantFirst) || len(again) != len(wantAgain) {
		t.Errorf("a label of pay's cost %d and %d calls, one nothing has %d and %d", len(first), len(again), len(wantFirst), len(wantAgain))
	}
}

// What it costs to read one of her own objects: the kind's metadata once, then
// the object, on top of owners that are remembered.
func TestReadingOneObjectCostsOneListAndItself(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.ask(t, http.MethodGet, podsPath, "application/json")
	for ask, want := range map[string]string{"/shop-web-1-a": "/shop-web-1-a", "/shop-web-1-a/log": "/shop-web-1-a/log"} {
		h.cluster.Forget()
		if status, body := h.ask(t, http.MethodGet, podsPath+ask, "application/json"); status != http.StatusOK {
			t.Fatalf("%s: %d %s", ask, status, body)
		}
		made := h.cluster.Calls()
		if len(made) > 3 || made[0] != podsPath+"?limit=250" || made[len(made)-1] != podsPath+want {
			t.Errorf("%s cost %v", ask, made)
		}
	}
}

// An owner of somebody else's that never answers does not keep her from her own.
func TestAnothersUnreadableOwnerDoesNotRefuseHerOwnObject(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	stateful := fakecluster.Release(fakecluster.Workload("apps/v1", "StatefulSet", "zeta", nil), "pay")
	h.cluster.Add(stateful, fakecluster.Pod("zeta-0", stateful))
	h.cluster.Fail = func(path string) int {
		if strings.HasSuffix(path, "/statefulsets") {
			return http.StatusInternalServerError
		}
		return 0
	}
	if status, body := h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a/log", "*/*"); status != http.StatusOK {
		t.Errorf("her own: %d %s", status, body)
	}
	theirs, body := h.ask(t, http.MethodGet, podsPath+"/zeta-0", "application/json")
	missing, want := h.ask(t, http.MethodGet, podsPath+"/made-up", "application/json")
	if theirs != http.StatusBadGateway || theirs != missing || body != want {
		t.Errorf("not decided: %d %s, and a made-up one %d %s", theirs, body, missing, want)
	}
}

// An event's message quotes commands and what probes were answered.
func TestAnEventIsShownWithoutItsMessage(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelViewer)
	path := "/api/v1/namespaces/data/events"
	for _, ask := range []string{path, path + "/shop-web-1-a.1", path + "?includeObject=Object"} {
		for _, accept := range []string{"application/json", kubectlAccept} {
			status, body := h.ask(t, http.MethodGet, ask, accept)
			clean(t, body)
			if status != http.StatusOK || !strings.Contains(body, "shop-web-1-a.1") || strings.Contains(strings.ToLower(body), "message") {
				t.Errorf("%s: %d %s", ask, status, body)
			}
			if accept == "application/json" && (!strings.Contains(body, `"reason":"Failed"`) || !strings.Contains(body, `"involvedObject"`)) {
				t.Errorf("%s lost more than the message: %s", ask, body)
			}
		}
	}
	// events.k8s.io calls it a note. No shape may name either, at any depth.
	var walk func(string, shape)
	walk = func(at string, want shape) {
		for field, inner := range want {
			if field == "message" || field == "note" {
				t.Errorf("%s shows a %s", at, field)
			}
			walk(at+"."+field, inner)
		}
	}
	for _, res := range appResources {
		walk(res.resource, res.logs)
		walk(res.resource, res.viewer)
		if slices.Contains(append(slices.Clone(res.logsColumns), res.viewerColumns...), "Message") {
			t.Errorf("the table of %s shows a message", res.resource)
		}
	}
	for _, name := range []string{"reason", "type", "count", "firstTimestamp", "lastTimestamp", "eventTime", "involvedObject", "regarding"} {
		if _, kept := clusterNote[name]; !kept {
			t.Errorf("an event no longer shows its %s", name)
		}
	}
}

// The object in a row is the one a JSON read gives, field for field, at both
// levels, in a list and by name.
func TestATablesObjectsAreShapedLikeAJSONRead(t *testing.T) {
	read := func(h *appHarness, path, accept string) string {
		t.Helper()
		status, body := h.ask(t, http.MethodGet, path, accept)
		clean(t, body)
		if status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, status, body)
		}
		return body
	}
	for level, names := range map[string]map[string]string{
		db.ApplicationLevelLogs: {podsPath: "shop-web-1-a"},
		db.ApplicationLevelViewer: {podsPath: "shop-web-1-a", "/api/v1/namespaces/data/events": "shop-web-1-a.1",
			"/apis/apps/v1/namespaces/data/deployments": "shop-web"},
	} {
		h := newAppHarness(t, level)
		for path, name := range names {
			want := read(h, path+"/"+name, "application/json")
			for _, ask := range []string{path + "?includeObject=Object", path + "/" + name + "?includeObject=Object"} {
				var table struct {
					Rows []struct{ Object json.RawMessage }
				}
				body := read(h, ask, kubectlAccept)
				_ = json.Unmarshal([]byte(body), &table)
				if !slices.ContainsFunc(table.Rows, func(row struct{ Object json.RawMessage }) bool { return string(row.Object) == want }) {
					t.Errorf("%s: %s\nhas no row with the object\n%s", level, body, want)
				}
				if strings.Contains(strings.ToLower(body), "message") || strings.Contains(body, "pay") {
					t.Errorf("%s %s: %s", level, ask, body)
				}
			}
			for _, include := range []string{"", "Metadata", "object"} {
				if body := read(h, path+"?includeObject="+include, kubectlAccept); strings.Contains(body, `"spec"`) || strings.Contains(body, `"status":{`) {
					t.Errorf("%s includeObject=%s carries more than metadata: %s", level, include, body)
				}
			}
		}
	}
	// One table over two applications: each object at its own level.
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.apps.set(9, releaseGrant("shop", db.ApplicationLevelLogs), releaseGrant("pay", db.ApplicationLevelViewer))
	var table struct {
		Rows []struct{ Object json.RawMessage }
	}
	_ = json.Unmarshal([]byte(read(h, podsPath+"?includeObject=Object", kubectlAccept)), &table)
	for _, row := range table.Rows {
		if object := string(row.Object); strings.Contains(object, "registry.example") != strings.Contains(object, `"name":"pay-`) {
			t.Errorf("not at its own application's level: %s", object)
		}
	}
}

func TestRefusedDiscoveryIsPlainText(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelViewer)
	h.apps.set(h.dana.ID)
	for path, plain := range map[string]bool{"/api": true, "/apis": true, "/version": true, "/openapi/v3": true, "/api/v1": true, podsPath: false} {
		response := h.proxyRequest(http.MethodGet, "/api/v1/clusters/7/proxy"+path+"?timeout=32s", h.token(h.dana))
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "no access to this cluster") ||
			strings.HasPrefix(response.Header.Get("Content-Type"), "text/plain") != plain {
			t.Errorf("%s: %d %s %s", path, response.StatusCode, response.Header.Get("Content-Type"), body)
		}
	}
}

// annotated puts Helm's two annotations on an object as given; "-" leaves one out.
func annotated(o object, release, namespace string) object {
	notes := object{}
	for key, value := range map[string]string{helmNameAnnotation: release, helmNamespaceAnnotation: namespace} {
		if value != "-" {
			notes[key] = value
		}
	}
	o["metadata"].(map[string]any)["annotations"] = notes
	return o
}

// Who reaches an object by naming it, for each thing its annotations can say.
func TestAReleaseComesBeforeAnObjectTarget(t *testing.T) {
	for _, tc := range []struct {
		release, namespace  string
		byObject, byRelease bool
	}{
		{"-", "-", true, false},
		{"tools", "tools", true, false}, // a release of another namespace
		{"tools", "data", false, true},
		{"tools", "-", false, false},
		{"-", "data", false, false},
		{"-", "tools", false, false},
		{"", "", false, false},
		{"tools", "", false, false},
		{"", "tools", false, false},
		{"tools", " data", false, false},
		{"tools", "Data", false, false},
		{"to ols", "elsewhere", false, false},
	} {
		h := newAppHarness(t, db.ApplicationLevelLogs)
		made := fakecluster.Workload("apps/v1", "Deployment", "taken", nil)
		set := fakecluster.Workload("apps/v1", "ReplicaSet", "taken-1", made)
		h.cluster.Add(annotated(made, tc.release, tc.namespace), set, fakecluster.Pod("taken-1-a", set))
		for kind, want := range map[string]bool{db.TargetObject: tc.byObject, db.TargetHelmRelease: tc.byRelease} {
			grant := releaseGrant("shop", db.ApplicationLevelLogs)
			grant.Targets[0].Kind, grant.Targets[0].Value = kind, map[string]string{
				db.TargetObject: "Deployment.apps/taken", db.TargetHelmRelease: "tools"}[kind]
			h.apps.set(9, grant)
			listed, body := h.ask(t, http.MethodGet, podsPath, "application/json")
			got := strings.Contains(body, "taken-1-a")
			status, _ := h.ask(t, http.MethodGet, podsPath+"/taken-1-a/log", "*/*")
			if listed != http.StatusOK || got != want || (status == http.StatusOK) != want {
				t.Errorf("release %q in %q, by %s: listed %v, log %d, want %v", tc.release, tc.namespace, kind, got, status, want)
			}
		}
	}
}

func TestOwnerWalkRefusesWhatItCannotFollow(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	chain := func(prefix string, steps int) fakecluster.Object {
		owner := fakecluster.Release(fakecluster.Make("kafka.strimzi.io/v1", "Kafka", prefix+"0", nil), "shop")
		h.cluster.Add(owner)
		for i := 1; i < steps; i++ {
			owner = fakecluster.Make("kafka.strimzi.io/v1", "Kafka", prefix+strconv.Itoa(i), owner)
			h.cluster.Add(owner)
		}
		return owner
	}
	h.cluster.Add(fakecluster.Pod("eight", chain("e", 8)), fakecluster.Pod("nine", chain("n", 9)))
	a, b := fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "a", nil), fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "b", nil)
	loop := fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "a", b)
	h.cluster.Add(loop, fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "b", a), fakecluster.Pod("looped", loop))
	h.cluster.Add(fakecluster.Pod("orphan", fakecluster.Make("apps/v1", "ReplicaSet", "gone", nil)))
	path := fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "../secrets/x", nil)
	h.cluster.Add(fakecluster.Pod("pathy", path))
	for name, want := range map[string]int{"eight": 200, "nine": 403, "looped": 403, "orphan": 403, "pathy": 403} {
		if status, body := h.ask(t, http.MethodGet, podsPath+"/"+name, "application/json"); status != want {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	for _, call := range h.cluster.Calls() {
		if strings.Contains(call, "secrets") {
			t.Errorf("an owner's name became a path: %s", call)
		}
	}
}

func TestARecreatedPodIsReadFresh(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.ask(t, http.MethodGet, podsPath, "application/json")
	h.cluster.Add(fakecluster.Pod("shop-web-1-a", fakecluster.Make("apps/v1", "ReplicaSet", "pay-web-1", nil)))
	if status, body := h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a/log", "*/*"); status != http.StatusForbidden {
		t.Fatalf("a pod that is pay's now: %d %s", status, body)
	}
}

func TestAnObjectTargetOwnsWhatItControls(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	// The same one, made by hand: a release's own is not reached by naming it.
	h.cluster.Add(fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "shop-bus", nil))
	grant := releaseGrant("shop", db.ApplicationLevelLogs)
	grant.Targets[0].Kind, grant.Targets[0].Value = db.TargetObject, "Kafka.kafka.strimzi.io/shop-bus"
	h.apps.set(9, grant)
	_, body := h.ask(t, http.MethodGet, podsPath, "application/json")
	if names := podNames(t, body); !slices.Equal(names, []string{"shop-bus-kafka-0"}) {
		t.Fatalf("got %v", names)
	}
}

func TestAMachineAccountHasNoApplicationAccess(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.store.mu.Lock()
	h.store.users[9].AccountType = db.AccountTypeMachine
	h.store.mu.Unlock()
	if status, body := h.ask(t, http.MethodGet, podsPath, "application/json"); status != http.StatusForbidden {
		t.Fatalf("got %d %s", status, body)
	}
}

func TestApplicationCallsAreRecordedOnce(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.ask(t, http.MethodGet, podsPath, "application/json")
	h.ask(t, http.MethodGet, podsPath+"/pay-web-1-a", "application/json")
	mine := []Event{}
	for _, event := range h.audit.events() {
		if event.UserID == 9 {
			mine = append(mine, event)
		}
	}
	if len(mine) != 2 {
		t.Fatalf("two calls made %d records", len(mine))
	}
	for i, want := range []int{200, 403} {
		if event := mine[i]; event.Status != want || event.Application != "shop" || event.ApplicationLevel != "logs" ||
			(want == 403) != (event.RefusedBy == RefusedByKubeMG) {
			t.Errorf("record %d: %+v", i, event)
		}
	}
}

// The console's log route takes the same path, and refuses in its own shape.
func TestTheConsoleLogRefusesInTheConsolesShape(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	missing := &CallError{Status: http.StatusNotFound, Message: "pod not found in this application"}
	router := gin.New()
	router.GET("/log/:pod", auth.RequireAuth(h.jwt), func(c *gin.Context) {
		h.proxy.ApplicationLog(c, h.dana, h.store.clusters[7], releaseGrant("shop", "logs"), "data", c.Param("pod"),
			url.Values{"tailLines": {"5"}, "follow": {c.Query("follow")}}, missing)
	})
	h.server.Config.Handler = router
	for _, pod := range []string{"pay-web-1-a", "made-up"} {
		for _, follow := range []string{"true", "false"} {
			response := h.proxyRequest(http.MethodGet, "/log/"+pod+"?follow="+follow, h.token(h.dana))
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusNotFound || string(body) != `{"error":"pod not found in this application"}` {
				t.Errorf("%s: %d %s", pod, response.StatusCode, body)
			}
		}
	}
	response := h.proxyRequest(http.MethodGet, "/log/shop-web-1-a?follow=false", h.token(h.dana))
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || string(body) != "a line from shop-web-1-a\n" ||
		!strings.HasPrefix(response.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("her own: %d %q %s", response.StatusCode, body, response.Header.Get("Content-Type"))
	}
}

// A field Kubernetes adds later is hidden, and so is one that changes from a
// word into an object.
func TestShapesCopyOnlyWhatTheyName(t *testing.T) {
	built, _ := build(map[string]any{"name": map[string]any{"x": "BRAND-NEW-FIELD"}, "other": "x",
		"list": []any{"a", map[string]any{"b": 1}}, "labels": map[string]any{"a": "b", "c": map[string]any{"d": 1}}},
		shape{"name": nil, "list": nil, "labels": stringMap})
	raw, _ := json.Marshal(built)
	if string(raw) != `{"labels":{"a":"b"}}` {
		t.Fatalf("got %s", raw)
	}
}
