package bastion

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// A rollout, seen by callers on both replicas: the call under way is answered by
// the agent that had it, and the ones that come later by the agent once it is
// back on the other replica. Nobody is failed, and no write runs twice.
func TestAStoppingReplicaHandsItsClustersOver(t *testing.T) {
	store, a, b, ada := twoReplicas(t)
	started, finish := make(chan struct{}), make(chan struct{})
	first, err := a.dialAgent("tok", func(req Request) Response {
		if strings.Contains(req.Path, "slow") {
			close(started)
			<-finish
		}
		return Response{Status: 200, Body: []byte("first")}
	})
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		status int
		body   string
	}
	ask := func(r *testReplica, method, path string) chan answer {
		out := make(chan answer, 1)
		go func() {
			status, body := r.call(method, path, ada, "{}")
			out <- answer{status, string(body)}
		}()
		return out
	}

	slow := ask(b, http.MethodPost, "/api/v1/namespaces/slow/pods")
	<-started
	left := make(chan struct{})
	go func() { defer close(left); a.directory.Leave(context.Background(), 50*time.Millisecond) }()
	eventually(t, "it is no longer ready", func() bool { return !a.directory.Fresh() })
	tunnel, _ := a.gateway.registry.Get(1)
	eventually(t, "the tunnel takes no new calls", func() bool {
		tunnel.mu.Lock()
		defer tunnel.mu.Unlock()
		return tunnel.leaving
	})
	if _, err := a.dialAgent("tok", nil); err == nil {
		t.Fatal("a stopping replica took an agent")
	}
	here, there := ask(a, http.MethodPost, "/api/v1/namespaces/x/pods"), ask(b, http.MethodPost, "/api/v1/namespaces/x/pods")
	time.Sleep(100 * time.Millisecond)
	close(finish)
	if got := <-slow; got != (answer{200, "first"}) {
		t.Fatalf("the call under way: %+v", got)
	}

	<-first.done
	second, err := b.dialAgent("tok", func(Request) Response { return Response{Status: 200, Body: []byte("second")} })
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]chan answer{"on the stopping replica": here, "on the other": there} {
		if got := <-out; got != (answer{200, "second"}) {
			t.Errorf("a call %s: %+v", name, got)
		}
	}
	if len(first.requests()) != 1 || len(second.requests()) != 2 {
		t.Errorf("the cluster saw %d and %d calls", len(first.requests()), len(second.requests()))
	}
	<-left
	a.directory.Gone(context.Background())
	if others, _ := store.OtherReplicas(context.Background(), b.directory.self.ID); len(others) != 0 {
		t.Error("the stopped replica is still listed")
	}
	if got := count(append(a.verbs(), b.verbs()...), VerbAgentDisplaced); got != 0 {
		t.Errorf("a move was recorded as %d takeovers", got)
	}
}

// An agent redials at once after a clean close, and backs off after any other.
func TestAStoppingReplicaClosesCleanly(t *testing.T) {
	_, a, _, _ := twoReplicas(t)
	agent, err := a.dialAgent("tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	code := make(chan int, 1)
	agent.conn.SetCloseHandler(func(got int, _ string) error { code <- got; return nil })
	a.directory.Leave(context.Background(), 0)
	select {
	case got := <-code:
		if got != websocket.CloseGoingAway {
			t.Fatalf("closed with %d", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no close frame")
	}
	events := a.audit.events()
	if last := events[len(events)-1]; last.Verb != VerbAgentDisconnected || last.Status != http.StatusOK {
		t.Fatalf("recorded as %s %d %s", last.Verb, last.Status, last.Error)
	}
}
