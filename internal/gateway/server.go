package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type Server struct {
	root      context.Context
	id        string
	neighbors map[string]*neighbor
	metrics   counters
	key       [32]byte
	mu        sync.Mutex
	sessions  map[string]*pair
}
type pair struct {
	binding *Binding
	joined  bool
	hashes  [2]string
	used    [2]bool
	peers   chan peer
	done    chan struct{}
}
type peer struct {
	role int
	conn io.ReadWriteCloser
}

func NewHandler(key string) http.Handler {
	s := &Server{key: sha256.Sum256([]byte(key)), sessions: make(map[string]*pair)}
	return s.handler()
}
func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/gateway/stats", s.stats)
	mux.HandleFunc("GET "+ControlPath, s.control)
	mux.HandleFunc("GET "+RelayPath, s.attach)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	return mux
}

func bearer(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return token
}
func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	key := sha256.Sum256([]byte(bearer(r)))
	if subtle.ConstantTimeCompare(key[:], s.key[:]) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	if s.root != nil {
		stop := context.AfterFunc(s.root, func() { c.CloseNow() })
		defer stop()
	}
	c.SetReadLimit(4096)
	setup, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var req Reservation
	if wsjson.Read(setup, c, &req) != nil || !strings.HasPrefix(req.Session, "ts_") || len(req.Session) > 100 || len(req.ClientHash) != 64 || len(req.AgentHash) != 64 || req.AgentHash == req.ClientHash {
		return
	}
	if !s.valid(req.Binding, req.Session) {
		return
	}
	p := &pair{binding: req.Binding, hashes: [2]string{req.ClientHash, req.AgentHash}, peers: make(chan peer, 2), done: make(chan struct{})}
	s.mu.Lock()
	if _, exists := s.sessions[req.Session]; exists || len(s.sessions) >= 1024 {
		s.mu.Unlock()
		return
	}
	s.sessions[req.Session] = p
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.sessions, req.Session); close(p.done); s.mu.Unlock() }()
	state := "reserved"
	if req.Binding != nil {
		state = "reserved_peer"
	}
	if wsjson.Write(setup, c, Event{State: state}) != nil {
		return
	}
	ctx, disconnected := context.WithCancel(r.Context())
	defer disconnected()
	if req.Binding != nil && s.id == req.Binding.Ingress {
		// A clean response EOF closes the pipe. Let the copy loop finish
		// delivering its last write before closing the client WebSocket.
		go func() {
			if err := s.bridge(ctx, p); err != nil {
				disconnected()
			}
		}()
	}
	authorized := make(chan struct{})
	go func() {
		var cmd Event
		if wsjson.Read(setup, c, &cmd) != nil || cmd.State != "start" {
			disconnected()
			return
		}
		close(authorized)
		<-c.CloseRead(ctx).Done()
		disconnected()
	}()
	var sockets [2]io.ReadWriteCloser
	for i := 0; i < 2; i++ {
		select {
		case next := <-p.peers:
			sockets[next.role] = next.conn
		case <-setup.Done():
			return
		case <-ctx.Done():
			return
		}
	}
	if req.Binding != nil && time.Now().UnixMilli() >= req.Binding.Deadline {
		return
	}
	if wsjson.Write(setup, c, Event{State: "connected"}) != nil {
		return
	}
	select {
	case <-authorized:
		if req.Binding != nil && time.Now().UnixMilli() >= req.Binding.Deadline {
			return
		}
	case <-setup.Done():
		return
	case <-ctx.Done():
		return
	}
	s.metrics.active.Add(1)
	defer s.metrics.active.Add(-1)
	if req.Binding != nil {
		s.metrics.crossed.Add(1)
		s.metrics.total.Add(1)
		defer s.metrics.crossed.Add(-1)
	}
	var count [2]atomic.Int64
	ended := make(chan struct{}, 2)
	for dir := range 2 {
		go func() {
			io.Copy(countWriter{sockets[1-dir], &count[dir], [2]*atomic.Int64{&s.metrics.up, &s.metrics.down}[dir]}, sockets[dir])
			ended <- struct{}{}
		}()
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ended:
			sockets[0].Close()
			sockets[1].Close()
			<-ended
			end, stop := context.WithTimeout(ctx, 3*time.Second)
			wsjson.Write(end, c, Event{"closed", count[0].Load(), count[1].Load()})
			stop()
			return
		case <-tick.C:
			heartbeat, stop := context.WithTimeout(ctx, 3*time.Second)
			err := wsjson.Write(heartbeat, c, Event{"active", count[0].Load(), count[1].Load()})
			if err == nil {
				err = c.Ping(heartbeat)
			}
			stop()
			if err != nil {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

type countWriter struct {
	w        io.Writer
	n, total *atomic.Int64
}

func (c countWriter) Write(b []byte) (int, error) {
	n, e := c.w.Write(b)
	c.n.Add(int64(n))
	c.total.Add(int64(n))
	return n, e
}

// Send the WebSocket close frame before NetConn.Close cancels the
// pending read, otherwise a clean Agent EOF may look like transport loss.
type relaySocket struct {
	io.ReadWriteCloser
	ws *websocket.Conn
}

func (c relaySocket) Close() error {
	c.ws.Close(websocket.StatusNormalClosure, "relay ended")
	return c.ReadWriteCloser.Close()
}

func (s *Server) attach(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("session_id")
	sum := sha256.Sum256([]byte(bearer(r)))
	hash := hex.EncodeToString(sum[:])
	role := -1
	s.mu.Lock()
	p := s.sessions[id]
	if p != nil {
		for i := range 2 {
			if b := p.binding; b != nil && (time.Now().UnixMilli() >= b.Deadline || (i == 0 && s.id != b.Ingress) || (i == 1 && s.id != b.Target)) {
				continue
			}
			if !p.used[i] && subtle.ConstantTimeCompare([]byte(hash), []byte(p.hashes[i])) == 1 {
				role = i
				p.used[i] = true
				break
			}
		}
	}
	s.mu.Unlock()
	if role < 0 {
		http.Error(w, "invalid ticket", 401)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)
	conn := websocket.NetConn(r.Context(), c, websocket.MessageBinary)
	select {
	case p.peers <- peer{role, relaySocket{conn, c}}:
	case <-p.done:
		return
	}
	<-p.done
}
