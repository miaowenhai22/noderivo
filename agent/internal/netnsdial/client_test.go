package netnsdial

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDialAdoptsOnlyHelperPassedConnection(t *testing.T) {
	directory, err := os.MkdirTemp("/tmp", "nd-netns-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	path := filepath.Join(directory, "helper.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	done := make(chan error, 1)
	go func() {
		client, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			done <- acceptErr
			return
		}
		defer client.Close()
		var request Request
		if err := json.NewDecoder(client).Decode(&request); err != nil {
			done <- err
			return
		}
		if request.ContainerID != "0123456789abcdef" || request.Port != 8848 {
			done <- os.ErrInvalid
			return
		}
		remote, err := net.Dial("tcp", upstream.Addr().String())
		if err != nil {
			done <- err
			return
		}
		defer remote.Close()
		file, err := remote.(*net.TCPConn).File()
		if err != nil {
			done <- err
			return
		}
		defer file.Close()
		_, _, err = client.WriteMsgUnix([]byte("F"), unix.UnixRights(int(file.Fd())), nil)
		done <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	connection, err := Dial(ctx, path, "0123456789abcdef", 8848)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	accepted, err := upstream.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	if _, err := connection.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 2)
	_ = accepted.SetReadDeadline(time.Now().Add(time.Second))
	if n, err := accepted.Read(buffer); err != nil || n != 2 || string(buffer) != "ok" {
		t.Fatalf("adopted connection: n=%d error=%v payload=%q", n, err, buffer)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// This opt-in test exercises the installed one-shot helper against one current
// Docker Resource without restarting or changing that container.
func TestLiveSocketActivatedDial(t *testing.T) {
	path := os.Getenv("NODERIVO_TEST_NETNS_SOCKET")
	id := os.Getenv("NODERIVO_TEST_CONTAINER_ID")
	if path == "" || id == "" {
		t.Skip("set a helper socket and a running Docker container ID")
	}
	port, err := strconv.Atoi(os.Getenv("NODERIVO_TEST_CONTAINER_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	requestPath := os.Getenv("NODERIVO_TEST_HTTP_PATH")
	if requestPath == "" {
		requestPath = "/"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	connection, err := Dial(ctx, path, id, port)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := fmt.Fprintf(connection, "GET %s HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n", requestPath); err != nil {
		t.Fatal(err)
	}
	first, err := bufio.NewReader(connection).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first, "HTTP/1.1 ") {
		t.Fatalf("unexpected HTTP response: %q", first)
	}
	t.Log(strings.TrimSpace(first))
}
