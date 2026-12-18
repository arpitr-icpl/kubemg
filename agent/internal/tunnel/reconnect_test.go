package tunnel

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/kubemg/kubemg/agent/internal/kube"
	"github.com/kubemg/kubemg/agent/internal/protocol"
)

// A tunnel that worked and then broke is a new problem; one that never settled
// is the same problem again. Two agents sharing a token displace each other
// every jittered delay at the longest, and must keep backing off.
func TestTheBackoffStartsOverOnlyAfterAStableTunnel(t *testing.T) {
	dropped := errors.New("i/o timeout")
	longestDelay := maxBackoff/2 + maxBackoff
	for _, tc := range []struct {
		name string
		up   time.Duration
		err  error
		want bool
	}{
		{"never established", 0, dropped, false},
		{"displaced as soon as the other agent redialled", longestDelay, dropped, false},
		{"dropped after hours", 3 * time.Hour, dropped, true},
		{"closed cleanly at once", time.Second, nil, true},
	} {
		if got := startsOver(tc.up, tc.err); got != tc.want {
			t.Errorf("%s: startsOver(%s, %v) = %t, want %t", tc.name, tc.up, tc.err, got, tc.want)
		}
	}
}

func TestTheReadTimeoutFollowsTheServersHeartbeat(t *testing.T) {
	for heartbeat, want := range map[int]time.Duration{
		20: 45 * time.Second,
		0:  defaultReadTimeout,
		-1: defaultReadTimeout,
	} {
		if got := readTimeoutFor(heartbeat); got != want {
			t.Errorf("readTimeoutFor(%d) = %s, want %s", heartbeat, got, want)
		}
	}
}

// bastionHandshake stands in for a server that completes the handshake and then
// hands the connection to after.
func bastionHandshake(t *testing.T, after func(*websocket.Conn)) *Client {
	t.Helper()
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		var hello protocol.Message
		if conn.ReadJSON(&hello) != nil {
			return
		}
		if conn.WriteJSON(protocol.Message{Type: protocol.MessageWelcome, Welcome: &protocol.Welcome{
			ProtocolVersion: protocol.ProtocolVersion, ClusterID: 7, ClusterName: "edge", HeartbeatSeconds: 20,
		}}) != nil {
			return
		}
		after(conn)
	}))
	t.Cleanup(server.Close)

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("sa-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	kubeClient, err := kube.New(kube.Options{APIURL: server.URL, InsecureSkipVerify: true, TokenPath: tokenPath})
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(Options{BastionURL: server.URL, Token: "kmg_test", Kube: kubeClient})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// stopWhenConnected runs the client, stops it once the tunnel is up, and
// returns how long Run took to return after that.
func stopWhenConnected(t *testing.T, client *Client) time.Duration {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_ = client.Run(ctx)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !client.Connected() {
		if time.Now().After(deadline) {
			t.Fatal("the tunnel was never established")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopped := time.Now()
	cancel()
	select {
	case <-finished:
		return time.Since(stopped)
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not stop")
		return 0
	}
}

func TestAStoppingAgentSaysGoodbye(t *testing.T) {
	ended := make(chan error, 1)
	client := bastionHandshake(t, func(conn *websocket.Conn) {
		_, _, err := conn.ReadMessage()
		ended <- err
	})
	stopWhenConnected(t, client)
	if err := <-ended; !websocket.IsCloseError(err, websocket.CloseGoingAway) {
		t.Fatalf("the server should see the agent leave, got %v", err)
	}
}

func TestAStoppingAgentDoesNotWaitForASilentServer(t *testing.T) {
	release := make(chan struct{})
	client := bastionHandshake(t, func(*websocket.Conn) { <-release })
	defer close(release)
	if took := stopWhenConnected(t, client); took > stopDrain+stopClose+3*time.Second {
		t.Fatalf("stopping took %s", took)
	}
}
