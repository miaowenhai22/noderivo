package proxy

import (
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"testing"
)

func TestSelectContainerIPIsDeterministic(t *testing.T) {
	networks := map[string]struct {
		IPAddress string `json:"IPAddress"`
	}{
		"z-network": {IPAddress: "172.20.0.5"},
		"a-network": {IPAddress: "172.19.0.8"},
	}
	ip, err := selectContainerIP(networks)
	if err != nil {
		t.Fatal(err)
	}
	if ip != "172.19.0.8" {
		t.Fatalf("selected IP = %q", ip)
	}
}

func TestContainerIDValidation(t *testing.T) {
	if !validContainerID("0123456789ab") {
		t.Fatal("expected hexadecimal container ID to be accepted")
	}
	for _, value := range []string{"short", "../../socket", "0123456789az"} {
		if validContainerID(value) {
			t.Fatalf("unsafe container ID %q was accepted", value)
		}
	}
}

func TestStreamPreservesResponseAfterInputEOF(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serverDone := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			serverDone <- acceptErr
			return
		}
		defer connection.Close()
		request, readErr := io.ReadAll(connection)
		if readErr == nil && string(request) != "request" {
			readErr = io.ErrUnexpectedEOF
		}
		if readErr == nil {
			_, readErr = connection.Write([]byte("response"))
		}
		serverDone <- readErr
	}()

	connection, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := stream(context.Background(), connection, strings.NewReader("request"), &output); err != nil {
		t.Fatal(err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
	if output.String() != "response" {
		t.Fatalf("response = %q", output.String())
	}
}
