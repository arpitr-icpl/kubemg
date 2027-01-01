package bastion

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/internal/fakecluster"
	"github.com/kubemg/kubemg/backend/pkg/auth"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

// What Go's HTTP client says in the agent when a call fails, for a call that was
// about somebody else's object and carried the cluster's own continue token.
const agentWords = `Get "https://10.43.0.1:443/api/v1/namespaces/data/pods/pay-web-1-a?continue=Q09OVElOVUUtVE9LRU4&limit=250": dial tcp 10.43.0.1:443: connect: connection refused`

var agentSecrets = []string{"10.43.0.1", "pay-web", "Q09OVElOVUUtVE9LRU4", "https://", "dial tcp"}

func namesNothing(t *testing.T, where, text string) {
	t.Helper()
	for _, word := range agentSecrets {
		if strings.Contains(text, word) {
			t.Errorf("%s holds %q: %s", where, word, text)
		}
	}
}

// failingHarness is an application harness whose agent answers a call itself when
// broken returns something for it.
func failingHarness(t *testing.T, level string, broken func(Request) *Response) *appHarness {
	t.Helper()
	h := newHarness(t)
	apps := &fakeApplications{grants: map[uint][]db.ApplicationGrant{9: {releaseGrant("shop", level)}}}
	h.proxy.applications = apps
	h.proxy.limiter = NewRateLimiter(RateLimit{PerSecond: 100000, Burst: 100000})
	h.addCluster(7, "edge", "agent-token")
	out := &appHarness{harness: h, cluster: fakecluster.ShopAndPay(), apps: apps, dana: h.addUser(9, "dana", db.SystemRoleUser)}
	// Enough of a namespace for a second page.
	for i := range 300 {
		out.cluster.Add(fakecluster.Pod("a-"+strconv.Itoa(1000+i), nil))
	}
	var err error
	out.agent, err = h.dialStreamingAgent("agent-token", func(request Request) Response {
		if answer := broken(request); answer != nil {
			return *answer
		}
		status, body := out.cluster.Get(request.Path, headerValue(request.Header, "Accept"))
		return Response{Status: status, Body: body}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return h.gateway.Registry().Connected(7) })
	return out
}

// hers checks every record in the trail that carries Dana's name.
func (h *appHarness) hers(t *testing.T, where string) {
	t.Helper()
	for _, event := range h.audit.events() {
		if event.UserID == h.dana.ID {
			namesNothing(t, where+", her record", fmt.Sprintf("%+v", event))
		}
	}
}

// Every way a call can fail, at every step of every kind of read. Each has to be
// said, and in kubemg's words alone.
func TestAFailureNeverSaysWhatWasBeingRead(t *testing.T) {
	path := func(request Request) string { bare, _, _ := strings.Cut(request.Path, "?"); return bare }
	reader := func(request Request) bool {
		return headerValue(request.Header, "Impersonate-User") == applicationReader.Username
	}
	steps := map[string]struct {
		at   func(Request) bool
		asks []string
	}{
		"the first list": {func(r Request) bool {
			return !reader(r) && !strings.Contains(r.Path, "continue=") && strings.Contains(r.Path, "limit=")
		},
			[]string{podsPath, podsPath + "?includeObject=Object", podsPath + "?limit=1", podsPath + "?fieldSelector=metadata.name%3Dshop-web-1-a",
				podsPath + "?labelSelector=app%3Dshop", podsPath + "/shop-web-1-a", podsPath + "/shop-web-1-a/log", podsPath + "/shop-web-1-a/log?follow=true",
				"/apis/apps/v1/namespaces/data/deployments", "/api/v1/namespaces/data/events", "/api/v1/namespaces/data/events/shop-web-1-a.1"}},
		"a later page": {func(r Request) bool { return !reader(r) && strings.Contains(r.Path, "continue=") },
			[]string{podsPath, podsPath + "/shop-web-1-a", podsPath + "/shop-web-1-a/log", podsPath + "?fieldSelector=metadata.name%3Dshop-web-1-a"}},
		"an owner list": {func(r Request) bool { return reader(r) && strings.HasSuffix(path(r), "/replicasets") },
			[]string{podsPath, podsPath + "/shop-web-1-a", podsPath + "/shop-web-1-a/log"}},
		"the object itself": {func(r Request) bool { return !reader(r) && strings.HasSuffix(path(r), "/shop-web-1-a") },
			[]string{podsPath + "/shop-web-1-a", podsPath + "/shop-web-1-a?includeObject=Object"}},
		"the log": {func(r Request) bool { return strings.HasSuffix(path(r), "/log") }, []string{podsPath + "/shop-web-1-a/log"}},
		"discovery": {func(r Request) bool { return !reader(r) && !strings.Contains(r.Path, "/namespaces/") },
			[]string{"/api", "/apis", "/api/v1", "/version", "/openapi/v2"}},
	}
	quoted, _ := json.Marshal(map[string]any{"kind": "Status", "message": agentWords, "metadata": map[string]any{"continue": agentWords}})
	failures := map[string]Response{
		"the agent's error": {Error: agentWords},
		"not gzip":          {Status: 200, Header: map[string][]string{"Content-Encoding": {"gzip"}}, Body: []byte(agentWords)},
	}
	for _, status := range []int{301, 400, 401, 403, 404, 409, 410, 429, 500, 503, 999} {
		failures["a Status "+strconv.Itoa(status)] = Response{Status: status, Body: quoted,
			Header: map[string][]string{"Warning": {agentWords}, "Location": {agentWords}}}
	}
	for step, one := range steps {
		for failure, answer := range failures {
			// Discovery is passed on as it came, still packed when it is a 200.
			if step == "discovery" && failure == "not gzip" {
				continue
			}
			var reached atomic.Bool
			h := failingHarness(t, db.ApplicationLevelViewer, func(request Request) *Response {
				if !one.at(request) {
					return nil
				}
				reached.Store(true)
				return &answer
			})
			for _, ask := range one.asks {
				for _, accept := range []string{"application/json", kubectlAccept} {
					where := step + ", " + failure + ", " + ask
					response := h.proxyRequestAs(t, ask, accept)
					body, _ := io.ReadAll(response.Body)
					response.Body.Close()
					var said struct{ Message, Error string }
					if response.StatusCode < 400 || json.Unmarshal(body, &said) != nil || said.Message == "" || said.Error != said.Message {
						t.Errorf("%s: %d %s", where, response.StatusCode, body)
					}
					namesNothing(t, where, string(body)+fmt.Sprint(response.Header))
				}
			}
			if !reached.Load() {
				t.Errorf("%s: nothing failed", step)
			}
			if step != "discovery" && step != "the first list" {
				_, _, refused := h.proxy.ApplicationPods(context.Background(), h.dana, h.store.clusters[7], releaseGrant("shop", "viewer"), "")
				if refused != nil {
					namesNothing(t, step+", console pods", refused.Message)
				}
			}
			h.hers(t, step+", "+failure)
		}
	}
}

func (h *appHarness) proxyRequestAs(t *testing.T, path, accept string) *http.Response {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, h.server.URL+"/api/v1/clusters/7/proxy"+path, nil)
	request.Header.Set("Authorization", "Bearer "+h.token(h.dana))
	request.Header.Set("Accept", accept)
	// A redirect from the cluster must not be followed, or sent.
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// The same steps through what the console calls.
func TestTheConsolesFailuresNameNothingEither(t *testing.T) {
	for name, at := range map[string]func(string) bool{
		"every list":    func(path string) bool { return strings.Contains(path, "limit=") },
		"a later page":  func(path string) bool { return strings.Contains(path, "continue=") },
		"an owner list": func(path string) bool { return strings.Contains(path, "/replicasets?") },
		"one owner": func(path string) bool {
			return strings.Contains(path, "/kafkas/") || strings.Contains(path, "/strimzipodsets/")
		},
	} {
		for _, answer := range []Response{{Error: agentWords}, {Status: 500, Body: []byte(`{"message":` + strconv.Quote(agentWords) + `}`)}} {
			h := failingHarness(t, db.ApplicationLevelViewer, func(request Request) *Response {
				if at(request.Path) {
					return &answer
				}
				return nil
			})
			cluster, grant := h.store.clusters[7], releaseGrant("shop", db.ApplicationLevelViewer)
			_, _, pods := h.proxy.ApplicationPods(context.Background(), h.dana, cluster, grant, "")
			_, workloads := h.proxy.ApplicationWorkloads(context.Background(), h.dana, cluster, grant)
			h.proxy.ApplicationHealth(context.Background(), h.dana, cluster, []db.ApplicationGrant{grant})
			for route, refused := range map[string]*CallError{"pods": pods, "workloads": workloads} {
				if refused != nil {
					namesNothing(t, name+", "+route, refused.Message)
				}
			}
			// One owner the cluster did answer about costs its own pods only.
			if pods == nil && (name != "one owner" || answer.Error != "") {
				t.Errorf("%s: the pods were answered", name)
			}
			h.hers(t, name)
		}
	}
	// Where the words do go: the reader's own record.
	h := failingHarness(t, db.ApplicationLevelLogs, func(request Request) *Response {
		if strings.Contains(request.Path, "/replicasets?") {
			return &Response{Error: agentWords}
		}
		return nil
	})
	h.ask(t, http.MethodGet, podsPath, "application/json")
	kept := false
	for _, event := range h.audit.events() {
		kept = kept || (event.UserID == 0 && event.Username == applicationReader.Username && event.Error == agentWords)
	}
	if !kept {
		t.Error("the reader's record lost what the agent said")
	}
}

// An answer too large for the tunnel is still read in smaller pages, and where it
// cannot be, still says so.
func TestTooLargeIsStillSaidAndStillRetried(t *testing.T) {
	large := func(over int) func(Request) *Response {
		return func(request Request) *Response {
			_, query, _ := strings.Cut(request.Path, "?")
			values, _ := url.ParseQuery(query)
			if limit, _ := strconv.Atoi(values.Get("limit")); limit > over {
				return &Response{Error: agentResponseTooLarge}
			}
			return nil
		}
	}
	h := failingHarness(t, db.ApplicationLevelLogs, large(100))
	if status, body := h.ask(t, http.MethodGet, podsPath, "application/json"); status != http.StatusOK || len(podNames(t, body)) != 2 {
		t.Errorf("smaller pages: %d %s", status, body)
	}
	h = failingHarness(t, db.ApplicationLevelLogs, large(0))
	if status, body := h.ask(t, http.MethodGet, podsPath, "application/json"); status != http.StatusBadGateway ||
		!strings.Contains(body, "KUBEMG_TUNNEL_MAX_RESPONSE_BYTES") {
		t.Errorf("nothing small enough: %d %s", status, body)
	}
}

// A followed log: refused as it opens, answered with an error as if it were the
// log, and cut off half way. For kubectl and for the console.
func TestAFollowedLogsFailuresNameNothing(t *testing.T) {
	data := func(words string) Message {
		return Message{Type: MessageStreamData, StreamData: &StreamData{Data: []byte(words)}}
	}
	for name, tc := range map[string]struct {
		start  StreamStart
		then   []Message
		status int
	}{
		"the agent could not open it": {StreamStart{Error: agentWords}, nil, http.StatusBadGateway},
		"the cluster refused it":      {StreamStart{Error: agentWords, Status: 403}, nil, http.StatusForbidden},
		"an error sent as the log": {StreamStart{Status: 400, Header: map[string][]string{"Warning": {agentWords}}},
			[]Message{data(agentWords), {Type: MessageStreamClose, StreamClose: &StreamClose{}}}, http.StatusBadRequest},
		"cut off half way": {StreamStart{Status: 200, Header: map[string][]string{"Warning": {agentWords}}},
			[]Message{data("one line\n"), {Type: MessageStreamClose, StreamClose: &StreamClose{Error: agentWords}}}, http.StatusOK},
	} {
		for _, console := range []bool{false, true} {
			h := newAppHarness(t, db.ApplicationLevelLogs)
			h.agent.mu.Lock()
			h.agent.onStream = func(agent *fakeAgent, id string, _ StreamOpen) {
				_ = agent.send(Message{Type: MessageStreamStart, ID: id, StreamStart: &tc.start})
				for _, message := range tc.then {
					message.ID = id
					_ = agent.send(message)
				}
			}
			h.agent.mu.Unlock()
			at := "/api/v1/clusters/7/proxy" + podsPath + "/shop-web-1-a/log?follow=true"
			if console {
				router := gin.New()
				router.GET("/log", auth.RequireAuth(h.jwt), func(c *gin.Context) {
					h.proxy.ApplicationLog(c, h.dana, h.store.clusters[7], releaseGrant("shop", "logs"), "data", "shop-web-1-a",
						url.Values{"follow": {"true"}}, refusal("missing"))
				})
				h.server.Config.Handler = router
				at = "/log"
			}
			response := h.proxyRequest(http.MethodGet, at, h.token(h.dana))
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			where := fmt.Sprintf("%s, console %v", name, console)
			if response.StatusCode != tc.status || (tc.status == 200) != (string(body) == "one line\n") || len(body) == 0 {
				t.Errorf("%s: %d %s", where, response.StatusCode, body)
			}
			namesNothing(t, where, string(body)+fmt.Sprint(response.Header))
			waitFor(t, func() bool {
				events := h.audit.events()
				last := events[len(events)-1]
				return last.UserID == 9 && last.Error != "" && (tc.status != 200 || last.Phase == PhaseClose)
			})
			h.hers(t, where)
		}
	}
}

// A followed log whose agent goes away.
func TestALogWhoseAgentLeavesSaysSoPlainly(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	response := h.proxyRequest(http.MethodGet, "/api/v1/clusters/7/proxy"+podsPath+"/shop-web-1-a/log?follow=true", h.token(h.dana))
	defer response.Body.Close()
	_, _ = io.ReadFull(response.Body, make([]byte, len("first line\n")))
	h.agent.close()
	_, _ = io.ReadAll(response.Body)
	waitFor(t, func() bool {
		events := h.audit.events()
		last := events[len(events)-1]
		return last.Phase == PhaseClose && (last.Error == "the in-cluster agent disconnected, so the log ended" ||
			last.Error == "the log was cut off on the cluster's side")
	})
}

// A definite "not there" is asked once in the cache time, however many requests
// come; a failure is asked again each time; and neither ever opens anything.
func TestAnAbsentOwnerIsRememberedAndAFailureIsNot(t *testing.T) {
	const event = "/api/v1/namespaces/data/events"
	gone := fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "gone", nil)
	add := func(h *appHarness) {
		h.cluster.Add(about(fakecluster.Make("v1", "Event", "gone.1", nil), gone),
			about(fakecluster.Make("v1", "Event", "odd.1", nil), fakecluster.Make("nowhere.example.com/v1", "Thing", "x", nil)))
	}
	reads := func(h *appHarness, part string) int {
		count := 0
		for _, call := range h.cluster.Calls() {
			if strings.Contains(call, part) {
				count++
			}
		}
		return count
	}
	h := newAppHarness(t, db.ApplicationLevelViewer)
	add(h)
	for range 4 {
		if status, body := h.ask(t, http.MethodGet, event, "application/json"); status != http.StatusOK || strings.Contains(body, "gone.1") || strings.Contains(body, "odd.1") {
			t.Fatalf("%d %s", status, body)
		}
	}
	if got := reads(h, "/kafkas/gone"); got != 1 {
		t.Errorf("an owner that is not there was read %d times", got)
	}
	if got := reads(h, "/apis/nowhere.example.com"); got != 1 {
		t.Errorf("a group that is not there was read %d times", got)
	}
	// Past the cache time it is asked about again, and found.
	h.proxy.absent.InvalidateScope("7")
	h.cluster.Add(fakecluster.Release(gone, "shop"))
	if _, body := h.ask(t, http.MethodGet, event, "application/json"); !strings.Contains(body, "gone.1") {
		t.Errorf("an owner that came back is still absent: %s", body)
	}

	for _, code := range []int{403, 429, 500, 503} {
		h := newAppHarness(t, db.ApplicationLevelViewer)
		add(h)
		h.cluster.Fail = func(path string) int {
			if strings.HasSuffix(path, "/kafkas/gone") {
				return code
			}
			return 0
		}
		// There, and shop's: only the failure hides it.
		h.cluster.Add(fakecluster.Release(fakecluster.Make("kafka.strimzi.io/v1", "Kafka", "gone", nil), "shop"))
		for range 3 {
			if _, body := h.ask(t, http.MethodGet, event, "application/json"); strings.Contains(body, "gone.1") {
				t.Errorf("a %d opened it: %s", code, body)
			}
		}
		if got := reads(h, "/kafkas/gone"); got != 3 {
			t.Errorf("a %d was remembered: %d reads", code, got)
		}
		h.cluster.Fail = nil
		if _, body := h.ask(t, http.MethodGet, event, "application/json"); !strings.Contains(body, "gone.1") {
			t.Errorf("a %d outlived itself: %s", code, body)
		}
	}
}

// A pod that claims a real owner's uid under a false name gets a "not there". It
// must not hide the pods that uid really owns.
func TestAFalseReferenceDoesNotHideTheRealOwner(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	real := fakecluster.Make("core.strimzi.io/v1", "StrimziPodSet", "shop-bus-kafka", nil)
	false1 := withUID(fakecluster.Make("core.strimzi.io/v1", "StrimziPodSet", "no-such-set", nil), real["metadata"].(map[string]any)["uid"].(string))
	h.cluster.Add(fakecluster.Pod("a-liar", false1))
	for range 2 {
		_, body := h.ask(t, http.MethodGet, podsPath, "application/json")
		if names := podNames(t, body); strings.Join(names, ",") != strings.Join(shopPods, ",") {
			t.Errorf("got %v", names)
		}
		h.proxy.owners.InvalidateScope("7")
	}
}

// A record says who refused. What the cluster refused is not kubemg's, and what
// is not hers is kubemg's whether it exists or not: she can read these records.
func TestARecordSaysWhoRefused(t *testing.T) {
	last := func(h *appHarness) (found Event) {
		for _, event := range h.audit.events() {
			if event.UserID == h.dana.ID {
				found = event
			}
		}
		return found
	}
	for _, status := range []int{403, 404, 429} {
		h := failingHarness(t, db.ApplicationLevelLogs, func(request Request) *Response {
			if headerValue(request.Header, "Impersonate-User") == applicationReader.Username {
				return nil
			}
			return &Response{Status: status, Body: []byte(`{}`)}
		})
		h.proxyRequestAs(t, podsPath, "application/json").Body.Close()
		if event := last(h); event.Status != status || event.RefusedBy != "" {
			t.Errorf("kubectl, the cluster's %d: status %d, refused by %q", status, event.Status, event.RefusedBy)
		}
		h.proxy.ApplicationPods(context.Background(), h.dana, h.store.clusters[7], releaseGrant("shop", "logs"), "")
		if event := last(h); event.Status != status || event.RefusedBy != "" {
			t.Errorf("console, the cluster's %d: status %d, refused by %q", status, event.Status, event.RefusedBy)
		}
	}

	h := failingHarness(t, db.ApplicationLevelLogs, func(Request) *Response { return nil })
	for _, path := range []string{podsPath + "/pay-web-1-a", podsPath + "/nope", "/api/v1/namespaces/data/secrets", "/api/v1/namespaces/other/pods"} {
		h.proxyRequestAs(t, path, "application/json").Body.Close()
		if event := last(h); event.Status != http.StatusForbidden || event.RefusedBy != RefusedByKubeMG {
			t.Errorf("%s: status %d, refused by %q", path, event.Status, event.RefusedBy)
		}
	}
	h = newAppHarness(t, db.ApplicationLevelLogs)
	h.proxy.limiter = NewRateLimiter(RateLimit{PerSecond: 1, Burst: 1})
	// Waits cost nothing here, so the queue grows until a call is refused.
	h.proxy.limiter.sleep = func(context.Context, time.Duration) error { return nil }
	for range 20 {
		h.ask(t, http.MethodGet, "/version", "application/json")
	}
	limited := 0
	for _, event := range h.audit.events() {
		if event.UserID == h.dana.ID && event.Status == http.StatusTooManyRequests {
			limited++
			if event.RefusedBy != RefusedByKubeMG {
				t.Errorf("the rate limit is refused by %q", event.RefusedBy)
			}
		}
	}
	if limited == 0 {
		t.Error("no call reached the rate limit")
	}
}
