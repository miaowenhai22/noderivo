package gateway

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestReservationTicketsAndRevocation(t *testing.T) {
	key := strings.Repeat("k", 32)
	srv := httptest.NewServer(NewHandler(key))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	control, _ := Endpoint(srv.URL, ControlPath)
	if c, err := Dial(ctx, control, "wrong key"); err == nil {
		c.CloseNow()
		t.Fatal("unauthenticated reservation")
	}
	c, err := Dial(ctx, control, key)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	req := Reservation{Session: "ts_test", ClientHash: fmt.Sprintf("%x", sha256.Sum256([]byte("client"))), AgentHash: fmt.Sprintf("%x", sha256.Sum256([]byte("agent")))}
	if err := wsjson.Write(ctx, c, req); err != nil {
		t.Fatal(err)
	}
	expect := func(want string) {
		t.Helper()
		var e Event
		if err := wsjson.Read(ctx, c, &e); err != nil || e.State != want {
			t.Fatalf("expected %s; got %v %v", want, e, err)
		}
	}
	expect("reserved")
	endpoint, _ := Endpoint(srv.URL, RelayPath)
	endpoint += "?session_id=ts_test"
	a, err := Dial(ctx, endpoint, "agent")
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseNow()
	if replay, err := Dial(ctx, endpoint, "agent"); err == nil {
		replay.CloseNow()
		t.Fatal("ticket replay")
	}
	b, err := Dial(ctx, endpoint, "client")
	if err != nil {
		t.Fatal(err)
	}
	defer b.CloseNow()
	expect("connected")
	if err := wsjson.Write(ctx, c, Event{State: "start"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Write(ctx, websocket.MessageBinary, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	_, data, err := b.Read(ctx)
	if err != nil || string(data) != "payload" {
		t.Fatalf("relay: %q %v", data, err)
	}
	c.CloseNow()
	if _, _, err := b.Read(ctx); err == nil {
		t.Fatal("control loss left peer active")
	}
}
