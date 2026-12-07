package proxy

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestLiveDockerDialWithoutHostPublication(t *testing.T) {
	id := os.Getenv("NODERIVO_TEST_INTERNAL_CONTAINER_ID")
	if id == "" {
		t.Skip("set a running PostgreSQL container ID without host publication")
	}
	socket := os.Getenv("NODERIVO_TEST_DOCKER_SOCKET")
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	connection, err := DialDocker(ctx, socket, id, 5432)
	if err != nil {
		t.Fatal(err)
	}
	_ = connection.Close()
}
