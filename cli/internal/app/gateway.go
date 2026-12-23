package app

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/miaonex/noderivo/internal/gateway"
)

func gatewayArgs(args []string) ([]string, string, error) {
	out := make([]string, 0, len(args))
	mode := ""
	for i := 0; i < len(args); i++ {
		if args[i] != "--gateway" {
			out = append(out, args[i])
			continue
		}
		i++
		if mode != "" || i >= len(args) || !gateway.ValidID.MatchString(args[i]) {
			return nil, "", errors.New("expected --gateway <id>")
		}
		mode = args[i]
	}
	return out, mode, nil
}
func (a *App) gatewayCommand(args []string) error {
	if len(args) != 2 || (args[0] != "list" && args[0] != "test" && args[0] != "status" && args[0] != "explain") {
		return errors.New("usage: noderivo gateway list|test|status|explain <resource>:<action>")
	}
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	c := NewClient(cfg)
	ctx := a.context()
	plan, err := c.ResolveCapability(ctx, args[1])
	if err != nil {
		return err
	}
	if plan.Transport.Type != "relay" {
		return errors.New("gateway selection requires relay transport")
	}
	var list []gateway.Candidate
	if err := c.discover(ctx, plan.ServiceID, &list); err != nil {
		return err
	}
	enc := json.NewEncoder(a.Out)
	if args[0] == "list" {
		return enc.Encode(list)
	}
	mode := os.Getenv("NODERIVO_CLI_GATEWAY")
	if mode == "" {
		mode = "auto"
	}
	_, err = c.selector.Pick(ctx, mode, list)
	d := c.selector.Explain()
	var output any = d
	switch args[0] {
	case "test":
		output = d.Measurements
	case "status":
		output = map[string]string{"mode": mode, "selected": d.Selected, "reason": d.Reason}
	case "explain":
		output = map[string]any{"mode": mode, "candidates": list, "decision": d}
	}
	if e := enc.Encode(output); e != nil {
		return e
	}
	return err
}
