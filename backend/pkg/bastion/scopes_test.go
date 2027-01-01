package bastion

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

// Several grants on one cluster, seen from the cluster's side: which groups each
// call is sent under, through every way in, in whatever order they were read.

const (
	wayKubectl = "kubectl"        // Handle, request and response
	wayWatch   = "kubectl watch"  // Handle, body stream
	wayExec    = "terminal"       // Handle, upgraded session
	wayConsole = "console action" // CallWithHeader, which Call and Helm use
	wayStream  = "console stream" // Watch
)

func directGrant(role, namespaces string) db.UserClusterAccess {
	return db.UserClusterAccess{UserID: 10, ClusterID: 1, K8sRole: role, Namespaces: namespaces, Source: db.GrantSourceLocal}
}

func teamGrant(name, role, namespaces string) db.UserClusterAccess {
	return db.InheritedAccess(10, db.GroupClusterAccess{ClusterID: 1, K8sRole: role, Namespaces: namespaces}, name)
}

type scopeHarness struct {
	*harness
	agent *fakeAgent
	user  *db.User
}

func newScopeHarness(t *testing.T) *scopeHarness {
	t.Helper()
	h := newHarness(t)
	cluster := h.addCluster(1, "prod-eu", "kmg_valid")
	h.store.mu.Lock()
	cluster.AgentTeamGroups = "ops,payments"
	cluster.AgentReadOnlyGroup = true
	h.store.mu.Unlock()
	user := h.addUser(10, "dana", db.SystemRoleUser)

	agent, err := h.dialStreamingAgent("kmg_valid", okResponse(`{"kind":"List","items":[]}`),
		func(a *fakeAgent, id string, open StreamOpen) {
			status := http.StatusOK
			if open.Upgrade {
				status = http.StatusSwitchingProtocols
			}
			_ = a.send(Message{Type: MessageStreamStart, ID: id, StreamStart: &StreamStart{Status: status}})
			_ = a.send(Message{Type: MessageStreamClose, ID: id, StreamClose: &StreamClose{}})
		})
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	waitFor(t, func() bool { return h.gateway.Registry().Connected(1) })
	return &scopeHarness{harness: h, agent: agent, user: user}
}

func (h *scopeHarness) hold(grants ...db.UserClusterAccess) {
	access := grants[0]
	for _, grant := range grants[1:] {
		access = db.MergeAccess(access, grant)
	}
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	h.store.access[10] = map[uint]db.UserClusterAccess{1: access}
}

// call makes one call and answers the groups the cluster was shown, or nil when
// kubemg refused it. It checks that the audit row says the same.
func (h *scopeHarness) call(way, method, path string) []string {
	h.t.Helper()
	requests, opens, rows := len(h.agent.requests()), len(h.agent.streamOpens()), len(h.audit.events())
	url := "/api/v1/clusters/1/proxy" + path

	switch way {
	case wayKubectl, wayWatch:
		resp := h.proxyRequest(method, url, h.token(h.user))
		_, _ = io.Copy(io.Discard, resp.Body)
	case wayExec:
		dialer := *websocket.DefaultDialer
		dialer.Subprotocols = ChannelSubprotocols
		conn, _, err := dialer.Dial("ws"+strings.TrimPrefix(h.server.URL, "http")+url,
			http.Header{"Authorization": {"Bearer " + h.token(h.user)}})
		if err == nil {
			_ = conn.Close()
		}
	case wayConsole, wayStream:
		access, _ := h.store.AccessForUser(context.Background(), 10)
		cluster, _ := h.store.ClusterByID(context.Background(), 1)
		user, _ := h.store.UserByID(context.Background(), 10)
		grant, ok := db.EffectiveGrant(user, cluster, access, false, time.Now())
		if !ok {
			h.t.Fatal("the person holds nothing on the cluster")
		}
		if way == wayConsole {
			_, _ = h.proxy.Call(context.Background(), user, cluster, grant, method, path, nil, nil)
		} else if stream, err := h.proxy.Watch(context.Background(), user, cluster, grant, path); err == nil {
			stream.Close(nil)
		}
	}

	waitFor(h.t, func() bool { return len(h.audit.events()) > rows })
	event := h.audit.events()[rows]
	var sent []string
	if seen := h.agent.requests(); len(seen) > requests {
		sent = seen[len(seen)-1].Header["Impersonate-Group"]
	}
	if seen := h.agent.streamOpens(); len(seen) > opens {
		sent = seen[len(seen)-1].Header["Impersonate-Group"]
	}
	if sent == nil {
		if event.Status != http.StatusForbidden || event.RefusedBy != RefusedByKubeMG || event.Error == "" {
			h.t.Fatalf("%s %s %s did not reach the cluster, and its row is %+v", way, method, path, event)
		}
		// The mode withholds a team where its grant does cover the call.
		withheld := len(event.WithheldTeamGroups) > 0 && !strings.HasPrefix(event.Error, "Read-only mode")
		if withheld || slices.ContainsFunc(event.ImpersonatedGroups, confirmable) {
			h.t.Fatalf("%s %s %s: the refusal's row claims a team: %+v", way, method, path, event)
		}
	} else if !slices.Equal(event.ImpersonatedGroups, sent) {
		h.t.Fatalf("%s %s %s: audited %v, sent %v", way, method, path, event.ImpersonatedGroups, sent)
	}
	return sent
}

func podsIn(namespace string) string {
	if namespace == "" {
		return "/api/v1/pods"
	}
	return "/api/v1/namespaces/" + namespace + "/pods"
}

func groups(role string, teams ...string) []string {
	out := []string{GroupPrefix + role, GroupAllUsers}
	for _, name := range teams {
		out = append(out, TeamGroupPrefix+name)
	}
	return out
}

func TestEachGrantCountsOnlyWhereItWasGiven(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	elevation := directGrant(db.K8sRoleClusterAdmin, "a")
	elevation.Source, elevation.ExpiresAt = db.GrantSourceJIT, &soon
	view, edit := db.K8sRoleView, db.K8sRoleEdit

	cases := []struct {
		name   string
		grants []db.UserClusterAccess
		// places maps a namespace ("" for a call across all of them) to the groups
		// it is sent under; nil is refused.
		places map[string][]string
	}{
		{"cluster-wide view, edit in a", []db.UserClusterAccess{directGrant(view, ""), directGrant(edit, "a")},
			map[string][]string{"": groups(view), "a": groups(edit), "b": groups(view)}},
		{"edit in a, view in b", []db.UserClusterAccess{directGrant(edit, "a"), directGrant(view, "b")},
			map[string][]string{"": nil, "a": groups(edit), "b": groups(view), "c": nil}},
		{"cluster-wide edit, view in a", []db.UserClusterAccess{directGrant(edit, ""), directGrant(view, "a")},
			map[string][]string{"": groups(edit), "a": groups(edit), "b": groups(edit)}},
		{"cluster-wide view, elevation in a", []db.UserClusterAccess{directGrant(view, ""), elevation},
			map[string][]string{"": groups(view), "a": groups(db.K8sRoleClusterAdmin), "b": groups(view)}},
		{"teams in their own namespaces",
			[]db.UserClusterAccess{directGrant(view, ""), teamGrant("payments", edit, "a"), teamGrant("ops", view, "a,b")},
			map[string][]string{"": groups(view), "a": groups(edit, "ops", "payments"), "b": groups(view, "ops"), "c": groups(view)}},
		{"one grant", []db.UserClusterAccess{teamGrant("payments", edit, "a")},
			map[string][]string{"": nil, "a": groups(edit, "payments"), "b": nil}},
	}

	h := newScopeHarness(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Each rotation and its reverse: every order for up to three grants.
			for i := range tc.grants {
				order := slices.Concat(tc.grants[i:], tc.grants[:i])
				for range 2 {
					h.hold(order...)
					for place, want := range tc.places {
						ask := func(way, method, path string) {
							t.Helper()
							if got := h.call(way, method, path); !slices.Equal(got, want) {
								t.Fatalf("order %d, %s %s %s: sent as %v, want %v", i, way, method, path, got, want)
							}
						}
						for _, way := range []string{wayKubectl, wayConsole} {
							ask(way, http.MethodGet, podsIn(place))
							ask(way, http.MethodDelete, podsIn(place))
							ask(way, http.MethodPost, podsIn(place))
						}
						ask(wayWatch, http.MethodGet, podsIn(place)+"?watch=true")
						ask(wayStream, http.MethodGet, podsIn(place)+"?watch=true")
						if place != "" {
							ask(wayExec, http.MethodGet, podsIn(place)+"/web/exec?command=sh&stdin=true&tty=true")
							ask(wayWatch, http.MethodGet, podsIn(place)+"/web/log?follow=true")
						}
					}
					slices.Reverse(order)
				}
			}
		})
	}
}

// An elevation is the role in its own namespace while it lasts, and not a moment
// after, though nothing has swept the row.
func TestAnElevationStopsAtItsEnd(t *testing.T) {
	h := newScopeHarness(t)
	held := func(end time.Time) []string {
		elevation := directGrant(db.K8sRoleEdit, "a")
		elevation.Source, elevation.ExpiresAt = db.GrantSourceJIT, &end
		h.hold(directGrant(db.K8sRoleView, ""), elevation)
		return h.call(wayKubectl, http.MethodDelete, podsIn("a")+"/web")
	}
	if got := held(time.Now().Add(time.Minute)); !slices.Equal(got, groups(db.K8sRoleEdit)) {
		t.Fatalf("during the elevation: %v", got)
	}
	if got := held(time.Now().Add(-time.Millisecond)); !slices.Equal(got, groups(db.K8sRoleView)) {
		t.Fatalf("after the elevation: %v", got)
	}
}

// Read-only mode lowers the namespace a person holds more in along with the rest.
func TestReadOnlyModeHoldsInEveryScope(t *testing.T) {
	h := newScopeHarness(t)
	h.setReadOnly(h.user, nil, db.ReadOnlyScopeAll)
	h.hold(directGrant(db.K8sRoleView, ""), directGrant(db.K8sRoleClusterAdmin, "a"), teamGrant("payments", db.K8sRoleEdit, "a"))
	for _, way := range []string{wayKubectl, wayConsole} {
		for _, place := range []string{"a", "b"} {
			if got := h.call(way, http.MethodDelete, podsIn(place)+"/web"); got != nil {
				t.Fatalf("%s: a write in %s was sent as %v", way, place, got)
			}
			if got := h.call(way, http.MethodGet, podsIn(place)); !slices.Equal(got, groups(db.K8sRoleView)) {
				t.Fatalf("%s: a read in %s was sent as %v", way, place, got)
			}
		}
	}
	if got := h.call(wayExec, http.MethodGet, podsIn("a")+"/web/exec?command=sh"); got != nil {
		t.Fatalf("a terminal in a was opened as %v", got)
	}
}

// A read-only kubeconfig lowers the namespace its holder has more in, too.
func TestReadOnlyCredentialHoldsInEveryScope(t *testing.T) {
	h := newScopeHarness(t)
	h.hold(directGrant(db.K8sRoleView, ""), directGrant(db.K8sRoleEdit, "a"))
	token, _, _, err := h.jwt.GenerateProxyToken(h.user.ID, h.user.Username, h.user.Role, 1, time.Hour, true)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if resp := h.proxyRequest(http.MethodDelete, "/api/v1/clusters/1/proxy"+podsIn("a")+"/web", token); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a write in a answered %d", resp.StatusCode)
	}
	if resp := h.proxyRequest(http.MethodGet, "/api/v1/clusters/1/proxy"+podsIn("a"), token); resp.StatusCode != http.StatusOK {
		t.Fatalf("a read in a answered %d", resp.StatusCode)
	}
	seen := h.agent.requests()
	if len(seen) != 1 || !slices.Equal(seen[0].Header["Impersonate-Group"], groups(db.K8sRoleView)) {
		t.Fatalf("sent %+v, want the read alone, as view", seen)
	}
}

// Discovery names no namespace and kubectl cannot start without it, so it is let
// through where nothing covers it, under the weakest role held and no team.
func TestDiscoveryIsSentAsTheWeakestRole(t *testing.T) {
	h := newScopeHarness(t)
	h.hold(teamGrant("payments", db.K8sRoleEdit, "a"), directGrant(db.K8sRoleView, "b"))
	for _, way := range []string{wayKubectl, wayConsole} {
		if got := h.call(way, http.MethodGet, "/apis/apps/v1"); !slices.Equal(got, groups(db.K8sRoleView)) {
			t.Fatalf("%s: discovery sent as %v", way, got)
		}
		if got := h.call(way, http.MethodPost, "/apis/apps/v1"); got != nil {
			t.Fatalf("%s: a write to a discovery path was sent as %v", way, got)
		}
	}
}

// The agent's own namespace, and every Secret at once, take cluster-admin there.
// Holding it in some other namespace is not that.
func TestTheAgentNamespaceNeedsClusterAdminThere(t *testing.T) {
	h := newScopeHarness(t)
	h.proxy.SetAgentNamespaces("kubemg-system")
	h.hold(directGrant(db.K8sRoleEdit, ""), directGrant(db.K8sRoleClusterAdmin, "a"))
	for _, way := range []string{wayKubectl, wayConsole, wayStream} {
		if got := h.call(way, http.MethodGet, podsIn("kubemg-system")); got != nil {
			t.Fatalf("%s: the agent's namespace was reached as %v", way, got)
		}
	}
	if got := h.call(wayKubectl, http.MethodGet, "/api/v1/secrets"); got != nil {
		t.Fatalf("every Secret was read as %v", got)
	}
}
