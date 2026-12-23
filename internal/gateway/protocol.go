// Package gateway contains the Controller/Gateway session protocol.
package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"
)

const RelayPath = "/api/v1/gateway/relay"
const ControlPath = "/api/v1/gateway/sessions"

type Reservation struct {
	Binding    *Binding `json:"binding,omitempty"`
	Session    string   `json:"session"`
	ClientHash string   `json:"client_hash"`
	AgentHash  string   `json:"agent_hash"`
}

type Event struct {
	State string `json:"state"`
	Up    int64  `json:"up,omitempty"`
	Down  int64  `json:"down,omitempty"`
}

// Endpoint accepts only an explicit origin authenticated by the Controller.
// Plaintext is restricted to loopback for local testing.
func Endpoint(origin, path string) (string, error) {
	u, e := url.Parse(origin)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("invalid gateway origin")
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		if !net.ParseIP(u.Hostname()).IsLoopback() {
			return "", errors.New("gateway requires HTTPS")
		}
		u.Scheme = "ws"
	default:
		return "", errors.New("invalid gateway scheme")
	}
	u.Path = path
	return u.String(), nil
}

func Dial(ctx context.Context, address, ticket string) (*websocket.Conn, error) {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+ticket)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	dial, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(dial, address, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil && resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	return conn, err
}
