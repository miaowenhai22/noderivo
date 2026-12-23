package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"
)

type App struct {
	Version          string
	GitCommit        string
	BuildTime        string
	In               io.Reader
	Out              io.Writer
	Err              io.Writer
	Transport        TunnelTransport
	Context          context.Context
	UpdateBaseURL    string
	UpdateStatePath  string
	ExecutablePath   string
	UpdateHTTPClient *http.Client
	Now              func() time.Time
	replaceFile      func(string, string) error
}

func serviceIdentity(plan ConnectPlan) string {
	component := plan.Component.Slug
	if component == "" {
		component = plan.Component.Name
	}
	if component != "" {
		if plan.Business.Slug != "" {
			component = plan.Business.Slug + "/" + component
		}
		return component + ":" + capabilityType(plan)
	}
	return plan.Service.Name
}

func capabilityType(plan ConnectPlan) string {
	if plan.Capability.Type != "" {
		return plan.Capability.Type
	}
	return plan.Service.Type
}

func placementName(plan ConnectPlan) string {
	if plan.Placement.NodeName != "" {
		return plan.Placement.NodeName
	}
	return plan.Node.Name
}

const helpText = `Usage: noderivo <command> [options]

Account
  login [server]                 Sign in to your Console
  whoami                         Show the signed-in account
  logout                         Sign out

Workspaces and resources
  workspace [workspace-id]       List workspaces or select one
  businesses [--json]            List businesses
  resources [business] [--json]  List resources in the current workspace
  servers [--json]               List servers
  connect <resource>:<action>    Open a local tunnel [--gateway <id>]
  gateway list|test|status|explain <resource>:<action>    Inspect relay selection

CLI
  version                        Show the installed version
  update check [--json]          Check for updates
  update                         Install the latest version
  help, -h, --help               Show this help
`

func isHelp(args []string) bool {
	return len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help"
}

func (a *App) Run(args []string) error {
	if isHelp(args) {
		if len(args) > 1 {
			return errors.New("usage: noderivo help")
		}
		_, err := io.WriteString(a.Out, helpText)
		return err
	}
	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintf(a.Out, "noderivo %s (commit %s, built %s)\n", valueOr(a.Version, "dev"), valueOr(a.GitCommit, "unknown"), valueOr(a.BuildTime, "unknown"))
		return nil
	case "login":
		server := ""
		if len(args) == 1 {
			var err error
			server, err = defaultServer()
			if err != nil {
				return err
			}
		} else if len(args) == 2 {
			server = args[1]
		} else {
			return errors.New("usage: noderivo login [server]")
		}
		return a.login(server)
	case "logout":
		return a.logout()
	case "whoami":
		return a.whoami()
	case "workspace":
		if len(args) > 2 {
			return errors.New("usage: noderivo workspace [workspace-id]")
		}
		selected := ""
		if len(args) == 2 {
			selected = args[1]
		}
		return a.workspace(selected)
	case "businesses":
		jsonOutput, err := parseJSONOnly(args, "noderivo businesses [--json]")
		if err != nil {
			return err
		}
		return a.businesses(jsonOutput)
	case "resources":
		business, jsonOutput, err := parseResourcesArgs(args)
		if err != nil {
			return err
		}
		return a.resources(business, jsonOutput)
	case "servers":
		jsonOutput, err := parseJSONOnly(args, "noderivo servers [--json]")
		if err != nil {
			return err
		}
		return a.servers(jsonOutput)
	case "gateway":
		return a.gatewayCommand(args[1:])
	case "connect":
		args, mode, err := gatewayArgs(args)
		if err != nil {
			return err
		}
		selector, nodeID, placementID, localPort, jsonOutput, err := parseTunnelArgs(args)
		if err != nil {
			return err
		}
		return a.tunnel(mode, selector, nodeID, placementID, localPort, jsonOutput)
	case "update":
		return a.updateCommand(args[1:])
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func (a *App) workspace(selected string) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	directory, err := NewClient(cfg).Workspaces(a.context())
	if err != nil {
		return err
	}
	if selected != "" {
		found := false
		for _, item := range directory.Items {
			if item.ID == selected {
				found = true
				break
			}
		}
		if !found {
			return errors.New("Workspace is not accessible to this account")
		}
		cfg.WorkspaceID = selected
		if err := SaveConfig(cfg); err != nil {
			return err
		}
	}
	if len(directory.Items) == 0 {
		fmt.Fprintln(a.Out, "No accessible workspaces.")
		return nil
	}
	active := valueOr(cfg.WorkspaceID, directory.ActiveID)
	for _, item := range directory.Items {
		marker := " "
		if item.ID == active {
			marker = "*"
		}
		fmt.Fprintf(a.Out, "%s %s  %s (%s)\n", marker, item.ID, item.Name, item.Role)
	}
	return nil
}

func valueOr(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func parseJSONOnly(args []string, usage string) (bool, error) {
	if len(args) == 1 {
		return false, nil
	}
	if len(args) == 2 && args[1] == "--json" {
		return true, nil
	}
	return false, errors.New("usage: " + usage)
}

func parseResourcesArgs(args []string) (string, bool, error) {
	if len(args) == 1 {
		return "", false, nil
	}
	if len(args) == 2 {
		if args[1] == "--json" {
			return "", true, nil
		}
		return args[1], false, nil
	}
	if len(args) == 3 && args[2] == "--json" {
		return args[1], true, nil
	}
	return "", false, errors.New("usage: noderivo resources [business] [--json]")
}

func parseTunnelArgs(args []string) (string, string, string, int, bool, error) {
	if len(args) < 2 {
		return "", "", "", 0, false, errors.New("usage: noderivo connect <resource>:<action> [--node <node-id> | --placement <placement-id>] [--local-port <port>] [--json]")
	}
	selector, nodeID, placementID, localPort, jsonOutput := args[1], "", "", 0, false
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--json":
			if jsonOutput {
				return "", "", "", 0, false, errors.New("--json may be specified only once")
			}
			jsonOutput = true
		case "--node", "--placement":
			option := args[i]
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
				return "", "", "", 0, false, fmt.Errorf("%s requires an ID", option)
			}
			i++
			if option == "--node" {
				if nodeID != "" {
					return "", "", "", 0, false, errors.New("--node may be specified only once")
				}
				nodeID = args[i]
			} else {
				if placementID != "" {
					return "", "", "", 0, false, errors.New("--placement may be specified only once")
				}
				placementID = args[i]
			}
		case "--local-port":
			if i+1 >= len(args) {
				return "", "", "", 0, false, errors.New("--local-port requires a value")
			}
			i++
			parsed, err := strconv.Atoi(args[i])
			if err != nil || parsed < 0 || parsed > 65535 {
				return "", "", "", 0, false, errors.New("--local-port must be between 0 and 65535")
			}
			localPort = parsed
		default:
			return "", "", "", 0, false, errors.New("usage: noderivo connect <resource>:<action> [--node <node-id> | --placement <placement-id>] [--local-port <port>] [--json]")
		}
	}
	return selector, nodeID, placementID, localPort, jsonOutput, nil
}

func (a *App) businesses(jsonOutput bool) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	items, err := NewClient(cfg).Businesses(a.context())
	if err != nil {
		return err
	}
	if jsonOutput {
		return json.NewEncoder(a.Out).Encode(map[string]any{"businesses": items})
	}
	w := tabwriter.NewWriter(a.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "BUSINESS\tNAME\tRESOURCES\tHEALTH")
	for _, item := range items {
		count := item.ResourceCount
		if count == 0 {
			count = item.ComponentCount
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", item.Slug, item.Name, count, strings.ToLower(item.Health))
	}
	return w.Flush()
}

func (a *App) components(business string, jsonOutput bool) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	result, err := NewClient(cfg).Components(a.context(), business)
	if err != nil {
		return err
	}
	if jsonOutput {
		return json.NewEncoder(a.Out).Encode(result)
	}
	w := tabwriter.NewWriter(a.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "BUSINESS\tCOMPONENT\tKIND\tCAPABILITIES\tSTATUS")
	for _, item := range result.Items {
		capabilities := make([]string, 0, len(item.Capabilities))
		for _, capability := range item.Capabilities {
			capabilities = append(capabilities, capability.Type)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", result.Business.Slug, item.Slug, item.Kind, strings.Join(capabilities, ","), strings.ToLower(item.Status))
	}
	return w.Flush()
}

func (a *App) resources(business string, jsonOutput bool) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	items, err := NewClient(cfg).Resources(a.context(), business)
	if err != nil {
		return err
	}
	if jsonOutput {
		return json.NewEncoder(a.Out).Encode(map[string]any{"resources": items})
	}
	return writeResources(a.Out, items)
}

func writeResources(output io.Writer, items []Component) error {
	w := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tTYPE\tLOCATION\tBUSINESSES\tSTATUS")
	for _, item := range items {
		businesses := make([]string, 0, len(item.Businesses))
		for _, linked := range item.Businesses {
			businesses = append(businesses, linked.Slug)
		}
		if len(businesses) == 0 {
			businesses = append(businesses, "unassigned")
		}
		name := item.DisplayName
		if name == "" {
			name = item.Name
		}
		status := item.DisplayStatus
		if status == "" {
			status = item.Status
		}
		location := item.LocationSummary
		if location == "" {
			location = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", name, item.Kind, location, strings.Join(businesses, ","), strings.ToLower(status))
	}
	return w.Flush()
}

func (a *App) servers(jsonOutput bool) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	items, err := NewClient(cfg).Servers(a.context())
	if err != nil {
		return err
	}
	if jsonOutput {
		return json.NewEncoder(a.Out).Encode(map[string]any{"servers": items})
	}
	return writeServers(a.Out, items)
}

func writeServers(output io.Writer, items []Server) error {
	w := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tHOSTNAME\tLOCAL\tOBSERVED\tOS\tSTATUS\tAGENT")
	for _, item := range items {
		hostname, local, observed, osName, agent := "-", "-", "-", "-", "-"
		if item.Hostname != nil {
			hostname = *item.Hostname
		}
		if item.LocalNetwork.PrimaryAddress != nil {
			local = item.LocalNetwork.PrimaryAddress.Address
		}
		if item.ObservedSource != nil {
			observed = item.ObservedSource.Address
		}
		if item.OS != nil {
			osName = *item.OS
			if item.OSVersion != nil && *item.OSVersion != "" {
				osName += " " + *item.OSVersion
			}
		}
		if item.AgentVersion != nil {
			agent = *item.AgentVersion
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", item.Name, hostname, local, observed, osName, strings.ToLower(item.Status), agent)
	}
	return w.Flush()
}

func (a *App) devices(jsonOutput bool) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	items, err := NewClient(cfg).Devices(a.context())
	if err != nil {
		return err
	}
	if jsonOutput {
		return json.NewEncoder(a.Out).Encode(map[string]any{"devices": items})
	}
	w := tabwriter.NewWriter(a.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tNAME\tSTATUS")
	for _, device := range items {
		fmt.Fprintf(w, "%s\t%s\t%s\n", device.ID, device.Name, device.Status)
	}
	return w.Flush()
}

func (a *App) context() context.Context {
	if a.Context != nil {
		return a.Context
	}
	return context.Background()
}

func (a *App) login(rawServer string) error {
	server, err := normalizeServer(rawServer)
	if err != nil {
		return err
	}
	reader := bufio.NewReader(a.In)
	fmt.Fprint(a.Out, "Username [admin]: ")
	username, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	username = strings.TrimSpace(username)
	if username == "" {
		username = "admin"
	}
	fmt.Fprint(a.Out, "Password: ")
	passwordInput := io.Reader(reader)
	if file, ok := a.In.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		passwordInput = file
	}
	password, err := readPassword(passwordInput)
	fmt.Fprintln(a.Out)
	if err != nil {
		return err
	}
	hostname, _ := os.Hostname()
	name := "noderivo-cli"
	if current, userErr := user.Current(); userErr == nil && current.Username != "" {
		name = current.Username
	}
	if hostname != "" {
		name += "@" + hostname
	}
	previous, previousErr := LoadConfig()
	client := NewClient(Config{Server: server})
	response, err := client.Login(context.Background(), username, password, name)
	if err != nil {
		return err
	}
	if response.Token == "" {
		return errors.New("server returned an empty CLI token")
	}
	newConfig := Config{Server: server, Token: response.Token}
	if err := SaveConfig(newConfig); err != nil {
		_ = NewClient(newConfig).Logout(context.Background())
		return err
	}
	if previousErr == nil {
		if err := NewClient(previous).Logout(context.Background()); err != nil {
			fmt.Fprintf(a.Err, "warning: previous CLI token could not be revoked: %v\n", err)
		}
	}
	fmt.Fprintf(a.Out, "Logged in to %s as %s (expires %s).\n", server, response.Username, response.ExpiresAt.Local().Format(time.RFC3339))
	fmt.Fprintln(a.Out, "Next: run `noderivo whoami` to verify your account or `noderivo resources` to list resources.")
	return nil
}

func readPassword(input io.Reader) (string, error) {
	if file, ok := input.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		value, err := term.ReadPassword(int(file.Fd()))
		return string(value), err
	}
	value, err := bufio.NewReader(input).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(value), nil
}

func (a *App) whoami() error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	identity, err := NewClient(cfg).Whoami(context.Background())
	if err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "%s on %s\nToken: %s\nExpires: %s\n", identity.Username, cfg.Server, identity.TokenName, identity.ExpiresAt.Local().Format(time.RFC3339))
	return nil
}

func (a *App) logout() error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	remoteErr := NewClient(cfg).Logout(context.Background())
	if err := DeleteConfig(); err != nil {
		return err
	}
	if remoteErr != nil {
		return fmt.Errorf("local credentials removed, but server token revocation failed: %w", remoteErr)
	}
	fmt.Fprintln(a.Out, "Logged out.")
	return nil
}

func (a *App) tunnel(mode, selector, nodeID, placementID string, requestedPort int, jsonOutput bool) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	client := NewClient(cfg)
	client.gatewayMode = mode
	plan, err := client.ResolveCapabilityTarget(a.context(), selector, nodeID, placementID)
	if err != nil {
		return err
	}
	if plan.Transport.Type != "relay" && plan.Transport.Type != "ssh" && plan.Transport.Type != "ssh-agent" {
		return fmt.Errorf("unsupported transport %q", plan.Transport.Type)
	}
	if mode != "" && plan.Transport.Type != "relay" {
		return errors.New("--gateway requires relay transport")
	}
	if plan.Transport.Type == "relay" {
		return a.relayTunnel(client, plan, requestedPort, jsonOutput)
	}
	preferredPort := plan.Target.Port
	if requestedPort != 0 {
		preferredPort = requestedPort
	}
	port, err := chooseLocalPort(preferredPort)
	if err != nil {
		return err
	}
	auditID, err := client.CreateTunnelAudit(context.Background(), plan, port, a.Version)
	if err != nil {
		return err
	}
	updateAudit := func(status, result string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if updateErr := client.UpdateTunnelAudit(ctx, auditID, status, result); updateErr != nil {
			return updateErr
		}
		return nil
	}
	if err := updateAudit("CONNECTING", ""); err != nil {
		return fmt.Errorf("start tunnel audit: %w", err)
	}

	ctx, stopSignals := signal.NotifyContext(a.context(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	transport := a.Transport
	if transport == nil {
		if plan.Transport.Type == "ssh-agent" {
			transport = SSHAgentTransport{}
		} else {
			transport = SSHTransport{}
		}
	}
	activeTunnel, err := transport.Start(ctx, plan, port)
	if err != nil {
		_ = updateAudit("FAILED", "ssh_start_failed")
		return err
	}
	if err := waitUntilListening(activeTunnel, port, 10*time.Second); err != nil {
		_ = activeTunnel.Stop()
		_ = updateAudit("FAILED", "ssh_connect_failed")
		return err
	}
	if err := updateAudit("ACTIVE", ""); err != nil {
		_ = activeTunnel.Stop()
		_ = updateAudit("FAILED", "audit_activation_failed")
		return fmt.Errorf("activate tunnel audit: %w", err)
	}
	if jsonOutput {
		if err := writeTunnelJSON(a.Out, "ready", plan, port, ""); err != nil {
			_ = activeTunnel.Stop()
			return err
		}
	} else {
		fmt.Fprintf(a.Out, "Connection ready\n%s -> %s\n\nResource: %s\nAction: %s\nRemote: %s:%d\nConnection: %s://127.0.0.1:%d\n\nPress Ctrl+C to close.\n", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), tunnelDestination(plan), serviceIdentity(plan), capabilityType(plan), plan.Target.Host, plan.Target.Port, plan.Client.Scheme, port)
		a.MaybeNotifyUpdate([]string{"connect"})
	}

	select {
	case <-ctx.Done():
		if stopErr := activeTunnel.Stop(); stopErr != nil {
			_ = updateAudit("LOST", "ssh_stop_failed")
			return stopErr
		}
		if err := updateAudit("CLOSED", "user_closed"); err != nil {
			fmt.Fprintf(a.Err, "warning: update tunnel audit: %v\n", err)
		}
		if !jsonOutput {
			fmt.Fprintln(a.Out, "Tunnel closed.")
		}
		return nil
	case waitErr := <-activeTunnel.Done():
		detail := activeTunnel.ErrorOutput()
		_ = updateAudit("LOST", "ssh_exited")
		if detail != "" {
			return fmt.Errorf("SSH tunnel lost: %s", detail)
		}
		if waitErr != nil {
			return fmt.Errorf("SSH tunnel lost: %w", waitErr)
		}
		return errors.New("SSH tunnel closed unexpectedly")
	}
}

func (a *App) relayTunnel(client *Client, plan ConnectPlan, requestedPort int, jsonOutput bool) error {
	ctx, stopSignals := signal.NotifyContext(a.context(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	transport := a.Transport
	var outputMu sync.Mutex
	var readyOnce sync.Once
	var readyErr error
	writeReady := func(localPort int) error {
		readyOnce.Do(func() {
			outputMu.Lock()
			defer outputMu.Unlock()
			readyErr = writeTunnelJSON(a.Out, "ready", plan, localPort, "")
		})
		return readyErr
	}
	if transport == nil {
		var grant *CLIGrantIdentity
		if plan.AccessPolicy == "protected" || plan.AccessPolicy == "sensitive" {
			var err error
			grant, err = client.requestCLIGrant(ctx, plan, a.Err)
			if err != nil {
				return fmt.Errorf("approve protected Resource: %w", err)
			}
		}
		relay := RelayTransport{Client: client, Grant: grant, Version: a.Version, Err: a.Err}
		if jsonOutput {
			relay.OnSession = func(session TunnelSession, localPort int) {
				if err := writeReady(localPort); err != nil {
					if a.Err != nil {
						fmt.Fprintf(a.Err, "write tunnel ready output: %v\n", err)
					}
					return
				}
				outputMu.Lock()
				defer outputMu.Unlock()
				if err := writeTunnelJSON(a.Out, "session", plan, localPort, session.SessionID); err != nil && a.Err != nil {
					fmt.Fprintf(a.Err, "write tunnel session output: %v\n", err)
				}
			}
		}
		transport = relay
	}
	activeTunnel, err := transport.Start(ctx, plan, requestedPort)
	if err != nil {
		return err
	}
	port := activeTunnel.LocalPort()
	if jsonOutput {
		err = writeReady(port)
		if err != nil {
			_ = activeTunnel.Stop()
			return err
		}
	} else {
		fmt.Fprintf(a.Out, "Connection ready\n%s -> %s\n\nResource: %s\nAction: %s\nTransport: Relay\nConnection: %s://127.0.0.1:%d\n\nThe remote connection starts when a local client connects.\nPress Ctrl+C to close.\n", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), tunnelDestination(plan), serviceIdentity(plan), capabilityType(plan), plan.Client.Scheme, port)
		a.MaybeNotifyUpdate([]string{"connect"})
	}
	select {
	case <-ctx.Done():
		if err := activeTunnel.Stop(); err != nil {
			return err
		}
		if !jsonOutput {
			fmt.Fprintln(a.Out, "Tunnel closed.")
		}
		return nil
	case waitErr := <-activeTunnel.Done():
		detail := activeTunnel.ErrorOutput()
		if detail != "" {
			return fmt.Errorf("Relay tunnel lost: %s", detail)
		}
		if waitErr != nil {
			return fmt.Errorf("Relay tunnel lost: %w", waitErr)
		}
		return errors.New("Relay tunnel closed unexpectedly")
	}
}

func tunnelDestination(plan ConnectPlan) string {
	if capabilityType(plan) != "ssh" {
		return serviceIdentity(plan)
	}
	return placementName(plan) + ":ssh"
}

func writeTunnelJSON(output io.Writer, event string, plan ConnectPlan, localPort int, sessionID string) error {
	value := struct {
		Event      string  `json:"event"`
		LocalHost  string  `json:"local_host"`
		LocalPort  int     `json:"local_port"`
		Node       string  `json:"node"`
		NodeID     string  `json:"node_id"`
		Resource   string  `json:"resource"`
		ResourceID string  `json:"resource_id"`
		Action     string  `json:"action"`
		SessionID  *string `json:"session_id"`
	}{Event: event, LocalHost: "127.0.0.1", LocalPort: localPort, Node: placementName(plan), NodeID: plan.Placement.NodeID, Resource: plan.Component.Slug, ResourceID: plan.Component.ID, Action: capabilityType(plan)}
	if value.NodeID == "" {
		value.NodeID = plan.Node.ID
	}
	if value.Resource == "" {
		value.Resource = plan.Service.Slug
		if value.Resource == "" {
			value.Resource = plan.Service.Name
		}
	}
	if value.ResourceID == "" {
		value.ResourceID = plan.Service.ID
	}
	if sessionID != "" {
		value.SessionID = &sessionID
	}
	return json.NewEncoder(output).Encode(value)
}
