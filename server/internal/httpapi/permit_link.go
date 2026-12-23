package httpapi

import (
	"context"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// One link per Gateway instance. No browser response, grant or cookie is
// cached here. Lost links cancel all associated requests without replay.
type permitHub struct {
	root       context.Context
	mu         sync.Mutex
	link       *permitLink
	dialing    chan struct{}
	retryAfter time.Time
	access     *accessRegistry
}

type permitWaiter struct {
	reply  chan edgeReply
	cancel context.CancelFunc
}

type permitLink struct {
	*permitWire
	access  *accessRegistry
	mu      sync.Mutex
	next    uint64
	waiting map[uint64]permitWaiter
}

func (h *permitHub) connect(ctx context.Context, dial func(context.Context) (*websocket.Conn, error)) *permitLink {
	h.mu.Lock()
	if ctx.Err() != nil || h.root.Err() != nil || time.Now().Before(h.retryAfter) {
		h.mu.Unlock()
		return nil
	}
	if h.link != nil && h.link.ctx.Err() == nil {
		link := h.link
		h.mu.Unlock()
		return link
	}
	if h.dialing == nil {
		h.dialing = make(chan struct{})
		go func() {
			setup, stop := context.WithTimeout(h.root, 8*time.Second)
			defer stop()
			c, err := dial(setup)
			h.mu.Lock()
			defer h.mu.Unlock()
			defer func() { close(h.dialing); h.dialing = nil }()
			if err != nil {
				h.retryAfter = time.Now().Add(time.Second)
				h.link = nil
				return
			}
			link := &permitLink{permitWire: newPermitWire(h.root, c), waiting: make(map[uint64]permitWaiter), access: h.access}
			h.link = link
			go link.readReplies()
			go link.heartbeat()
		}()
	}
	ready := h.dialing
	h.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil
	case <-h.root.Done():
		return nil
	case <-ready:
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.link
	}
}

func (l *permitLink) invalidate(session string) {
	if l.access != nil {
		l.access.revokeWhere(func(s *accessSession) bool { return s.link == l && (session == "" || s.id == session) })
	}
}

func (l *permitLink) heartbeat() {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-t.C:
			if !l.send(permitFrame{Op: "ping"}) {
				return
			}
		}
	}
}

func (l *permitLink) readReplies() {
	defer func() {
		l.close()
		l.invalidate("")
		l.mu.Lock()
		defer l.mu.Unlock()
		for id, waiter := range l.waiting {
			waiter.cancel()
			delete(l.waiting, id)
		}
	}()
	for {
		var f permitFrame
		if !l.receive(&f) {
			return
		}
		if f.ID == 0 {
			if f.Op == "invalidate" && f.Session != "" {
				l.invalidate(f.Session)
				continue
			}
			if f.Op != "pong" {
				return
			}
			continue
		}
		l.mu.Lock()
		waiter, ok := l.waiting[f.ID]
		l.mu.Unlock()
		if !ok {
			continue // late response to a cancelled request
		}
		switch {
		case f.Op == "revoke":
			waiter.cancel()
		case f.Op == "reply" && f.Reply != nil:
			select {
			case waiter.reply <- *f.Reply:
			default:
				return
			}
		default:
			return
		}
	}
}

func (l *permitLink) acquire(ctx context.Context, cancel context.CancelFunc, in edgeRequest) (edgeReply, uint64) {
	waiter := permitWaiter{make(chan edgeReply, 1), cancel}
	l.mu.Lock()
	if ctx.Err() != nil || l.ctx.Err() != nil {
		l.mu.Unlock()
		return edgeReply{Status: 503}, 0
	}
	if len(l.waiting) >= maxPermitStreams {
		l.mu.Unlock()
		return edgeReply{Status: 429, LimitReason: "gateway_stream_limit"}, 0
	}
	l.next++
	id := l.next
	l.waiting[id] = waiter
	l.mu.Unlock()
	if l.send(permitFrame{ID: id, Op: "open", Input: &in}) {
		select {
		case reply := <-waiter.reply:
			return reply, id
		case <-ctx.Done():
		case <-l.ctx.Done():
		}
	}
	return edgeReply{Status: 503}, id
}

func (l *permitLink) release(id uint64) {
	if id == 0 {
		return
	}
	l.mu.Lock()
	delete(l.waiting, id)
	l.mu.Unlock()
	if l.ctx.Err() == nil {
		l.send(permitFrame{ID: id, Op: "end"})
	}
}
