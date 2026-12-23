package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"sync/atomic"
	"time"
)

// Binding is delivered independently over each authenticated Controller
// reservation. A peer never supplies a destination URL or a second hop.
type Binding struct {
	Session, Workspace, Resource, Ingress, Target, Operation, Nonce string
	Deadline                                                        int64
}
type PeerConfig struct {
	ID, Listen, Cert, Key, CA string
	Peers                     map[string]string
}
type neighbor struct {
	origin    string
	transport *http.Transport
	healthy   atomic.Bool
	latency   atomic.Int64
}
type counters struct{ active, crossed, total, connections, up, down atomic.Int64 }

var ValidID = regexp.MustCompile("^[a-z][a-z0-9-]{0,62}$")

func NewRuntime(ctx context.Context, key, path string) (http.Handler, error) {
	s := &Server{root: ctx, key: sha256.Sum256([]byte(key)), sessions: make(map[string]*pair)}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var cfg PeerConfig
		if json.Unmarshal(data, &cfg) != nil {
			return nil, errors.New("invalid peer configuration")
		}
		if err = s.listen(ctx, cfg); err != nil {
			return nil, err
		}
	}
	return s.handler(), nil
}

func (s *Server) listen(ctx context.Context, cfg PeerConfig) error {
	addr, err := netip.ParseAddrPort(cfg.Listen)
	if err != nil || addr.Port() == 0 || !(addr.Addr().IsPrivate() || addr.Addr().IsLoopback()) || !ValidID.MatchString(cfg.ID) || len(cfg.Peers) == 0 || len(cfg.Peers) > 64 {
		return errors.New("peer requires private listen IP, identity and 1-64 neighbors")
	}
	cert, err := tls.LoadX509KeyPair(cfg.Cert, cfg.Key)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	pem, err := os.ReadFile(cfg.CA)
	if err != nil || !roots.AppendCertsFromPEM(pem) || cert.Leaf == nil || len(cert.Leaf.DNSNames) != 1 || cert.Leaf.DNSNames[0] != cfg.ID {
		return errors.New("invalid peer CA or certificate identity")
	}
	chain := x509.NewCertPool()
	for _, der := range cert.Certificate[1:] {
		intermediate, err := x509.ParseCertificate(der)
		if err != nil {
			return errors.New("invalid peer chain")
		}
		chain.AddCert(intermediate)
	}
	for _, usage := range []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth} {
		if _, err := cert.Leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: chain, DNSName: cfg.ID, KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
			return errors.New("peer certificate must be valid for client and server authentication")
		}
	}
	s.id = cfg.ID
	s.neighbors = make(map[string]*neighbor)
	for id, origin := range cfg.Peers {
		u, e := url.Parse(origin)
		if !ValidID.MatchString(id) || id == cfg.ID || e != nil || u.Scheme != "https" || u.Hostname() == "" || origin != "https://"+u.Host {
			return errors.New("invalid neighbor")
		}
		expected := id
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS13, RootCAs: roots,
				Certificates: []tls.Certificate{cert}, ServerName: id,
				VerifyConnection: func(st tls.ConnectionState) error {
					names := st.PeerCertificates[0].DNSNames
					if st.NegotiatedProtocol != "h2" || len(names) != 1 || names[0] != expected {
						return errors.New("unexpected peer identity or protocol")
					}
					return nil
				},
			},
			ForceAttemptHTTP2: true, DisableCompression: true,
			MaxConnsPerHost: 2, MaxIdleConnsPerHost: 2,
			IdleConnTimeout: 45 * time.Second, TLSHandshakeTimeout: 4 * time.Second,
			ResponseHeaderTimeout: 5 * time.Second,
			HTTP2: &http.HTTP2Config{
				SendPingTimeout: 6 * time.Second, PingTimeout: 4 * time.Second,
				WriteByteTimeout: 15 * time.Second,
			},
		}
		s.neighbors[id] = &neighbor{origin: origin, transport: tr}
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
		VerifyConnection: func(st tls.ConnectionState) error {
			names := st.PeerCertificates[0].DNSNames
			if len(names) != 1 || s.neighbors[names[0]] == nil || st.NegotiatedProtocol != "h2" {
				return errors.New("unregistered peer")
			}
			return nil
		},
	}
	srv := &http.Server{
		TLSConfig: tlsCfg, Handler: http.HandlerFunc(s.peerHTTP),
		MaxHeaderBytes: 8192, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 45 * time.Second,
		HTTP2: &http.HTTP2Config{
			MaxConcurrentStreams: 128, MaxReceiveBufferPerStream: 128 << 10,
			MaxReceiveBufferPerConnection: 4 << 20,
			SendPingTimeout:               6 * time.Second, PingTimeout: 4 * time.Second,
			WriteByteTimeout: 15 * time.Second,
		},
	}
	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	go srv.ServeTLS(l, "", "")
	context.AfterFunc(ctx, func() { srv.Close() })
	for _, n := range s.neighbors {
		go n.probe(ctx, &s.metrics)
	}
	return nil
}
func (n *neighbor) probe(ctx context.Context, m *counters) {
	defer n.transport.CloseIdleConnections()
	delay := time.Second
	for ctx.Err() == nil {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		req, _ := http.NewRequestWithContext(probe, "GET", n.origin+"/healthz", nil)
		req = req.WithContext(httptrace.WithClientTrace(probe, &httptrace.ClientTrace{GotConn: func(c httptrace.GotConnInfo) {
			if !c.Reused {
				m.connections.Add(1)
			}
		}}))
		start := time.Now()
		res, err := n.transport.RoundTrip(req)
		ok := err == nil && res.StatusCode == 204
		if err == nil {
			res.Body.Close()
		}
		cancel()
		n.healthy.Store(ok)
		if ok {
			ms := max(int64(1), time.Since(start).Milliseconds())
			if old := n.latency.Load(); old > 0 {
				ms = (3*old + ms + 2) / 4
			}
			n.latency.Store(ms)
			delay = 5 * time.Second
		} else {
			delay = min(delay*2, 30*time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay + time.Duration(rand.Int64N(int64(delay/4)))):
		}
	}
}
func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	k := sha256.Sum256([]byte(bearer(r)))
	if subtle.ConstantTimeCompare(k[:], s.key[:]) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	addresses := map[string]string{}
	peerMS := map[string]int64{}
	peers := map[string]bool{}
	for id, n := range s.neighbors {
		addresses[id] = n.origin
		peerMS[id] = n.latency.Load()
		peers[id] = n.healthy.Load()
	}
	m := &s.metrics
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"id": s.id, "active": m.active.Load(),
		"cross_active": m.crossed.Load(), "cross_total": m.total.Load(),
		"peer_connections": m.connections.Load(), "up": m.up.Load(), "down": m.down.Load(),
		"goroutines": runtime.NumGoroutine(), "peer_ms": peerMS, "peers": peers, "addresses": addresses,
	})
}
func (s *Server) valid(b *Binding, id string) bool {
	if b == nil {
		return true
	}
	if b.Session != id || b.Target == b.Ingress || b.Workspace == "" || b.Resource == "" || len(b.Nonce) < 32 || b.Deadline <= time.Now().UnixMilli() || b.Deadline > time.Now().Add(time.Minute).UnixMilli() {
		return false
	}
	switch b.Operation {
	case "http", "websocket", "tcp", "ssh":
	default:
		return false
	}
	return (b.Ingress == s.id && s.neighbors[b.Target] != nil) || (b.Target == s.id && s.neighbors[b.Ingress] != nil)
}
func (s *Server) peerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.ProtoMajor != 2 || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 || len(r.TLS.PeerCertificates[0].DNSNames) != 1 {
		http.Error(w, "denied", 403)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/healthz" {
		w.WriteHeader(204)
		return
	}
	var b Binding
	raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Noderivo-Reservation"))
	if r.Method != "POST" || r.URL.Path != "/relay" || err != nil || json.Unmarshal(raw, &b) != nil || !s.valid(&b, b.Session) || s.id != b.Target || r.TLS.PeerCertificates[0].DNSNames[0] != b.Ingress {
		http.Error(w, "denied", 403)
		return
	}
	s.mu.Lock()
	p := s.sessions[b.Session]
	if p == nil || p.binding == nil || *p.binding != b || p.joined {
		s.mu.Unlock()
		http.Error(w, "expired", 403)
		return
	}
	p.joined = true
	s.mu.Unlock()
	local, stream := net.Pipe()
	defer stream.Close()
	defer local.Close()
	w.WriteHeader(200)
	if http.NewResponseController(w).Flush() != nil {
		return
	}
	select {
	case p.peers <- peer{0, local}:
	case <-p.done:
		return
	case <-r.Context().Done():
		return
	}
	// Only the handler writes the HTTP response. Closing the pipe wakes both
	// directions even if a downstream client stops consuming data.
	go func() {
		select {
		case <-r.Context().Done():
		case <-p.done:
		}
		stream.Close()
	}()
	go func() { io.Copy(stream, r.Body); stream.Close() }()
	io.Copy(flushWriter{w}, stream)
}

type flushWriter struct{ http.ResponseWriter }

func (w flushWriter) Write(data []byte) (int, error) {
	rc := http.NewResponseController(w.ResponseWriter)
	if err := rc.SetWriteDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return 0, err
	}
	defer rc.SetWriteDeadline(time.Time{})
	n, err := w.ResponseWriter.Write(data)
	if err == nil {
		err = rc.Flush()
	}
	return n, err
}

// HTTP/2 may close its request body before the last DATA frame of
// the response has been read. Independent pipes preserve this half-close.
type ingressStream struct {
	*io.PipeReader
	*io.PipeWriter
}

func (s ingressStream) Close() error {
	s.PipeWriter.Close()
	return s.PipeReader.Close()
}

func (s *Server) bridge(ctx context.Context, p *pair) error {
	b := p.binding
	n := s.neighbors[b.Target]
	trace := &httptrace.ClientTrace{GotConn: func(c httptrace.GotConnInfo) {
		if !c.Reused {
			s.metrics.connections.Add(1)
		}
	}}
	upload, send := io.Pipe()
	receive, download := io.Pipe()
	local := ingressStream{receive, send}
	defer upload.Close()
	defer download.Close()
	stop := context.AfterFunc(ctx, func() { local.Close() })
	defer stop()
	req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), "POST", n.origin+"/relay", upload)
	raw, _ := json.Marshal(b)
	req.Header.Set("X-Noderivo-Reservation", base64.RawURLEncoding.EncodeToString(raw))
	res, err := n.transport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.ProtoMajor != 2 {
		return errors.New("peer rejected reservation")
	}
	select {
	case p.peers <- peer{1, local}:
	case <-ctx.Done():
		return ctx.Err()
	}
	_, err = io.Copy(download, res.Body)
	return err
}
