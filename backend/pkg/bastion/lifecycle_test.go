package bastion

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// lifecycleEvents are the records of one verb, with each path query parsed.
func lifecycleEvents(t *testing.T, h *harness, verb string) ([]Event, []url.Values) {
	t.Helper()
	var events []Event
	var queries []url.Values
	for _, event := range h.audit.events() {
		if event.Verb != verb {
			continue
		}
		raw, found := strings.CutPrefix(event.Path, "/agent/v1/tunnel?")
		if !found {
			t.Fatalf("unexpected path: %q", event.Path)
		}
		query, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatalf("parse path query: %v", err)
		}
		events = append(events, event)
		queries = append(queries, query)
	}
	return events, queries
}

// attachedHarness is a bastion with an auditor and one agent on it.
func attachedHarness(t *testing.T) (*harness, *fakeAgent) {
	t.Helper()
	h := newHarness(t)
	h.gateway.UseAuditor(h.audit)
	h.addCluster(1, "prod-eu", "kmg_valid")
	agent, err := h.dialAgent("kmg_valid", okResponse("{}"))
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	waitFor(t, func() bool { return h.gateway.Registry().Connected(1) })
	return h, agent
}

// theDisconnect waits for the one disconnect record a test provoked.
func theDisconnect(t *testing.T, h *harness) (Event, url.Values) {
	t.Helper()
	waitFor(t, func() bool {
		events, _ := lifecycleEvents(t, h, VerbAgentDisconnected)
		return len(events) > 0
	})
	events, queries := lifecycleEvents(t, h, VerbAgentDisconnected)
	if len(events) != 1 {
		t.Fatalf("expected one disconnect record, got %d", len(events))
	}
	return events[0], queries[0]
}

func TestAnAgentConnectingIsRecorded(t *testing.T) {
	h, _ := attachedHarness(t)

	events, queries := lifecycleEvents(t, h, VerbAgentConnected)
	if len(events) != 1 {
		t.Fatalf("expected one connect record, got %d", len(events))
	}
	event, query := events[0], queries[0]
	if event.ClusterID != 1 || event.Cluster != "prod-eu" || event.Username != AgentActor ||
		event.Status != http.StatusOK || event.Error != "" {
		t.Fatalf("unexpected connect record: %+v", event)
	}
	if query.Get("agent_version") != "test-agent" || query.Get("kubernetes_version") != "v1.31.4" ||
		query.Get("source") == "" {
		t.Fatalf("the record should name both versions and the address, got %v", query)
	}
	if strings.Contains(event.Path, "kmg_valid") {
		t.Fatal("the record must not carry the credential")
	}
}

func TestAnAgentLeavingIsRecordedAsClean(t *testing.T) {
	h, agent := attachedHarness(t)
	if err := agent.conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseGoingAway, ""), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	event, query := theDisconnect(t, h)
	if event.Status != http.StatusOK || event.Error != "" {
		t.Fatalf("an agent that left is not a failure: %+v", event)
	}
	if _, err := time.ParseDuration(query.Get("duration")); err != nil {
		t.Fatalf("the record should say how long the tunnel was up, got %v", query)
	}
}

func TestADroppedTunnelIsRecordedWithItsCause(t *testing.T) {
	h, agent := attachedHarness(t)
	_ = agent.conn.UnderlyingConn().Close()

	event, _ := theDisconnect(t, h)
	if event.Status != http.StatusInternalServerError || event.Error == "" {
		t.Fatalf("a dropped tunnel should carry its cause: %+v", event)
	}
}

func TestARetiredTunnelIsRecordedAsRefused(t *testing.T) {
	h, _ := attachedHarness(t)
	h.gateway.Retire(1)

	event, _ := theDisconnect(t, h)
	if event.Status != http.StatusUnauthorized || event.Error != ErrCredentialRetired.Error() {
		t.Fatalf("a rotation should say so: %+v", event)
	}
}

// The displaced tunnel did not leave the cluster without an agent, so it is the
// displacement that is recorded, beside the new agent's connect.
func TestADisplacementIsNotAlsoADisconnect(t *testing.T) {
	h, first := attachedHarness(t)
	if _, err := h.dialAgent("kmg_valid", okResponse("{}")); err != nil {
		t.Fatalf("dial second agent: %v", err)
	}
	select {
	case <-first.done:
	case <-time.After(3 * time.Second):
		t.Fatal("the displaced agent was not hung up on")
	}
	waitFor(t, func() bool {
		connects, _ := lifecycleEvents(t, h, VerbAgentConnected)
		return len(connects) == 2
	})
	if displaced, _ := lifecycleEvents(t, h, VerbAgentDisplaced); len(displaced) != 1 {
		t.Fatalf("expected one displacement, got %d", len(displaced))
	}
	if gone, _ := lifecycleEvents(t, h, VerbAgentDisconnected); len(gone) != 0 {
		t.Fatalf("a displacement is not a disconnect, got %d", len(gone))
	}
}
