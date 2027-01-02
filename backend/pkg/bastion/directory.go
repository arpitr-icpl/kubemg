package bastion

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"golang.org/x/sync/singleflight"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

/*
 * The directory: which replica holds which cluster's agent, as this one sees it.
 *
 * The truth is two tables (db/agent_tunnels.go). Every replica writes its own
 * part, reads the whole every couple of seconds, and answers from what it last
 * read; a caller who finds it out of date has it read again. With the database
 * unreachable the last reading stays in use, and the tunnels held here need none.
 *
 * It exists only where a peer address is configured. Without one the registry is
 * all there is, as it always was.
 */

const (
	// directoryInterval is how often a replica renews its row and reads the rest.
	directoryInterval = 2 * time.Second
	// directoryTimeout bounds each of those statements.
	directoryTimeout = 5 * time.Second
	// replicaSilence is how long a replica may fail to renew its row before the
	// others ask it whether it is there, and take its clusters for disconnected
	// if it does not answer.
	replicaSilence = 30 * time.Second
	// reapInterval is how often silent replicas are looked for.
	reapInterval = 5 * time.Second

	// An agent told to go away, or whose replica died, redials within a second or
	// two, or a few more if it first reaches a replica that is going away as
	// well. A caller is held for findWait rather than failed, as long as the
	// agent left no more than findRecent ago. Nothing was sent, so waiting is as
	// safe for a write as for a read.
	findWait   = 10 * time.Second
	findRecent = 15 * time.Second
	findPoll   = 250 * time.Millisecond

	// peerDownFor is how long a replica that could not be reached is left alone.
	peerDownFor = 3 * time.Second
	// linkIdle closes a link nobody has used for that long.
	linkIdle = 10 * time.Minute
)

// DirectoryStore is the persistence behind the directory.
type DirectoryStore interface {
	ClusterByID(ctx context.Context, id uint) (*db.Cluster, error)
	BeatReplica(ctx context.Context, replica db.Replica) error
	OtherReplicas(ctx context.Context, id string) ([]db.Replica, error)
	SilentReplicas(ctx context.Context, silence time.Duration) ([]db.Replica, error)
	ForgetReplica(ctx context.Context, id string) error
	AgentTunnels(ctx context.Context) ([]db.TunnelLocation, error)
	ClaimAgentTunnel(ctx context.Context, claim db.TunnelClaim) (*db.AgentTunnel, error)
	ReleaseAgentTunnel(ctx context.Context, clusterID uint, tunnelID string, state db.AgentState) (bool, error)
	MarkAgentTunnelsLeaving(ctx context.Context, replicaID string) error
}

// Directory finds the clusters whose agents are attached to other replicas.
type Directory struct {
	store         DirectoryStore
	registry      *Registry
	server        *Server
	self          db.Replica
	tls           *tls.Config
	client        *http.Client
	logger        *slog.Logger
	responseLimit int

	dials singleflight.Group

	// sessions are the ones open through this replica's own proxy, for the others
	// to ask about. Nil until the proxy exists.
	sessions atomic.Pointer[openSessions]

	// leaving is set once this replica has been told to stop: it is not ready, and
	// callers are going elsewhere. closing follows, when they have had time to:
	// agents are turned away and the tunnels are closed. gone stops the loop.
	leaving, closing, gone atomic.Bool

	// reading is held while the tables are read, so callers who all found the
	// directory out of date share one query.
	reading sync.Mutex

	mu     sync.Mutex
	rows   map[uint]db.TunnelLocation
	readAt time.Time
	links  map[uint]*peerLink
	// down is when each unreachable replica may be tried again.
	down map[string]time.Time
	// beatingSince is when this replica's own unbroken run of heartbeats began.
	beatingSince time.Time
}

type peerLink struct {
	*Tunnel
	usedAt time.Time
}

// DirectoryOptions wires the directory of a server that runs beside others.
type DirectoryOptions struct {
	Store DirectoryStore
	// Address is where the other replicas reach this one's peer listener.
	Address string
	Version string
	// TLS is PeerTLS of the install's signing key.
	TLS    *tls.Config
	Logger *slog.Logger
}

// UseDirectory makes this server one of several. Call it before the router
// serves anything; Run then keeps the directory current.
func (s *Server) UseDirectory(opts DirectoryOptions) *Directory {
	logger := opts.Logger
	if logger == nil {
		logger = s.logger
	}
	d := &Directory{
		store:    opts.Store,
		registry: s.registry,
		server:   s,
		self:     db.Replica{ID: uuid.NewString(), Address: opts.Address, Version: opts.Version},
		tls:      opts.TLS,
		client: &http.Client{Transport: &http.Transport{
			DialContext: dialPeer, TLSClientConfig: opts.TLS, DisableKeepAlives: true,
		}},
		logger:        logger,
		responseLimit: s.limitOrDefault(),
		rows:          map[uint]db.TunnelLocation{},
		links:         map[uint]*peerLink{},
		down:          map[string]time.Time{},
	}
	s.directory = d
	s.registry.directory = d
	return d
}

// Run keeps this replica's part of the directory current until ctx is done.
func (d *Directory) Run(ctx context.Context) {
	go d.reapUntil(ctx)
	ticker := time.NewTicker(directoryInterval)
	defer ticker.Stop()
	failing := false
	for {
		err := d.Sync(ctx)
		if err != nil && ctx.Err() == nil && !failing {
			d.logger.Error("the tunnel directory is out of reach; using the last reading",
				slog.String("error", err.Error()))
		}
		if err == nil && failing {
			d.logger.Info("the tunnel directory is back")
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Fresh reports whether the directory has been read lately, which is when this
// replica can be sent callers.
func (d *Directory) Fresh() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.leaving.Load() && !d.readAt.IsZero() && time.Since(d.readAt) < replicaSilence
}

// Sync is one pass: renew this replica's row, read the directory, and bring what
// is held here and what it says into line.
func (d *Directory) Sync(ctx context.Context) error {
	if d.gone.Load() {
		return nil
	}
	beat, cancel := context.WithTimeout(ctx, directoryTimeout)
	err := d.store.BeatReplica(beat, d.self)
	cancel()
	d.mu.Lock()
	switch {
	case err != nil:
		d.beatingSince = time.Time{}
	case d.beatingSince.IsZero():
		d.beatingSince = time.Now()
	}
	d.mu.Unlock()
	if err != nil {
		return err
	}
	if err := d.read(ctx, 0); err != nil {
		return err
	}

	// The registry is looked at after the directory was read: a tunnel that came
	// up in between is then seen here without its row, and claiming it twice is
	// harmless. The other way round its row would look like one left behind.
	held := map[uint]string{}
	for _, tunnel := range d.registry.Snapshot() {
		held[tunnel.ClusterID] = tunnel.id
		row, ok := d.row(tunnel.ClusterID)
		if ok && row.ReleasedAt == nil && row.TunnelID == tunnel.id {
			continue
		}
		d.reclaim(ctx, tunnel)
	}
	for _, row := range d.snapshot() {
		if row.ReplicaID == d.self.ID && row.ReleasedAt == nil && held[row.ClusterID] != row.TunnelID {
			d.releaseRow(ctx, row, "the in-cluster agent disconnected", "")
		}
	}
	d.dropLinks()
	return nil
}

// Stopping. How long the calls on a tunnel may take to finish before it is
// closed, and how long the directory may take to hear that it was.
const (
	leaveCalls   = 3 * time.Second
	leaveRelease = 3 * time.Second
)

// errReplicaStopping closes a tunnel because this process is going away.
var errReplicaStopping = errors.New("this KubeMG replica is stopping")

// stoppingReason is what the agent logs. It is a clean close, which is what makes
// an agent dial again within a second or so instead of backing off.
const stoppingReason = "this KubeMG replica is stopping: dial again"

// Leave hands this replica's clusters over to the others before it stops.
//
// It stops being ready at once and then changes nothing for settle, the time a
// Service or a load balancer needs to notice: an agent told to dial again before
// that could be sent straight back here. Then every tunnel takes no new calls,
// finishes the ones it has, and is closed. A caller who comes for the cluster
// meanwhile, here or on another replica, is held until its agent is back.
//
// Sessions and followed logs end with the tunnel. They cannot be moved.
func (d *Directory) Leave(ctx context.Context, settle time.Duration) {
	d.leaving.Store(true)
	d.logger.Info("stopping: no longer ready", slog.Duration("settling_for", settle))
	select {
	case <-ctx.Done():
	case <-time.After(settle):
	}
	d.closing.Store(true)

	tunnels := d.registry.Snapshot()
	d.logger.Info("handing agents over to the other replicas", slog.Int("agents", len(tunnels)))
	mark, cancel := context.WithTimeout(ctx, leaveRelease)
	if err := d.store.MarkAgentTunnelsLeaving(mark, d.self.ID); err != nil {
		// Only the trail is the worse for it: a move may read as a takeover.
		d.logger.Warn("could not announce the move", slog.String("error", err.Error()))
	}
	cancel()

	var closing sync.WaitGroup
	for _, tunnel := range tunnels {
		closing.Add(1)
		go func() {
			defer closing.Done()
			tunnel.leave(leaveCalls)
		}()
	}
	closing.Wait()

	// Each tunnel's own goroutine releases it. An agent that slipped in before
	// closing was set is closed with the process, and the others notice.
	for deadline := time.Now().Add(leaveRelease); d.server.serving.Load() > 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
}

// Gone takes this replica out of the directory, as the last thing it does there.
func (d *Directory) Gone(ctx context.Context) {
	d.gone.Store(true)
	ctx, cancel := context.WithTimeout(ctx, leaveRelease)
	defer cancel()
	if err := d.store.ForgetReplica(ctx, d.self.ID); err != nil {
		d.logger.Warn("could not leave the directory; the other replicas will find out",
			slog.String("error", err.Error()))
	}
}

// leave refuses new calls, waits for the ones under way, and closes the tunnel
// so that the agent dials again at once.
func (t *Tunnel) leave(wait time.Duration) {
	t.mu.Lock()
	t.leaving = true
	t.mu.Unlock()
	for deadline := time.Now().Add(wait); time.Now().Before(deadline) && !t.isClosed(); {
		t.mu.Lock()
		left := len(t.pending)
		t.mu.Unlock()
		if left == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = t.conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseGoingAway, stoppingReason), time.Now().Add(time.Second))
	t.closeWith(errReplicaStopping)
}

// reclaim tells the directory again about a tunnel it does not list, and closes
// one that has no claim to the cluster any more.
func (d *Directory) reclaim(ctx context.Context, tunnel *Tunnel) {
	err := d.claim(ctx, tunnel)
	switch {
	case err == nil:
	case errors.Is(err, db.ErrTunnelSuperseded):
		if d.registry.Remove(tunnel) {
			d.logger.Info("closing an agent tunnel: a newer one is attached to another replica",
				slog.String("cluster", tunnel.ClusterName))
		}
		tunnel.Close()
	case errors.Is(err, db.ErrNotFound):
		d.logger.Warn("closing an agent tunnel whose registration token was retired",
			slog.String("cluster", tunnel.ClusterName))
		d.server.retire(tunnel)
	default:
		d.logger.Error("could not record an agent tunnel in the directory",
			slog.String("cluster", tunnel.ClusterName), slog.String("error", err.Error()))
	}
}

// claim records a tunnel held here, and the displacement of whichever live one it
// replaced.
func (d *Directory) claim(ctx context.Context, tunnel *Tunnel) error {
	ctx, cancel := context.WithTimeout(ctx, directoryTimeout)
	defer cancel()
	previous, err := d.store.ClaimAgentTunnel(ctx, tunnel.claim)
	if err != nil {
		return err
	}
	if previous != nil && !previous.Leaving {
		d.server.recordDisplacement(
			&db.Cluster{ID: tunnel.ClusterID, Name: tunnel.ClusterName},
			&Tunnel{AgentVersion: previous.AgentVersion, SourceAddr: previous.SourceAddr, ConnectedAt: previous.ClaimedAt},
			tunnel, RequestSource{Addr: tunnel.SourceAddr})
	}
	// What was just written is what this replica should answer from.
	row := db.TunnelLocation{AgentTunnel: tunnel.claim.Tunnel, Address: d.self.Address}
	row.ClaimedAt = tunnel.ConnectedAt
	d.mu.Lock()
	d.rows[tunnel.ClusterID] = row
	d.mu.Unlock()
	return nil
}

// release records that a tunnel held here has gone. It reports false when the
// cluster's agent is attached somewhere else by now, which is no disconnect.
func (d *Directory) release(tunnel *Tunnel, state db.AgentState) bool {
	ctx, cancel := context.WithTimeout(context.Background(), stateTimeout)
	defer cancel()
	released, err := d.store.ReleaseAgentTunnel(ctx, tunnel.ClusterID, tunnel.id, state)
	if err != nil {
		// The next pass finds the row with no tunnel behind it, and finishes this.
		d.logger.Error("could not release an agent tunnel",
			slog.String("cluster", tunnel.ClusterName), slog.String("error", err.Error()))
		return false
	}
	d.mu.Lock()
	if row, ok := d.rows[tunnel.ClusterID]; released && ok && row.TunnelID == tunnel.id {
		now := time.Now().UTC()
		row.ReleasedAt, row.GoneFor = &now, 0
		d.rows[tunnel.ClusterID] = row
	}
	d.mu.Unlock()
	return released
}

// releaseRow releases a tunnel nobody holds any more, recording the disconnect
// its own replica did not.
func (d *Directory) releaseRow(ctx context.Context, row db.TunnelLocation, message, failure string) {
	ctx, cancel := context.WithTimeout(ctx, directoryTimeout)
	defer cancel()
	now := time.Now().UTC()
	released, err := d.store.ReleaseAgentTunnel(ctx, row.ClusterID, row.TunnelID,
		db.AgentState{StatusMessage: message, At: now})
	if err != nil {
		d.logger.Error("could not release an agent tunnel", slog.String("error", err.Error()))
		return
	}
	if !released {
		return
	}
	cluster := &db.Cluster{ID: row.ClusterID}
	if stored, err := d.store.ClusterByID(ctx, row.ClusterID); err == nil {
		cluster = stored
	}
	var cause error
	if failure != "" {
		cause = errors.New(failure)
	}
	d.server.recordDisconnect(cluster,
		&Tunnel{AgentVersion: row.AgentVersion, SourceAddr: row.SourceAddr, ConnectedAt: row.ClaimedAt}, cause, now)
}

func (d *Directory) reapUntil(ctx context.Context) {
	ticker := time.NewTicker(reapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.reap(ctx, replicaSilence)
		}
	}
}

// reap takes the clusters of a replica that died for disconnected. Nothing else
// will: a process that was killed wrote nothing on its way out.
//
// Two things make a replica look dead that is not. After a database outage
// everybody's row is old, so nobody is judged until this replica has itself been
// heard for a full window. And a replica may have lost only its way to the
// database while its agents are still attached and its peer listener still
// carries their calls, so it is asked first.
func (d *Directory) reap(ctx context.Context, silence time.Duration) {
	d.mu.Lock()
	since := d.beatingSince
	d.mu.Unlock()
	if since.IsZero() || time.Since(since) < silence {
		return
	}
	lookup, cancel := context.WithTimeout(ctx, directoryTimeout)
	silent, err := d.store.SilentReplicas(lookup, silence)
	cancel()
	if err != nil {
		return
	}
	for _, replica := range silent {
		if replica.ID == d.self.ID || d.pingPeer(ctx, replica.Address) {
			continue
		}
		d.logger.Warn("a replica is gone; its agents are taken for disconnected until they redial",
			slog.String("address", replica.Address))
		for _, row := range d.snapshot() {
			if row.ReplicaID == replica.ID && row.ReleasedAt == nil {
				d.releaseRow(ctx, row, "the KubeMG replica holding the agent's tunnel stopped",
					"the replica holding the tunnel stopped")
			}
		}
		forget, cancel := context.WithTimeout(ctx, directoryTimeout)
		if err := d.store.ForgetReplica(forget, replica.ID); err != nil {
			d.logger.Error("could not forget a replica", slog.String("error", err.Error()))
		}
		cancel()
	}
}

// read loads the directory, unless that was done since maxAge ago. With a maxAge
// of zero only a reading that began after this call will do, so callers who were
// waiting for one another still share it.
func (d *Directory) read(ctx context.Context, maxAge time.Duration) error {
	oldest := time.Now().Add(-maxAge)
	d.reading.Lock()
	defer d.reading.Unlock()
	d.mu.Lock()
	recent := d.readAt.After(oldest)
	d.mu.Unlock()
	if recent {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, directoryTimeout)
	defer cancel()
	started := time.Now()
	rows, err := d.store.AgentTunnels(ctx)
	if err != nil {
		return err
	}
	next := make(map[uint]db.TunnelLocation, len(rows))
	for _, row := range rows {
		next[row.ClusterID] = row
	}
	d.mu.Lock()
	d.rows, d.readAt = next, started
	d.mu.Unlock()
	return nil
}

func (d *Directory) row(clusterID uint) (db.TunnelLocation, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	row, ok := d.rows[clusterID]
	if ok && row.ReleasedAt != nil {
		row.GoneFor += time.Since(d.readAt)
	}
	return row, ok
}

func (d *Directory) snapshot() []db.TunnelLocation {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]db.TunnelLocation, 0, len(d.rows))
	for _, row := range d.rows {
		out = append(out, row)
	}
	return out
}

// attached reports whether any replica holds the cluster's agent.
func (d *Directory) attached(clusterID uint) bool {
	row, ok := d.row(clusterID)
	return ok && row.ReleasedAt == nil
}

// find returns the way to a cluster, waiting a little for an agent that has just
// left. What it returns looks again by itself when its tunnel turns out to be
// closed before the call was handed over.
func (d *Directory) find(ctx context.Context, clusterID uint) (Link, error) {
	route := &route{directory: d, clusterID: clusterID, deadline: time.Now().Add(findWait)}
	if err := route.look(ctx); err != nil {
		return nil, err
	}
	return route, nil
}

// route is a Link that follows the cluster's agent to another replica as long as
// the call has not been sent.
type route struct {
	directory *Directory
	clusterID uint
	deadline  time.Time
	tunnel    *Tunnel
}

func (r *route) look(ctx context.Context) error {
	d := r.directory
	for attempt := 0; ; attempt++ {
		if tunnel, ok := d.registry.Get(r.clusterID); ok && tunnel != r.tunnel {
			r.tunnel = tunnel
			return nil
		}
		// The last reading is right nearly always, so it is tried first. The next
		// one has to be new, and from then on this is polling.
		first := attempt == 0
		switch attempt {
		case 0:
		case 1:
			_ = d.read(ctx, 0)
		default:
			_ = d.read(ctx, findPoll/2)
		}
		row, ok := d.row(r.clusterID)
		if !ok || row.ReleasedAt != nil && row.GoneFor > findRecent {
			if first {
				continue
			}
			return ErrNoTunnel
		}
		if row.ReleasedAt == nil && row.ReplicaID != d.self.ID {
			link, err := d.link(row)
			if err == nil && link != r.tunnel {
				r.tunnel = link
				return nil
			}
		}
		if first {
			continue
		}
		if time.Now().After(r.deadline) {
			return ErrNoTunnel
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(findPoll):
		}
	}
}

func (r *route) Do(ctx context.Context, req *Request) (*Response, error) {
	for {
		resp, err := r.tunnel.Do(ctx, req)
		if !notSent(err) || r.look(ctx) != nil {
			return resp, err
		}
	}
}

func (r *route) OpenStream(ctx context.Context, open *StreamOpen) (*Stream, *StreamStart, error) {
	for {
		stream, head, err := r.tunnel.OpenStream(ctx, open)
		if !notSent(err) || r.look(ctx) != nil {
			return stream, head, err
		}
	}
}

// link returns the open link for a directory row, opening it on first use.
func (d *Directory) link(row db.TunnelLocation) (*Tunnel, error) {
	d.mu.Lock()
	if link, ok := d.links[row.ClusterID]; ok && link.id == row.TunnelID && !link.isClosed() {
		link.usedAt = time.Now()
		d.mu.Unlock()
		return link.Tunnel, nil
	}
	down := time.Now().Before(d.down[row.Address])
	d.mu.Unlock()
	if row.Address == "" || down {
		return nil, ErrNoTunnel
	}

	opened, err, _ := d.dials.Do(strconv.FormatUint(uint64(row.ClusterID), 10)+"/"+row.TunnelID, func() (any, error) {
		link, err := d.openLink(row.Address, row.ClusterID, row.TunnelID)
		d.mu.Lock()
		defer d.mu.Unlock()
		if err != nil {
			if !errors.Is(err, ErrNoTunnel) {
				d.down[row.Address] = time.Now().Add(peerDownFor)
				d.logger.Warn("could not reach another replica", slog.String("error", err.Error()))
			}
			return nil, err
		}
		delete(d.down, row.Address)
		if old, ok := d.links[row.ClusterID]; ok {
			// One still carrying a session is left to it: the tunnel behind it is
			// on its way out, and the link ends with that.
			if !old.busy() {
				go old.Close()
			}
		}
		d.links[row.ClusterID] = &peerLink{Tunnel: link, usedAt: time.Now()}
		return link, nil
	})
	if err != nil {
		return nil, err
	}
	return opened.(*Tunnel), nil
}

// dropLinks closes the links whose tunnel the directory no longer lists, and the
// ones nobody uses.
func (d *Directory) dropLinks() {
	var stale []*Tunnel
	d.mu.Lock()
	for id, link := range d.links {
		row, ok := d.rows[id]
		current := ok && row.ReleasedAt == nil && row.TunnelID == link.id
		if current && !link.isClosed() && (time.Since(link.usedAt) < linkIdle || link.busy()) {
			continue
		}
		// A session still open on a tunnel that is being replaced ends with the
		// tunnel, not with the directory's opinion of it.
		if !current && !link.isClosed() && link.busy() {
			continue
		}
		stale = append(stale, link.Tunnel)
		delete(d.links, id)
	}
	for address, until := range d.down {
		if time.Now().After(until) {
			delete(d.down, address)
		}
	}
	d.mu.Unlock()
	for _, link := range stale {
		link.Close()
	}
}

func (t *Tunnel) isClosed() bool {
	select {
	case <-t.closed:
		return true
	default:
		return false
	}
}

// busy reports whether any call or stream is on the tunnel.
func (t *Tunnel) busy() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pending) > 0 || len(t.streams) > 0
}
