//go:build linux

package control

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

func TestWebTargetTCP(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	peer, err := net.DialTimeout("tcp4", listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	target := webTarget(conn)
	defer target.Close()
	if _, ok := target.(*webTCPConn); !ok {
		t.Fatal("missing TCP wrapper")
	}
	deadline := time.Now().Add(5 * time.Second)
	target.SetDeadline(deadline)
	peer.SetDeadline(deadline)
	for _, size := range []int{1, 128, 4096, 16384} {
		data := bytes.Repeat([]byte{0x76}, size)
		if _, err := peer.Write(data); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, size)
		if _, err := io.ReadFull(target, got); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestWebTargetNonTCP(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if webTarget(a) != a {
		t.Fatal("unexpected non-TCP wrapper")
	}
}
