package bastion

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

/*
 * The peer listener: where replicas reach each other.
 *
 * A peer may send any call, as anyone, to any cluster whose agent is attached
 * here: the replica that took the call has already decided it is allowed, and
 * audited it. So who counts as a peer is the whole of this port's security.
 *
 * Both sides authenticate with a key derived from the install's signing key, and
 * accept that key and nothing else. Whoever holds the signing key can already
 * sign themselves an administrator's session; deriving the peer key from it
 * means there is no second secret to store, leak or rotate. Nothing about a
 * certificate authority, a name or a date is checked, because none of them is
 * what makes a peer.
 */

const (
	// peerProtocol is the version of the peer link. A replica that speaks another
	// one is treated as unreachable, which is what a rolling update across such a
	// change looks like. Adding a field to a frame does not change it.
	peerProtocol       = "1"
	peerProtocolHeader = "Kubemg-Peer-Protocol"
	// peerReplicaHeader names the replica a question is for. A container that
	// crashed comes back at the same address as another replica.
	peerReplicaHeader = "Kubemg-Peer-Replica"

	peerPingPath     = "/peer/v1/ping"
	peerTunnelPath   = "/peer/v1/tunnels/"
	peerSessionsPath = "/peer/v1/sessions/"

	// peerDialTimeout is short because a replica that is gone often answers
	// nothing at all, and a caller is waiting.
	peerDialTimeout = 2 * time.Second

	// peerSocketBuffer bounds what the kernel holds of a link in each direction.
	// A ping waits behind it, so it has to drain well inside peerReadTimeout even
	// at the speed of a slow agent.
	peerSocketBuffer = 256 << 10

	// MinPeerKeyLength is the shortest signing key a peer key is derived from.
	// The peer certificate is shown to anyone who connects to the port, and a
	// short, guessable key could be searched for offline from it.
	MinPeerKeyLength = 32
)

var errNotAPeer = errors.New("the other side is not a replica of this install: its signing key differs")

// PeerTLS derives the TLS settings replicas use between themselves.
func PeerTLS(signingKey string) (*tls.Config, error) {
	if len(signingKey) < MinPeerKeyLength {
		return nil, fmt.Errorf("the signing key is shorter than %d characters, too short to run several replicas with; "+
			"unset JWT_SECRET to have one generated, or set a longer one (openssl rand -base64 48)", MinPeerKeyLength)
	}
	seed, err := hkdf.Key(sha256.New, []byte(signingKey), nil, "kubemg replica-to-replica identity v1", ed25519.SeedSize)
	if err != nil {
		return nil, fmt.Errorf("derive the peer key: %w", err)
	}
	key := ed25519.NewKeyFromSeed(seed)
	public := key.Public().(ed25519.PublicKey)

	now := time.Now()
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "kubemg-replica"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(10, 0, 0),
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, public, key)
	if err != nil {
		return nil, fmt.Errorf("create the peer certificate: %w", err)
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		ClientAuth:   tls.RequireAnyClientCert,
		// The usual chain and host name checks are replaced, not dropped: both
		// sides hold one key, and VerifyConnection accepts that key only. The
		// handshake proves the other side has the private half.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errNotAPeer
			}
			theirs, ok := state.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
			if !ok || !bytes.Equal(theirs, public) {
				return errNotAPeer
			}
			return nil
		},
	}, nil
}

// PeerListener bounds the socket buffers of what it accepts; see
// peerSocketBuffer.
func PeerListener(inner net.Listener) net.Listener { return peerListener{inner} }

type peerListener struct{ net.Listener }

func (l peerListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if tcp, ok := conn.(*net.TCPConn); ok && err == nil {
		_ = tcp.SetReadBuffer(peerSocketBuffer)
	}
	return conn, err
}

// PeerHandler is what the peer listener serves, and nothing else is served on it.
func (d *Directory) PeerHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+peerPingPath, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET "+peerTunnelPath+"{cluster}/{tunnel}", d.acceptLink)
	mux.HandleFunc("GET "+peerSessionsPath+"{user}", d.answerOpenSessions)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(peerProtocolHeader) != peerProtocol {
			http.Error(w, "this replica speaks peer protocol "+peerProtocol, http.StatusUpgradeRequired)
			return
		}
		if asked := r.Header.Get(peerReplicaHeader); asked != "" && asked != d.self.ID {
			http.Error(w, "that replica is gone; another one is at its address", http.StatusGone)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// acceptLink opens a peer link onto a tunnel held here. The caller names the
// connection and not only the cluster, so a link never outlives what the
// directory said when it was opened.
func (d *Directory) acceptLink(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(r.PathValue("cluster"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	tunnel, ok := d.registry.Get(uint(id))
	if !ok || tunnel.id != r.PathValue("tunnel") {
		http.NotFound(w, r)
		return
	}
	upgrader := websocket.Upgrader{
		HandshakeTimeout: peerDialTimeout, ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	d.logger.Info("another replica is reaching a cluster through this one",
		"cluster", tunnel.ClusterName, "peer", r.RemoteAddr)
	serveRelay(conn, tunnel)
}

// dialPeer opens a raw connection to another replica, with bounded buffers.
func dialPeer(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: peerDialTimeout}).DialContext(ctx, network, address)
	if tcp, ok := conn.(*net.TCPConn); ok && err == nil {
		_ = tcp.SetWriteBuffer(peerSocketBuffer)
	}
	return conn, err
}

// openLink opens a link to the replica that holds a tunnel.
func (d *Directory) openLink(address string, clusterID uint, tunnelID string) (*Tunnel, error) {
	dialer := websocket.Dialer{
		NetDialContext:   dialPeer,
		TLSClientConfig:  d.tls,
		HandshakeTimeout: peerDialTimeout,
		ReadBufferSize:   32 << 10, WriteBufferSize: 32 << 10,
	}
	target := "wss://" + address + peerTunnelPath + strconv.FormatUint(uint64(clusterID), 10) + "/" + tunnelID
	conn, resp, err := dialer.Dial(target, http.Header{peerProtocolHeader: {peerProtocol}})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil, ErrNoTunnel
		}
		return nil, fmt.Errorf("reach the replica at %s: %w", address, err)
	}
	link := newTunnelLimited(conn, clusterID, "", Hello{Capabilities: supportedCapabilities}, d.responseLimit)
	link.id = tunnelID
	link.peer = true
	link.heartbeat, link.readTimeout = peerHeartbeat, peerReadTimeout
	go link.writeLoop()
	go func() { _ = link.serve() }()
	return link, nil
}

// answerOpenSessions tells a peer how many sessions a person has open here.
func (d *Directory) answerOpenSessions(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(r.PathValue("user"), 10, 64)
	sessions := d.sessions.Load()
	if err != nil || sessions == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sessions.of(uint(id)))
}

// addOpenSessions adds what the other replicas carry for a person to open, and
// reports whether all of them answered.
func (d *Directory) addOpenSessions(ctx context.Context, userID uint, open map[uint]int) bool {
	lookup, cancel := context.WithTimeout(ctx, directoryTimeout)
	defer cancel()
	others, err := d.store.OtherReplicas(lookup, d.self.ID)
	if err != nil {
		return false
	}
	answers := make(chan map[uint]int, len(others))
	for _, other := range others {
		go func() {
			theirs, err := d.askOpenSessions(ctx, other, userID)
			if err != nil {
				d.logger.Warn("could not ask a replica for its open sessions", "error", err.Error())
				theirs = nil
			}
			answers <- theirs
		}()
	}
	complete := true
	for range others {
		theirs := <-answers
		complete = complete && theirs != nil
		for clusterID, count := range theirs {
			open[clusterID] += count
		}
	}
	return complete
}

func (d *Directory) askOpenSessions(ctx context.Context, replica db.Replica, userID uint) (map[uint]int, error) {
	ctx, cancel := context.WithTimeout(ctx, peerDialTimeout)
	defer cancel()
	resp, err := d.askPeer(ctx, replica, peerSessionsPath+strconv.FormatUint(uint64(userID), 10))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the replica at %s answered %s", replica.Address, resp.Status)
	}
	out := map[uint]int{}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *Directory) askPeer(ctx context.Context, replica db.Replica, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+replica.Address+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(peerProtocolHeader, peerProtocol)
	req.Header.Set(peerReplicaHeader, replica.ID)
	return d.client.Do(req)
}

// pingPeer reports whether a replica still answers on its peer listener.
func (d *Directory) pingPeer(ctx context.Context, replica db.Replica) bool {
	ctx, cancel := context.WithTimeout(ctx, peerDialTimeout)
	defer cancel()
	resp, err := d.askPeer(ctx, replica, peerPingPath)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode != http.StatusGone
}
