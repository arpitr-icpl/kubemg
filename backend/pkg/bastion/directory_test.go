package bastion

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/pkg/auth"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

const testSigningKey = "a signing key long enough to derive a peer key from"

// sharedStore is the database several replicas share. The SQL it stands in for
// has tests of its own, against PostgreSQL: db/agent_tunnels_postgres_test.go.
type sharedStore struct {
	*tunnelStore
	dmu      sync.Mutex
	down     bool
	now      func() time.Time
	replicas map[string]db.Replica
	rows     map[uint]db.AgentTunnel
}

func newSharedStore() *sharedStore {
	return &sharedStore{
		tunnelStore: newTunnelStore(), now: time.Now,
		replicas: map[string]db.Replica{}, rows: map[uint]db.AgentTunnel{},
	}
}

// UserByID hands out a copy, as a database does: a request writes to what it reads.
func (s *sharedStore) UserByID(ctx context.Context, id uint) (*db.User, error) {
	user, err := s.tunnelStore.UserByID(ctx, id)
	if err != nil {
		return nil, err
	}
	copied := *user
	return &copied, nil
}

var errStoreDown = errors.New("the database is down")

func (s *sharedStore) lock() (func(), error) {
	s.dmu.Lock()
	if s.down {
		s.dmu.Unlock()
		return nil, errStoreDown
	}
	return s.dmu.Unlock, nil
}

func (s *sharedStore) setDown(down bool) {
	s.dmu.Lock()
	defer s.dmu.Unlock()
	s.down = down
}

func (s *sharedStore) BeatReplica(_ context.Context, replica db.Replica) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	replica.SeenAt = s.now()
	s.replicas[replica.ID] = replica
	return nil
}

func (s *sharedStore) OtherReplicas(_ context.Context, id string) ([]db.Replica, error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	var out []db.Replica
	for _, replica := range s.replicas {
		if replica.ID != id {
			out = append(out, replica)
		}
	}
	return out, nil
}

func (s *sharedStore) SilentReplicas(_ context.Context, silence time.Duration) ([]db.Replica, error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	var out []db.Replica
	for _, replica := range s.replicas {
		if s.now().Sub(replica.SeenAt) > silence {
			out = append(out, replica)
		}
	}
	return out, nil
}

func (s *sharedStore) ForgetReplica(_ context.Context, id string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	delete(s.replicas, id)
	return nil
}

func (s *sharedStore) AgentTunnels(context.Context) ([]db.TunnelLocation, error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	var out []db.TunnelLocation
	for _, row := range s.rows {
		location := db.TunnelLocation{AgentTunnel: row, Address: s.replicas[row.ReplicaID].Address}
		if row.ReleasedAt != nil {
			location.GoneFor = s.now().Sub(*row.ReleasedAt)
		}
		out = append(out, location)
	}
	return out, nil
}

func (s *sharedStore) ClaimAgentTunnel(ctx context.Context, claim db.TunnelClaim) (*db.AgentTunnel, error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	cluster, err := s.ClusterByID(ctx, claim.Tunnel.ClusterID)
	if err != nil || cluster.AgentToken != claim.Credential {
		return nil, db.ErrNotFound
	}
	next := claim.Tunnel
	next.ClaimedAt = s.now().Add(-claim.Age())
	var replaced *db.AgentTunnel
	if held, ok := s.rows[next.ClusterID]; ok && held.ReleasedAt == nil && held.TunnelID != next.TunnelID {
		if held.ClaimedAt.After(next.ClaimedAt) {
			return nil, db.ErrTunnelSuperseded
		}
		replaced = &held
	}
	s.rows[next.ClusterID] = next
	return replaced, s.UpdateClusterAgent(ctx, next.ClusterID, *claim.State)
}

func (s *sharedStore) ReleaseAgentTunnel(ctx context.Context, clusterID uint, tunnelID string, state db.AgentState) (bool, error) {
	unlock, err := s.lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	row, ok := s.rows[clusterID]
	if !ok || row.TunnelID != tunnelID || row.ReleasedAt != nil {
		return false, nil
	}
	now := s.now()
	row.ReleasedAt = &now
	s.rows[clusterID] = row
	return true, s.UpdateClusterAgent(ctx, clusterID, state)
}

func (s *sharedStore) MarkAgentTunnelsLeaving(_ context.Context, replicaID string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	for id, row := range s.rows {
		if row.ReplicaID == replicaID {
			row.Leaving = true
			s.rows[id] = row
		}
	}
	return nil
}

// testReplica is one server process: its own registry, proxy and trail, and a
// peer listener the others reach over real mutual TLS.
type testReplica struct {
	*harness
	directory *Directory
	peers     *httptest.Server
}

func newTestReplica(t *testing.T, store *sharedStore) *testReplica {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	auditor := &recordingAuditor{}
	gateway := NewServer(ServerOptions{Store: store, Logger: quiet})
	gateway.UseAuditor(auditor)

	peers := httptest.NewUnstartedServer(nil)
	peers.Config.ErrorLog = slog.NewLogLogger(quiet.Handler(), slog.LevelDebug)
	config, err := PeerTLS(testSigningKey)
	if err != nil {
		t.Fatal(err)
	}
	directory := gateway.UseDirectory(DirectoryOptions{
		Store: store, Address: peers.Listener.Addr().String(), TLS: config, Logger: quiet,
	})
	peers.Config.Handler = directory.PeerHandler()
	peers.TLS = config.Clone()
	peers.Listener = PeerListener(peers.Listener)
	peers.StartTLS()

	proxy := NewProxy(ProxyOptions{Store: store, Registry: gateway.Registry(), Auditor: auditor})
	manager := auth.NewManager("test-secret", time.Hour)
	router := gin.New()
	router.GET("/agent/v1/tunnel", gateway.HandleAgent)
	router.Any("/api/v1/clusters/:id/proxy/*path", auth.RequireAuth(manager), proxy.Handle)

	r := &testReplica{
		harness: &harness{
			t: t, server: httptest.NewServer(router), store: store.tunnelStore,
			gateway: gateway, jwt: manager, audit: auditor, proxy: proxy,
		},
		directory: directory, peers: peers,
	}
	t.Cleanup(r.stop)
	r.sync()
	return r
}

func (r *testReplica) stop() {
	for _, tunnel := range r.gateway.registry.Snapshot() {
		tunnel.Close()
	}
	r.directory.mu.Lock()
	for _, link := range r.directory.links {
		go link.Close()
	}
	r.directory.mu.Unlock()
	r.peers.CloseClientConnections()
	r.peers.Listener.Close()
	r.server.CloseClientConnections()
}

func (r *testReplica) sync() { _ = r.directory.Sync(context.Background()) }

func (r *testReplica) verbs() []string {
	var out []string
	for _, event := range r.audit.events() {
		out = append(out, event.Verb)
	}
	return out
}

func count(list []string, want string) int {
	n := 0
	for _, item := range list {
		if item == want {
			n++
		}
	}
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}

// twoReplicas has one cluster, whose agent the caller attaches, and an admin.
func twoReplicas(t *testing.T) (*sharedStore, *testReplica, *testReplica, *db.User) {
	t.Helper()
	store := newSharedStore()
	a, b := newTestReplica(t, store), newTestReplica(t, store)
	a.addCluster(1, "edge", "tok")
	return store, a, b, a.addUser(7, "ada", db.SystemRoleAdmin)
}

func (r *testReplica) call(method, path string, user *db.User, body string) (int, []byte) {
	r.t.Helper()
	req, _ := http.NewRequest(method, r.server.URL+"/api/v1/clusters/1/proxy"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+r.token(user))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func TestACallReachesAnAgentAttachedToAnotherReplica(t *testing.T) {
	_, a, b, ada := twoReplicas(t)
	big := bytes.Repeat([]byte("x"), 13<<20)
	agent, err := a.dialAgent("tok", func(req Request) Response {
		if strings.Contains(req.Path, "/secrets") {
			return Response{Status: http.StatusOK, Body: big}
		}
		return Response{Status: http.StatusOK, Body: append([]byte("echo "), req.Body...)}
	})
	if err != nil {
		t.Fatal(err)
	}

	if !func() bool { b.sync(); return b.gateway.registry.Connected(1) }() {
		t.Fatal("the other replica does not count the cluster as connected")
	}
	if status, body := b.call(http.MethodPost, "/api/v1/namespaces/x/configmaps", ada, `{"a":1}`); status != 200 || string(body) != `echo {"a":1}` {
		t.Fatalf("answer = %d %q", status, body)
	}
	// Whole, and without ending the link the next call uses.
	if status, body := b.call(http.MethodGet, "/api/v1/secrets", ada, ""); status != 200 || !bytes.Equal(body, big) {
		t.Fatalf("large answer = %d, %d bytes", status, len(body))
	}
	if status, _ := b.call(http.MethodGet, "/api/v1/namespaces", ada, ""); status != 200 {
		t.Fatalf("after the large answer = %d", status)
	}
	if got := agent.requests()[0].Header["Impersonate-User"]; len(got) != 1 || got[0] != ImpersonationUser(ada) {
		t.Fatalf("impersonated user = %v", got)
	}
	// Once, where the caller was: the replica that only carried it says nothing.
	if count(b.verbs(), "create") != 1 || count(a.verbs(), "create") != 0 {
		t.Fatalf("audit: carried by %v, taken by %v", a.verbs(), b.verbs())
	}
}

func TestAStreamCrossesReplicasAndEndsOnBothSides(t *testing.T) {
	_, a, b, ada := twoReplicas(t)
	agent, err := a.dialStreamingAgent("tok", nil, func(agent *fakeAgent, id string, open StreamOpen) {
		if strings.Contains(open.Path, "forbidden") {
			_ = agent.send(Message{Type: MessageStreamStart, ID: id, StreamStart: &StreamStart{Status: 403, Error: "no pods for you"}})
			return
		}
		_ = agent.send(Message{Type: MessageStreamStart, ID: id, StreamStart: &StreamStart{Status: 200}})
		_ = agent.send(Message{Type: MessageStreamData, ID: id, StreamData: &StreamData{Data: []byte("one\n")}})
		if strings.Contains(open.Path, "ends") {
			_ = agent.send(Message{Type: MessageStreamData, ID: id, StreamData: &StreamData{Data: []byte("two\n")}})
			_ = agent.send(Message{Type: MessageStreamClose, ID: id, StreamClose: &StreamClose{}})
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	if status, body := b.call(http.MethodGet, "/api/v1/namespaces/ends/pods?watch=1", ada, ""); status != 200 || string(body) != "one\ntwo\n" {
		t.Fatalf("watch = %d %q", status, body)
	}
	if status, _ := b.call(http.MethodGet, "/api/v1/namespaces/forbidden/pods?watch=1", ada, ""); status != 403 {
		t.Fatalf("a refused watch = %d, want the cluster's 403", status)
	}

	ctx, leave := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, b.server.URL+"/api/v1/clusters/1/proxy/api/v1/pods?watch=1", nil)
	req.Header.Set("Authorization", "Bearer "+b.token(ada))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	before := agent.closes()
	leave()
	eventually(t, "the agent hears that the watcher left", func() bool { return agent.closes() > before })
	eventually(t, "nothing stays open on the agent's tunnel", func() bool {
		tunnel, _ := a.gateway.registry.Get(1)
		return !tunnel.busy()
	})
}

func (a *fakeAgent) closes() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closedStreams
}

// An upload through another replica is slowed to the agent's pace. Buffered at
// the speed of the network between replicas, it would outgrow any bound.
func TestAnUploadAcrossReplicasWaitsForTheAgent(t *testing.T) {
	_, a, b, _ := twoReplicas(t)
	const chunks, size = 1600, 32 << 10 // 50 MiB, past streamBufferBytes
	gate := make(chan struct{})
	agent, err := a.dialStreamingAgent("tok", nil, func(agent *fakeAgent, id string, _ StreamOpen) {
		_ = agent.send(Message{Type: MessageStreamStart, ID: id, StreamStart: &StreamStart{Status: 101}})
	})
	if err != nil {
		t.Fatal(err)
	}
	// The agent reads nothing while this is held.
	agent.mu.Lock()
	go func() { <-gate; agent.mu.Unlock() }()
	time.AfterFunc(time.Second, func() { close(gate) })

	link, err := b.gateway.registry.Find(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan *Stream, 1)
	go func() {
		stream, _, err := link.OpenStream(context.Background(), &StreamOpen{Method: "GET", Path: "/exec", Upgrade: true})
		if err != nil {
			t.Errorf("open: %v", err)
		}
		opened <- stream
	}()
	stream := <-opened
	if stream == nil {
		return
	}
	for i := range chunks {
		if err := stream.Send(StreamData{Data: make([]byte, size), Binary: true}); err != nil {
			t.Fatalf("chunk %d: %v (%v)", i, err, stream.Err())
		}
	}
	eventually(t, "every chunk arrives", func() bool { return len(agent.streamReceived()) == chunks })
}

func TestAStreamLeftWhileItOpensIsNotLeftOnTheCluster(t *testing.T) {
	_, a, b, _ := twoReplicas(t)
	answer := make(chan struct{})
	agent, err := a.dialStreamingAgent("tok", nil, func(agent *fakeAgent, id string, _ StreamOpen) {
		<-answer
		_ = agent.send(Message{Type: MessageStreamStart, ID: id, StreamStart: &StreamStart{Status: 200}})
	})
	if err != nil {
		t.Fatal(err)
	}
	link, err := b.gateway.registry.Find(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, leave := context.WithCancel(context.Background())
	left := make(chan struct{})
	go func() {
		defer close(left)
		_, _, _ = link.OpenStream(ctx, &StreamOpen{Method: "GET", Path: "/watch"})
	}()
	eventually(t, "the agent is asked", func() bool { return len(agent.streamOpens()) == 1 })
	leave()
	<-left
	eventually(t, "the agent is told to stop", func() bool { return agent.closes() == 1 })
	close(answer)
	tunnel, _ := a.gateway.registry.Get(1)
	eventually(t, "nothing stays open", func() bool { return !tunnel.busy() })
}

// The agent leaves one replica and comes back to the other. A caller in between
// waits, for a write too, and the cluster sees the call once.
func TestACallerWaitsForAnAgentThatIsMoving(t *testing.T) {
	_, a, b, ada := twoReplicas(t)
	first, err := a.dialAgent("tok", func(Request) Response { return Response{Status: 200} })
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := b.call(http.MethodGet, "/api/v1/namespaces", ada, ""); status != 200 {
		t.Fatalf("before = %d", status)
	}
	first.close()
	eventually(t, "the first replica lets go", func() bool { return !a.gateway.registry.Connected(1) })

	second := make(chan *fakeAgent, 1)
	time.AfterFunc(700*time.Millisecond, func() {
		agent, err := b.dialAgent("tok", func(Request) Response { return Response{Status: 201} })
		if err != nil {
			t.Errorf("redial: %v", err)
		}
		second <- agent
	})
	// On the replica the agent left, which has to follow it to the other.
	if status, body := a.call(http.MethodPost, "/api/v1/namespaces", ada, "{}"); status != 201 {
		t.Fatalf("during the move = %d %s", status, body)
	}
	if got := len((<-second).requests()); got != 1 {
		t.Fatalf("the cluster saw the write %d times", got)
	}
}

func TestAnAgentThatWasNeverThereIsNotWaitedFor(t *testing.T) {
	_, _, b, ada := twoReplicas(t)
	began := time.Now()
	if status, _ := b.call(http.MethodGet, "/api/v1/namespaces", ada, ""); status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", status)
	}
	if took := time.Since(began); took > time.Second {
		t.Fatalf("waited %s for nothing", took)
	}
}

func TestATakeoverOnAnotherReplicaIsOneDisplacement(t *testing.T) {
	store, a, b, _ := twoReplicas(t)
	old, err := a.dialAgent("tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.dialAgent("tok", nil); err != nil {
		t.Fatal(err)
	}
	a.sync()
	<-old.done
	if _, held := a.gateway.registry.Get(1); held {
		t.Fatal("the first replica still holds the tunnel that lost")
	}
	time.Sleep(50 * time.Millisecond)
	if count(b.verbs(), VerbAgentDisplaced) != 1 || count(a.verbs(), VerbAgentDisconnected) != 0 {
		t.Fatalf("trail: first %v, second %v", a.verbs(), b.verbs())
	}
	if states := store.recordedStates(); !states[len(states)-1].Connected {
		t.Fatal("the replica that lost the tunnel marked the cluster offline")
	}
}

func TestARotatedTokenEndsTheTunnelOnWhicheverReplicaHoldsIt(t *testing.T) {
	store, a, _, _ := twoReplicas(t)
	agent, err := a.dialAgent("tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.clusters[1].AgentToken = "new"
	store.mu.Unlock()
	if _, err := store.ReleaseAgentTunnel(context.Background(), 1, store.rows[1].TunnelID, db.AgentState{}); err != nil {
		t.Fatal(err)
	}
	a.sync()
	select {
	case <-agent.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the old token's tunnel is still up")
	}
}

func TestAClaimThatFailedIsMadeAgain(t *testing.T) {
	store, a, b, ada := twoReplicas(t)
	store.setDown(true)
	if _, err := a.dialAgent("tok", func(Request) Response { return Response{Status: 200} }); err != nil {
		t.Fatal(err)
	}
	if status, _ := a.call(http.MethodGet, "/api/v1/namespaces", ada, ""); status != 200 {
		t.Fatalf("on its own replica, without the directory = %d", status)
	}
	store.setDown(false)
	a.sync()
	if status, _ := b.call(http.MethodGet, "/api/v1/namespaces", ada, ""); status != 200 {
		t.Fatalf("on the other replica = %d", status)
	}
}

func TestOnlyAReplicaThatDoesNotAnswerIsTakenForDead(t *testing.T) {
	store, a, b, _ := twoReplicas(t)
	if _, err := a.dialAgent("tok", nil); err != nil {
		t.Fatal(err)
	}
	b.sync()
	// a stops being heard: every row of it is now a minute old, b's is not.
	store.dmu.Lock()
	stale := store.replicas[a.directory.self.ID]
	stale.SeenAt = stale.SeenAt.Add(-time.Minute)
	store.replicas[stale.ID] = stale
	store.dmu.Unlock()

	b.directory.reap(context.Background(), replicaSilence)
	if !b.gateway.registry.Connected(1) {
		t.Fatal("judged before this replica had itself been heard for the whole window")
	}
	b.directory.beatingSince = time.Now().Add(-time.Hour)
	b.directory.reap(context.Background(), replicaSilence)
	b.sync()
	if !b.gateway.registry.Connected(1) {
		t.Fatal("a replica that still answers was taken for dead")
	}

	a.peers.Listener.Close()
	b.directory.reap(context.Background(), replicaSilence)
	b.sync()
	if b.gateway.registry.Connected(1) {
		t.Fatal("the dead replica's cluster still counts as connected")
	}
	if count(b.verbs(), VerbAgentDisconnected) != 1 {
		t.Fatalf("trail = %v", b.verbs())
	}
}

func TestThePeerListenerAnswersReplicasOnly(t *testing.T) {
	_, a, b, _ := twoReplicas(t)
	get := func(config *tls.Config) (int, error) {
		client := http.Client{Transport: &http.Transport{TLSClientConfig: config, DisableKeepAlives: true}, Timeout: 5 * time.Second}
		req, _ := http.NewRequest(http.MethodGet, a.peers.URL+peerPingPath, nil)
		req.Header.Set(peerProtocolHeader, peerProtocol)
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, nil
	}
	if status, err := get(b.directory.tls); err != nil || status != http.StatusNoContent {
		t.Fatalf("a replica: %d, %v", status, err)
	}
	if _, err := get(&tls.Config{InsecureSkipVerify: true}); err == nil {
		t.Fatal("a caller with no certificate was answered")
	}
	other, err := PeerTLS(strings.Repeat("another install's key ", 3))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := get(other); !errors.Is(err, errNotAPeer) {
		t.Fatalf("a replica trusted another install: %v", err)
	}
	lax := other.Clone()
	lax.VerifyConnection = nil
	if _, err := get(lax); err == nil {
		t.Fatal("another install's replica was answered")
	}
	if _, err := PeerTLS("short"); err == nil {
		t.Fatal("a guessable signing key was accepted")
	}
}

func TestOpenSessionsAreCountedOnEveryReplica(t *testing.T) {
	_, a, b, ada := twoReplicas(t)
	defer a.proxy.BeginSession(ada.ID, 1)()
	defer b.proxy.BeginSession(ada.ID, 1)()
	defer b.proxy.BeginSession(ada.ID+1, 1)()

	if open, complete := a.proxy.OpenSessions(t.Context(), ada.ID); !complete || open[1] != 2 {
		t.Fatalf("open = %v, complete = %v; want two on cluster 1", open, complete)
	}
	b.peers.CloseClientConnections()
	b.peers.Listener.Close()
	if open, complete := a.proxy.OpenSessions(t.Context(), ada.ID); complete || open[1] != 1 {
		t.Fatalf("with a replica out of reach: open = %v, complete = %v", open, complete)
	}
}

// A container that crashed is started again in the same pod, at the same address.
// It must not vouch for the one it replaces.
func TestARestartedReplicaDoesNotAnswerForItsPredecessor(t *testing.T) {
	store, a, b, _ := twoReplicas(t)
	old := db.Replica{ID: "before-the-crash", Address: b.directory.self.Address}
	if err := store.BeatReplica(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	if !a.directory.pingPeer(t.Context(), b.directory.self) {
		t.Fatal("the running replica did not answer")
	}
	if a.directory.pingPeer(t.Context(), old) {
		t.Fatal("the replica's address answered for the process that is gone")
	}
	if _, err := a.directory.askOpenSessions(t.Context(), old, 7); err == nil {
		t.Fatal("its sessions would be counted twice")
	}
}
