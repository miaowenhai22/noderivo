package httpapi

import (
	"context"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Wire IDs are local to a single authenticated connection. They never
// substitute for a Controller-issued Request or Session in a dial grant.
type permitFrame struct {
	Session string `json:",omitempty"`
	ID      uint64
	Op      string
	Input   *edgeRequest `json:",omitempty"`
	Reply   *edgeReply   `json:",omitempty"`
}

const maxPermitStreams = 1024

type permitWire struct {
	ctx    context.Context
	close  context.CancelFunc
	socket *websocket.Conn
}

func newPermitWire(parent context.Context, c *websocket.Conn) *permitWire {
	ctx, cancel := context.WithCancel(parent)
	c.SetReadLimit(4096)
	context.AfterFunc(ctx, func() { c.CloseNow() })
	return &permitWire{ctx, cancel, c}
}

// A caller cancelling one HTTP request must not interrupt a shared WS write.
// The socket serializes concurrent writers. A transport timeout fails closed.
func (w *permitWire) send(f permitFrame) bool {
	ctx, cancel := context.WithTimeout(w.ctx, 4*time.Second)
	defer cancel()
	if wsjson.Write(ctx, w.socket, f) != nil {
		w.close()
		return false
	}
	return true
}

func (w *permitWire) receive(f *permitFrame) bool {
	ctx, cancel := context.WithTimeout(w.ctx, 12*time.Second)
	defer cancel()
	if wsjson.Read(ctx, w.socket, f) != nil {
		w.close()
		return false
	}
	return true
}

// Controller. A slow store lookup or a wait on one session's concurrency
// limit must never block revocation or authorization of another request.
// The caller owns authentication and supplies a per-request handler. The
// handler must stop on cancellation, release its grant and send a revoke
// frame if an already-granted request loses access.
type permitHandler func(context.Context, *permitWire, uint64, edgeRequest, <-chan struct{})

func servePermitChannel(parent context.Context, c *websocket.Conn, handle permitHandler) {
	wire := newPermitWire(parent, c)
	defer wire.close()
	type stream struct {
		cancel context.CancelFunc
		touch  chan struct{}
	}
	var mu sync.Mutex
	active := make(map[uint64]stream)
	for {
		var f permitFrame
		if !wire.receive(&f) {
			return
		}
		if f.Op == "ping" && f.ID == 0 {
			wire.send(permitFrame{Op: "pong"})
			continue
		}
		if f.ID == 0 {
			return
		}
		mu.Lock()
		s, exists := active[f.ID]
		switch f.Op {
		case "open":
			if exists || f.Input == nil {
				mu.Unlock()
				return
			}
			if len(active) >= maxPermitStreams {
				mu.Unlock()
				wire.send(permitFrame{ID: f.ID, Op: "reply", Reply: &edgeReply{Status: 429, LimitReason: "controller_stream_limit"}})
				continue
			}
			ctx, cancel := context.WithCancel(wire.ctx)
			s = stream{cancel, make(chan struct{}, 1)}
			active[f.ID] = s
			mu.Unlock()
			go func(ctx context.Context, id uint64, input edgeRequest, st stream) {
				defer func() {
					st.cancel()
					mu.Lock()
					delete(active, id)
					mu.Unlock()
				}()
				handle(ctx, wire, id, input, st.touch)
			}(ctx, f.ID, *f.Input, s)
		case "end":
			mu.Unlock()
			if exists {
				s.cancel()
			}
		case "touch":
			mu.Unlock()
			if exists {
				select {
				case s.touch <- struct{}{}:
				default:
				}
			}
		default:
			mu.Unlock()
			return
		}
	}
}
