package gateway

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func testCerts(t *testing.T) func(string) PeerConfig {
	t.Helper()
	dir := t.TempDir()
	save := func(name, kind string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	path := save("ca", "CERTIFICATE", der)
	return func(id string) PeerConfig {
		pub, private, _ := ed25519.GenerateKey(rand.Reader)
		leaf := &x509.Certificate{SerialNumber: big.NewInt(int64(id[0])), DNSNames: []string{id}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, pub, key)
		if err != nil {
			t.Fatal(err)
		}
		pk, _ := x509.MarshalPKCS8PrivateKey(private)
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return PeerConfig{ID: id, Cert: save(id, "CERTIFICATE", der), Key: save(id+".key", "PRIVATE KEY", pk), CA: path, Listen: l.Addr().String()}
	}
}

func TestPeerDirect(t *testing.T) {
	for _, end := range []string{"revoke_ingress", "revoke_destination", "clean_eof"} {
		t.Run(end, func(t *testing.T) { exercisePeer(t, end) })
	}
}
func exercisePeer(t *testing.T, end string) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	issue := testCerts(t)
	a, b, c := issue("a"), issue("b"), issue("c")
	a.Peers = map[string]string{"b": "https://" + b.Listen}
	b.Peers = map[string]string{"a": "https://" + a.Listen}
	start := func(cfg PeerConfig) (*Server, string) {
		s := &Server{key: sha256.Sum256([]byte(cfg.ID)), sessions: map[string]*pair{}}
		if err := s.listen(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(s.handler())
		t.Cleanup(srv.Close)
		return s, srv.URL
	}
	dest, bURL := start(b)
	src, aURL := start(a)
	tr := src.neighbors["b"].transport
	other, err := tls.LoadX509KeyPair(c.Cert, c.Key)
	if err != nil {
		t.Fatal(err)
	}
	for _, certs := range [][]tls.Certificate{nil, {other}} {
		bad := tr.Clone()
		bad.TLSClientConfig.Certificates = certs
		r, _ := http.NewRequestWithContext(ctx, "GET", a.Peers["b"]+"/healthz", nil)
		if res, err := bad.RoundTrip(r); err == nil {
			res.Body.Close()
			t.Fatal("accepted unregistered or absent client certificate")
		}
		bad.CloseIdleConnections()
	}
	bind := Binding{Session: "ts_cross", Workspace: "workspace", Resource: "service", Ingress: "a", Target: "b", Operation: "tcp", Deadline: time.Now().Add(10 * time.Second).UnixMilli(), Nonce: strings.Repeat("x", 32)}
	req := Reservation{Session: bind.Session, Binding: &bind, ClientHash: fmt.Sprintf("%x", sha256.Sum256([]byte("client"))), AgentHash: fmt.Sprintf("%x", sha256.Sum256([]byte("agent")))}
	expect := func(c *websocket.Conn, want string) {
		t.Helper()
		var ev Event
		if err := wsjson.Read(ctx, c, &ev); err != nil || ev.State != want {
			t.Fatalf("expected %s, got %v %v", want, ev, err)
		}
	}
	reserve := func(origin, id string) *websocket.Conn {
		addr, _ := Endpoint(origin, ControlPath)
		c, err := Dial(ctx, addr, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		if err := wsjson.Write(ctx, c, req); err != nil {
			t.Fatal(err)
		}
		expect(c, "reserved_peer")
		return c
	}
	deny := func(x Binding) {
		body, _ := json.Marshal(x)
		r, _ := http.NewRequestWithContext(ctx, "POST", a.Peers["b"]+"/relay", nil)
		r.Header.Set("X-Noderivo-Reservation", base64.RawURLEncoding.EncodeToString(body))
		res, err := tr.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 403 {
			t.Fatalf("accepted wrong binding %v", res.StatusCode)
		}
	}
	bCtrl := reserve(bURL, "b")
	for i := range 8 {
		x := bind
		switch i {
		case 0:
			x.Workspace = "other"
		case 1:
			x.Target = "a"
		case 2:
			x.Ingress = "c"
		case 3:
			x.Resource = "other"
		case 4:
			x.Deadline = 1
		case 5:
			x.Operation = "ssh"
		case 6:
			x.Nonce = strings.Repeat("y", 32)
		case 7:
			x.Session = "ts_other"
		}
		deny(x)
	}
	aCtrl := reserve(aURL, "a")
	connect := func(origin, token string, want bool) *websocket.Conn {
		endpoint, _ := Endpoint(origin, RelayPath)
		c, err := Dial(ctx, endpoint+"?session_id="+bind.Session, token)
		if c != nil {
			t.Cleanup(func() { c.CloseNow() })
		}
		if (err == nil) != want {
			t.Fatalf("ticket accepted=%t want=%t %v", err == nil, want, err)
		}
		return c
	}
	connect(aURL, "agent", false)
	connect(bURL, "client", false)
	cli := connect(aURL, "client", true)
	agent := connect(bURL, "agent", true)
	connect(aURL, "client", false)
	for _, ctrl := range []*websocket.Conn{aCtrl, bCtrl} {
		expect(ctrl, "connected")
		if err := wsjson.Write(ctx, ctrl, Event{State: "start"}); err != nil {
			t.Fatal(err)
		}
	}
	deny(bind)
	for _, d := range [][2]*websocket.Conn{{cli, agent}, {agent, cli}} {
		if err := d[0].Write(ctx, websocket.MessageBinary, []byte("hello")); err != nil {
			t.Fatal(err)
		}
		_, msg, err := d[1].Read(ctx)
		if err != nil || string(msg) != "hello" {
			t.Fatalf("transfer %v %s", err, msg)
		}
	}
	switch end {
	case "clean_eof":
		// Response data can be in flight when the target sends EOF.
		done := make(chan error, 1)
		payload := strings.Repeat("tail", 16384)
		go func() {
			if err := agent.Write(ctx, websocket.MessageBinary, []byte(payload)); err != nil {
				done <- err
				return
			}
			done <- agent.Close(websocket.StatusNormalClosure, "")
		}()
		data, err := io.ReadAll(websocket.NetConn(ctx, cli, websocket.MessageBinary))
		if err != nil || string(data) != payload {
			t.Fatalf("truncated response %d %v", len(data), err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	case "revoke_ingress":
		aCtrl.CloseNow()
		if _, _, err := agent.Read(ctx); err == nil || ctx.Err() != nil {
			t.Fatal("ingress loss did not propagate")
		}
	case "revoke_destination":
		bCtrl.CloseNow()
		if _, _, err := cli.Read(ctx); err == nil || ctx.Err() != nil {
			t.Fatal("destination loss did not propagate")
		}
	}
	for src.metrics.active.Load() != 0 || dest.metrics.active.Load() != 0 {
		if ctx.Err() != nil {
			t.Fatal("active relay leaked")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestFINExchange(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pair := func() (net.Conn, *net.TCPConn) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		p, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(4 * time.Second))
		t.Cleanup(func() { c.Close(); p.Close() })
		return p, c.(*net.TCPConn)
	}
	l, cli := pair()
	r, service := pair()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	done := make(chan error, 2)
	go func() { done <- copyFIN(ctx, l, a, 400*time.Millisecond) }()
	go func() { done <- copyFIN(ctx, r, b, 400*time.Millisecond) }()
	for _, d := range [][2]*net.TCPConn{{cli, service}, {service, cli}} {
		for _, chunk := range []string{"after ", "half ", "close"} {
			if d[0] == service {
				time.Sleep(160 * time.Millisecond)
			}
			if _, err := d[0].Write([]byte(chunk)); err != nil {
				t.Fatal(err)
			}
		}
		d[0].CloseWrite()
		msg, err := io.ReadAll(d[1])
		if err != nil || string(msg) != "after half close" {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
