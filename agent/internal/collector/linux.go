//go:build linux

package collector

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/miaonex/noderivo/agent/internal/endpoint"
	"github.com/miaonex/noderivo/agent/internal/hostports"
	"github.com/miaonex/noderivo/internal/protocol"
)

type cpuTimes struct{ total, idle uint64 }
type Linux struct {
	previous      *cpuTimes
	dockerSocket  string
	netnsSocket   string
	httpProbes    map[string]httpProbeResult
	ingressProbes map[string]ingressProbeCache
}

func New(dockerSocket string, netnsSocket ...string) Collector {
	ns := ""
	if len(netnsSocket) > 0 {
		ns = netnsSocket[0]
	}
	return &Linux{dockerSocket: dockerSocket, netnsSocket: ns, httpProbes: make(map[string]httpProbeResult), ingressProbes: make(map[string]ingressProbeCache)}
}

func (c *Linux) Collect() (protocol.SystemModule, protocol.MetricsModule, protocol.DockerModule, protocol.ServicesModule, protocol.IngressModule) {
	system, systemErr := collectSystem()
	metrics, currentCPU, metricsErr := collectMetrics(c.previous)
	c.previous = currentCPU
	sm := protocol.SystemModule{ModuleState: protocol.ModuleState{Success: systemErr == nil, Complete: systemErr == nil}, Data: system}
	mm := protocol.MetricsModule{ModuleState: protocol.ModuleState{Success: metricsErr == nil, Complete: metricsErr == nil}, Data: metrics}
	if systemErr != nil {
		sm.ErrorCode = "SYSTEM_READ_FAILED"
		sm.Data = nil
	}
	if metricsErr != nil {
		mm.ErrorCode = "METRICS_READ_FAILED"
		mm.Data = nil
	}
	docker := collectDockerWithProbes(c.dockerSocket, c.httpProbes)
	services := collectSystemServices()
	if listeners, err := hostports.Scan(); err == nil && services.Data != nil {
		services.Data.HostTCP = listeners
		services.Data.HostTCPComplete = true
	}
	caddy := collectCaddyIngress()
	gateway := collectHAProxyIngress()
	ingress := protocol.IngressModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}}
	ingress.Sources = []protocol.IngressSource{ingressHostSource("caddy", caddy), ingressHostSource("haproxy", gateway), collectHostNginxIngress()}
	ingress.Sources = append(ingress.Sources, collectDockerIngress(c.dockerSocket, docker)...)
	for i := range ingress.Sources {
		consolidateIngressRoutes(&ingress.Sources[i])
	}
	probeIngressTLS(ingress.Sources, docker, endpoint.Dialer{DockerSocket: c.dockerSocket, NetNSSocket: c.netnsSocket, Timeout: 5 * time.Second}, c.ingressProbes)
	return sm, mm, docker, services, ingress
}

func ingressHostSource(name string, module protocol.IngressModule) protocol.IngressSource {
	source := protocol.IngressSource{Source: name, Instance: "host", Status: "failed", ErrorCode: module.ErrorCode}
	if module.Success && module.Data != nil {
		source.Status = "complete"
		if !module.Complete {
			source.Status = "partial"
		}
		source.ErrorCode = ""
		source.Routes = module.Data.Routes
	}
	return source
}

func collectSystemServices() protocol.ServicesModule {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "systemctl", "list-units", "--type=service", "--state=running", "--no-legend", "--plain", "--no-pager").Output()
	if err != nil {
		return protocol.ServicesModule{ModuleState: protocol.ModuleState{ErrorCode: "SYSTEMD_READ_FAILED"}}
	}
	items := make([]protocol.SystemService, 0)
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || !strings.HasSuffix(fields[0], ".service") {
			continue
		}
		items = append(items, protocol.SystemService{Name: strings.TrimSuffix(fields[0], ".service"), State: fields[3]})
	}
	return protocol.ServicesModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.ServicesSnapshot{Items: items}}
}

func collectSystem() (*protocol.SystemInfo, error) {
	hostname, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	mem, err := memInfo()
	if err != nil {
		return nil, err
	}
	osName, osVersion := readOSRelease()
	return &protocol.SystemInfo{Hostname: hostname, OS: osName, OSVersion: osVersion, Architecture: runtime.GOARCH, CPUCores: runtime.NumCPU(), MemoryTotal: mem["MemTotal"]}, nil
}

func collectMetrics(previous *cpuTimes) (*protocol.Metrics, *cpuTimes, error) {
	mem, err := memInfo()
	if err != nil {
		return nil, nil, err
	}
	current, err := readCPU()
	if err != nil {
		return nil, nil, err
	}
	var usage *float64
	if previous != nil && current.total > previous.total {
		value := float64((current.total-previous.total)-(current.idle-previous.idle)) / float64(current.total-previous.total) * 100
		usage = &value
	}
	loads, err := readNumbers("/proc/loadavg", 3)
	if err != nil {
		return nil, current, err
	}
	uptime, err := readNumbers("/proc/uptime", 1)
	if err != nil {
		return nil, current, err
	}
	disks, err := readDisks()
	if err != nil {
		return nil, current, err
	}
	total, available := mem["MemTotal"], mem["MemAvailable"]
	used := total - available
	percent := float64(0)
	if total > 0 {
		percent = float64(used) / float64(total) * 100
	}
	return &protocol.Metrics{CPUUsagePercent: usage, MemoryTotal: total, MemoryAvailable: available, MemoryUsed: used, MemoryUsagePercent: percent, Disks: disks, Load1: loads[0], Load5: loads[1], Load15: loads[2], UptimeSeconds: int64(uptime[0])}, current, nil
}

func memInfo() (map[string]int64, error) {
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	values := map[string]int64{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 {
			n, _ := strconv.ParseInt(fields[1], 10, 64)
			values[strings.TrimSuffix(fields[0], ":")] = n * 1024
		}
	}
	if values["MemTotal"] == 0 {
		return nil, fmt.Errorf("MemTotal missing")
	}
	return values, scanner.Err()
}

func readCPU() (*cpuTimes, error) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(strings.SplitN(string(data), "\n", 2)[0])
	if len(fields) < 5 || fields[0] != "cpu" {
		return nil, fmt.Errorf("invalid proc stat")
	}
	var total uint64
	nums := make([]uint64, 0, len(fields)-1)
	for _, raw := range fields[1:] {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return nil, err
		}
		nums = append(nums, n)
		total += n
	}
	idle := nums[3]
	if len(nums) > 4 {
		idle += nums[4]
	}
	return &cpuTimes{total: total, idle: idle}, nil
}

func readNumbers(path string, count int) ([]float64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(string(data))
	if len(fields) < count {
		return nil, fmt.Errorf("not enough fields in %s", path)
	}
	out := make([]float64, count)
	for i := range count {
		out[i], err = strconv.ParseFloat(fields[i], 64)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func readOSRelease() (string, string) {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "Linux", ""
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = strings.Trim(value, "\"")
		}
	}
	name := values["NAME"]
	if name == "" {
		name = "Linux"
	}
	return name, values["VERSION_ID"]
}

func readDisks() ([]protocol.Disk, error) {
	file, err := os.Open("/proc/self/mounts")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	excluded := map[string]bool{"proc": true, "sysfs": true, "tmpfs": true, "devtmpfs": true, "devpts": true, "cgroup": true, "cgroup2": true, "overlay": true, "squashfs": true, "tracefs": true, "securityfs": true, "pstore": true, "debugfs": true, "configfs": true, "fusectl": true, "mqueue": true}
	seen := map[uint64]bool{}
	out := []protocol.Disk{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		f := strings.Fields(scanner.Text())
		if len(f) < 3 || excluded[f[2]] {
			continue
		}
		mount := strings.ReplaceAll(f[1], "\\040", " ")
		var st syscall.Statfs_t
		if syscall.Statfs(mount, &st) != nil {
			continue
		}
		device := uint64(st.Fsid.X__val[0])<<32 | uint64(uint32(st.Fsid.X__val[1]))
		if seen[device] {
			continue
		}
		seen[device] = true
		total := int64(st.Blocks) * int64(st.Bsize)
		available := int64(st.Bavail) * int64(st.Bsize)
		used := total - available
		percent := float64(0)
		if total > 0 {
			percent = float64(used) / float64(total) * 100
		}
		out = append(out, protocol.Disk{MountPoint: mount, Filesystem: f[0], Total: total, Used: used, Available: available, UsagePercent: percent})
	}
	return out, scanner.Err()
}
