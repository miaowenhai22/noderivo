//go:build linux

package collector

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

const caddyConfigURL = "http://127.0.0.1:2019/config/"

func collectCaddyIngress() protocol.IngressModule {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, caddyConfigURL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return protocol.IngressModule{ModuleState: protocol.ModuleState{ErrorCode: "CADDY_UNAVAILABLE"}}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return protocol.IngressModule{ModuleState: protocol.ModuleState{ErrorCode: "CADDY_CONFIG_UNAVAILABLE"}}
	}
	var config map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&config); err != nil {
		return protocol.IngressModule{ModuleState: protocol.ModuleState{ErrorCode: "CADDY_CONFIG_INVALID"}}
	}
	routes := extractCaddyRoutes(config)
	return protocol.IngressModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.IngressSnapshot{Routes: routes}}
}
