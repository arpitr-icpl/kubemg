package bastion

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

/*
 * The relay: answering another replica's calls with a tunnel held here.
 *
 * A peer link speaks the tunnel's own protocol. The replica that took the call
 * holds an ordinary *Tunnel whose far end, instead of an agent, is this: every
 * request and stream it opens is replayed on the agent's real tunnel and the
 * answer sent back. So the proxy, the shell, the guardrails and the recorder do
 * not know which of the two they are talking to, and a call is authorised and
 * audited once, where it came in.
 *
 * What differs from an agent is the speed of the two sides. The replicas share a
 * fast network and the agent may sit behind a slow one, so what comes from the
 * peer is never buffered here: the link is read only as fast as the agent's
 * tunnel takes the frames, and the caller is slowed down as it would be if it
 * had reached this replica. Link and tunnel are one to one, so nobody else waits.
 */

// relayBulkQueue is how many response parts may wait on a peer link. At 256 KiB
// each, a slow reader costs a few megabytes rather than the hundreds that
// outboundQueue of them would.
const relayBulkQueue = 8

// relayGrace is added to proxyTimeout for a relayed call, so the replica that
// took it is the one whose deadline is reported.
const relayGrace = 5 * time.Second

// Peer links notice a lost replica sooner than a tunnel notices a lost agent:
// the two ends share a network, and callers are waiting.
const (
	peerHeartbeat   = 5 * time.Second
	peerReadTimeout = 20 * time.Second
)

// relay is the answering end of one peer link.
type relay struct {
	link  *Tunnel
	agent *Tunnel

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	streams map[string]*relayedStream
}

// relayedStream is a stream opened for the peer. agent is nil until the cluster
// has answered the open; end stops it at any point, the open included.
type relayedStream struct {
	agent *Stream
	end   context.CancelFunc
}

// serveRelay answers a peer's calls with the agent's tunnel until either closes.
func serveRelay(conn *websocket.Conn, agent *Tunnel) {
	link := newTunnelLimited(conn, agent.ClusterID, agent.ClusterName,
		Hello{Capabilities: supportedCapabilities}, agent.bodyLimit)
	link.bulk = make(chan []byte, relayBulkQueue)
	// A part waits for the peer as long as the call it belongs to would.
	link.queueWait = proxyTimeout
	link.heartbeat, link.readTimeout = peerHeartbeat, peerReadTimeout

	ctx, cancel := context.WithCancel(context.Background())
	r := &relay{link: link, agent: agent, ctx: ctx, cancel: cancel, streams: map[string]*relayedStream{}}
	link.relay = r.handle
	defer r.stop()

	go link.writeLoop()
	go func() {
		// The link ends with the tunnel behind it. Nothing else has to tell the
		// peer's callers that their agent is gone.
		select {
		case <-agent.closed:
			link.closeWith(ErrTunnelClosed)
		case <-link.closed:
		}
	}()
	_ = link.serve()
}

func (r *relay) stop() {
	r.cancel()
	r.mu.Lock()
	streams := r.streams
	r.streams = map[string]*relayedStream{}
	r.mu.Unlock()
	for _, stream := range streams {
		if stream.agent != nil {
			stream.agent.Close(ErrTunnelClosed)
		}
	}
}

// handle takes one frame from the peer. It runs on the link's read loop, so a
// stream is known here before the next frame, which may already end it.
func (r *relay) handle(msg Message) {
	switch msg.Type {
	case MessageRequest:
		if msg.Request != nil {
			go r.request(msg.ID, msg.Request)
		}

	case MessageStreamOpen:
		if msg.StreamOpen == nil {
			return
		}
		ctx, end := context.WithCancel(r.ctx)
		stream := &relayedStream{end: end}
		r.mu.Lock()
		r.streams[msg.ID] = stream
		r.mu.Unlock()
		go r.stream(ctx, msg.ID, stream, msg.StreamOpen)

	case MessageStreamData:
		if msg.StreamData == nil {
			return
		}
		r.mu.Lock()
		var agent *Stream
		if stream, ok := r.streams[msg.ID]; ok {
			agent = stream.agent
		}
		r.mu.Unlock()
		if agent == nil {
			_ = r.link.send(Message{Type: MessageStreamClose, ID: msg.ID,
				StreamClose: &StreamClose{Error: ErrStreamClosed.Error()}})
			return
		}
		// Waits for room on the agent's tunnel, and with it the whole link does.
		if err := agent.Send(*msg.StreamData); err != nil && !errors.Is(err, ErrStreamClosed) {
			agent.Close(err)
		}

	case MessageStreamClose:
		r.mu.Lock()
		stream, ok := r.streams[msg.ID]
		delete(r.streams, msg.ID)
		r.mu.Unlock()
		if !ok {
			return
		}
		stream.end()
		if stream.agent != nil {
			var cause error
			if msg.StreamClose != nil && msg.StreamClose.Error != "" {
				cause = errors.New(msg.StreamClose.Error)
			}
			stream.agent.Close(cause)
		}
	}
}

// request replays one call and sends the answer back in parts.
func (r *relay) request(id string, req *Request) {
	ctx, cancel := context.WithTimeout(r.ctx, proxyTimeout+relayGrace)
	defer cancel()

	resp, err := r.agent.Do(ctx, req)
	switch {
	case notSent(err):
		resp = &Response{NotSent: true}
	case errors.Is(err, ErrTunnelClosed), r.ctx.Err() != nil:
		// The call may have reached the cluster. The link is closing, which is
		// what tells the caller the agent went away before answering.
		return
	case err != nil:
		resp = &Response{Error: err.Error()}
	}

	// Never in one frame: a list past maxFrame would end the link, and every
	// other call on it.
	body := resp.Body
	for len(body) > ResponsePartSize {
		if r.link.send(Message{Type: MessageResponsePart, ID: id,
			ResponsePart: &ResponsePart{Data: body[:ResponsePartSize]}}) != nil {
			return
		}
		body = body[ResponsePartSize:]
	}
	last := *resp
	last.Body = body
	_ = r.link.send(Message{Type: MessageResponse, ID: id, Response: &last})
}

// stream opens a stream on the agent's tunnel and carries its output back.
func (r *relay) stream(ctx context.Context, id string, stream *relayedStream, open *StreamOpen) {
	defer stream.end()

	agent, head, err := r.agent.OpenStream(ctx, open)
	if err != nil {
		r.forget(id)
		start := &StreamStart{Error: err.Error(), NotSent: notSent(err)}
		var refused *ErrRemoteStatus
		if errors.As(err, &refused) {
			start.Status, start.Error = refused.Status, refused.Message
		}
		_ = r.link.send(Message{Type: MessageStreamStart, ID: id, StreamStart: start})
		return
	}

	r.mu.Lock()
	_, wanted := r.streams[id]
	stream.agent = agent
	r.mu.Unlock()
	if !wanted {
		// The caller left while the cluster was answering.
		agent.Close(nil)
		return
	}

	if err := r.link.send(Message{Type: MessageStreamStart, ID: id, StreamStart: head}); err != nil {
		agent.Close(err)
	}
	for chunk := range agent.Chunks() {
		err := r.link.send(Message{Type: MessageStreamData, ID: id, StreamData: &chunk})
		agent.Consumed(len(chunk.Data))
		if err != nil {
			agent.Close(err)
			break
		}
	}

	if !r.forget(id) {
		return
	}
	message := ""
	if cause := agent.Err(); cause != nil {
		message = cause.Error()
	}
	_ = r.link.send(Message{Type: MessageStreamClose, ID: id, StreamClose: &StreamClose{Error: message}})
}

// forget drops a stream, and reports whether the peer still had it open.
func (r *relay) forget(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.streams[id]
	delete(r.streams, id)
	return ok
}
