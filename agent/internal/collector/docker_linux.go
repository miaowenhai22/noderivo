//go:build linux

package collector

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/miaonex/noderivo/agent/internal/proxy"
	"github.com/miaonex/noderivo/internal/protocol"
)

type dockerListItem struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	State   string            `json:"State"`
	Status  string            `json:"Status"`
	Created int64             `json:"Created"`
	Labels  map[string]string `json:"Labels"`
	Ports   []struct {
		IP          string `json:"IP"`
		PrivatePort int    `json:"PrivatePort"`
		PublicPort  int    `json:"PublicPort"`
		Type        string `json:"Type"`
	} `json:"Ports"`
}
type dockerInspect struct {
	Config struct {
		Entrypoint []string `json:"Entrypoint"`
		Cmd        []string `json:"Cmd"`
	} `json:"Config"`
	RestartCount int `json:"RestartCount"`
	HostConfig   struct {
		NetworkMode   string `json:"NetworkMode"`
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
	} `json:"HostConfig"`
	State struct {
		Status     string `json:"Status"`
		Running    bool   `json:"Running"`
		Pid        int    `json:"Pid"`
		ExitCode   int    `json:"ExitCode"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
		Health     *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
}

type dockerAPIError struct{ status int }

func (e dockerAPIError) Error() string { return fmt.Sprintf("docker status %d", e.status) }

func collectDocker(socket string) protocol.DockerModule {
	return collectDockerWithProbes(socket, nil)
}

type httpProbeResult struct {
	protocol string
	checked  time.Time
}

func collectDockerWithProbes(socket string, probes map[string]httpProbeResult) protocol.DockerModule {
	if _, err := os.Stat(socket); err != nil {
		code := "DOCKER_UNAVAILABLE"
		if errors.Is(err, os.ErrNotExist) {
			code = "DOCKER_NOT_FOUND"
		} else if errors.Is(err, os.ErrPermission) {
			code = "DOCKER_PERMISSION_DENIED"
		}
		return protocol.DockerModule{ModuleState: protocol.ModuleState{ErrorCode: code}}
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socket)
	}}
	client := &http.Client{Transport: transport, Timeout: 8 * time.Second}
	defer transport.CloseIdleConnections()
	var listed []dockerListItem
	if err := dockerGet(client, "/containers/json?all=1", &listed); err != nil {
		code := "DOCKER_API_FAILED"
		var apiErr dockerAPIError
		if errors.As(err, &apiErr) && (apiErr.status == http.StatusBadRequest || apiErr.status == http.StatusNotFound) {
			code = "DOCKER_API_INCOMPATIBLE"
		} else if errors.Is(err, os.ErrPermission) {
			code = "DOCKER_PERMISSION_DENIED"
		}
		return protocol.DockerModule{ModuleState: protocol.ModuleState{ErrorCode: code}}
	}
	containers := make([]protocol.Container, 0, len(listed))
	for _, item := range listed {
		container := protocol.Container{ContainerID: item.ID, Name: dockerName(item.Names), Image: item.Image, State: item.State, Status: item.Status, ComposeProject: item.Labels["com.docker.compose.project"], ComposeService: item.Labels["com.docker.compose.service"], ComposeNumber: item.Labels["com.docker.compose.container-number"], ComposeWorkingDir: item.Labels["com.docker.compose.project.working_dir"], ComposeOneoff: strings.EqualFold(item.Labels["com.docker.compose.oneoff"], "True"), SwarmServiceID: item.Labels["com.docker.swarm.service.id"], SwarmServiceName: item.Labels["com.docker.swarm.service.name"], SwarmTaskID: item.Labels["com.docker.swarm.task.id"], SwarmTaskName: item.Labels["com.docker.swarm.task.name"], NoderivoName: item.Labels["noderivo.name"], NoderivoType: item.Labels["noderivo.type"]}
		created := time.Unix(item.Created, 0).UTC()
		container.CreatedAt = &created
		for _, p := range item.Ports {
			container.Ports = append(container.Ports, protocol.Port{Protocol: p.Type, ContainerPort: p.PrivatePort, HostIP: p.IP, HostPort: p.PublicPort})
			if p.Type == "tcp" && p.PrivatePort > 0 && p.PrivatePort <= 65535 {
				container.TCPEndpoints = append(container.TCPEndpoints, protocol.TCPEndpoint{Port: p.PrivatePort, Source: "declared"})
			}
		}
		var inspected dockerInspect
		if err := dockerGet(client, "/containers/"+url.PathEscape(item.ID)+"/json", &inspected); err != nil {
			container.DetailsComplete = false
		} else {
			container.DetailsComplete = true
			container.ProxyKind = proxyExecutableKind(inspected.Config.Entrypoint, inspected.Config.Cmd)
			container.ProxyConfigPath = proxyConfigPath(container.ProxyKind, inspected.Config.Entrypoint, inspected.Config.Cmd)
			container.NetworkMode = inspected.HostConfig.NetworkMode
			container.RestartPolicy = inspected.HostConfig.RestartPolicy.Name
			container.RestartCount = inspected.RestartCount
			container.State = inspected.State.Status
			exit := inspected.State.ExitCode
			container.ExitCode = &exit
			container.StartedAt = parseDockerTime(inspected.State.StartedAt)
			container.FinishedAt = parseDockerTime(inspected.State.FinishedAt)
			if inspected.State.Health != nil {
				container.HealthStatus = inspected.State.Health.Status
			}
			if inspected.State.Running && inspected.State.Pid > 0 && inspected.HostConfig.NetworkMode != "host" && !strings.HasPrefix(inspected.HostConfig.NetworkMode, "container:") {
				if endpoints, err := collectTCPListeners(inspected.State.Pid); err == nil {
					if len(container.TCPEndpoints)+len(endpoints) <= 256 {
						container.TCPEndpoints = append(container.TCPEndpoints, endpoints...)
						container.EndpointScan = "complete"
					} else {
						container.EndpointScan = "unavailable"
					}
				} else {
					container.EndpointScan = "unavailable"
				}
			} else {
				container.EndpointScan = "unsupported"
			}
		}
		containers = append(containers, container)
	}
	// Bounded, read-only probes use the same Docker-derived destination as
	// Tunnel. No port or address is taken from a browser request. Cache both
	// successes and failures to avoid touching services on every Agent report.
	if probes != nil {
		remaining := 8
		now := time.Now()
		for i := range containers {
			c := &containers[i]
			if !strings.EqualFold(c.State, "running") || !c.DetailsComplete {
				continue
			}
			seenPorts := map[int]string{}
			for _, ep := range c.TCPEndpoints {
				if ep.Port < 1 || ep.Port > 65535 || ep.Source != "declared" && ep.Source != "listening" || ep.Address == "127.0.0.11" {
					continue
				}
				key := fmt.Sprintf("%s:%d", c.ContainerID, ep.Port)
				result, cached := probes[key]
				if !cached || now.Sub(result.checked) >= 30*time.Minute {
					if remaining == 0 {
						continue
					}
					remaining--
					result = httpProbeResult{protocol: probeContainerHTTP(socket, c.ContainerID, ep.Port), checked: now}
					probes[key] = result
				}
				seenPorts[ep.Port] = result.protocol
			}
			for j := range c.TCPEndpoints {
				c.TCPEndpoints[j].WebProtocol = seenPorts[c.TCPEndpoints[j].Port]
			}
		}
		for key, result := range probes {
			if now.Sub(result.checked) > time.Hour {
				delete(probes, key)
			}
		}
	}
	// A successful /containers/json?all=1 response is a complete identity list.
	// Individual inspect failures are represented by DetailsComplete and must not
	// prevent the server from confirming removals or erase older detail fields.
	snapshot := &protocol.DockerSnapshot{Containers: containers}
	collectSwarmServices(client, snapshot)
	return protocol.DockerModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: snapshot}
}

// Worker daemons cannot list cluster services. A failed manager read leaves
// SwarmComplete false, so the server never treats an unavailable list as empty.
func collectSwarmServices(client *http.Client, snapshot *protocol.DockerSnapshot) {
	var services []struct {
		ID            string `json:"ID"`
		ServiceStatus *struct {
			DesiredTasks int `json:"DesiredTasks"`
			RunningTasks int `json:"RunningTasks"`
		} `json:"ServiceStatus"`
		Spec struct {
			Name string `json:"Name"`
			Mode struct {
				Replicated *struct{} `json:"Replicated"`
				Global     *struct{} `json:"Global"`
			} `json:"Mode"`
		} `json:"Spec"`
	}
	if err := dockerGet(client, "/services?status=true", &services); err != nil {
		return
	}
	current := make([]protocol.SwarmService, 0, len(services))
	for _, service := range services {
		if service.Spec.Mode.Replicated == nil && service.Spec.Mode.Global == nil {
			continue
		}
		// Without ServiceStatus, Global expected count cannot be inferred from
		// existing tasks: an entirely missing task would look like 0/0.
		if service.ID == "" || service.Spec.Name == "" || service.ServiceStatus == nil {
			return
		}
		current = append(current, protocol.SwarmService{ID: service.ID, Name: service.Spec.Name, Desired: service.ServiceStatus.DesiredTasks, Running: service.ServiceStatus.RunningTasks})
	}
	snapshot.SwarmServices = current
	snapshot.SwarmComplete = true
}

func probeContainerHTTP(socket, containerID string, port int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	conn, err := proxy.DialDocker(ctx, socket, containerID, port)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(750 * time.Millisecond))
	if _, err = io.WriteString(conn, "HEAD / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		return ""
	}
	var first [9]byte
	if _, err = io.ReadFull(conn, first[:]); err == nil && string(first[:]) == "HTTP/1.1 " {
		return "http/1.1"
	}
	return ""
}

func collectTCPListeners(pid int) ([]protocol.TCPEndpoint, error) {
	result := make([]protocol.TCPEndpoint, 0)
	readAny := false
	for _, family := range []string{"tcp", "tcp6"} {
		file, err := os.Open(fmt.Sprintf("/proc/%d/net/%s", pid, family))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		readAny = true
		scan := bufio.NewScanner(file)
		for scan.Scan() {
			fields := strings.Fields(scan.Text())
			if len(fields) < 4 || fields[3] != "0A" {
				continue
			}
			parts := strings.SplitN(fields[1], ":", 2)
			if len(parts) != 2 {
				continue
			}
			port, err := strconv.ParseUint(parts[1], 16, 16)
			if err != nil || port == 0 {
				continue
			}
			address, ok := procTCPAddress(parts[0])
			if ok {
				result = append(result, protocol.TCPEndpoint{Port: int(port), Source: "listening", Address: address})
			}
		}
		err = scan.Err()
		_ = file.Close()
		if err != nil {
			return nil, err
		}
	}
	if !readAny {
		return nil, os.ErrNotExist
	}
	return result, nil
}

func procTCPAddress(raw string) (string, bool) {
	bytes, err := hex.DecodeString(raw)
	if err != nil || (len(bytes) != 4 && len(bytes) != 16) {
		return "", false
	}
	for i := 0; i < len(bytes); i += 4 {
		bytes[i], bytes[i+3] = bytes[i+3], bytes[i]
		bytes[i+1], bytes[i+2] = bytes[i+2], bytes[i+1]
	}
	return net.IP(bytes).String(), true
}

func dockerGet(client *http.Client, path string, dst any) error {
	req, _ := http.NewRequest(http.MethodGet, "http://docker"+path, nil)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return dockerAPIError{status: resp.StatusCode}
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}
func dockerName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return strings.TrimPrefix(names[0], "/")
}
func parseDockerTime(raw string) *time.Time {
	if raw == "" || strings.HasPrefix(raw, "0001-") {
		return nil
	}
	value, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil
	}
	return &value
}
