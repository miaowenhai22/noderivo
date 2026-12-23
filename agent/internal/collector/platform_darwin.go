package collector

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

type Darwin struct{}

func New(string, ...string) Collector { return &Darwin{} }

func macOutput(path string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func macSystem() (*protocol.SystemInfo, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	mem, err := strconv.ParseInt(macOutput("/usr/sbin/sysctl", "-n", "hw.memsize"), 10, 64)
	version := macOutput("/usr/bin/sw_vers", "-productVersion")
	if err != nil || mem <= 0 || version == "" {
		return nil, errors.New("macOS system information unavailable")
	}
	return &protocol.SystemInfo{
		Hostname: host, OS: "macOS", OSVersion: version, Architecture: runtime.GOARCH,
		CPUCores: runtime.NumCPU(), MemoryTotal: mem,
	}, nil
}

func (*Darwin) CollectInventory() (protocol.Inventory, error) {
	system, err := macSystem()
	if err != nil {
		return protocol.Inventory{}, err
	}
	routes := map[string]bool{}
	for _, family := range []string{"-inet", "-inet6"} {
		for _, line := range strings.Split(macOutput("/sbin/route", "-n", "get", family, "default"), "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "interface:" {
				routes[fields[1]] = true
			}
		}
	}
	interfaces, err := collectNetworkInterfaces(routes)
	if err != nil {
		return protocol.Inventory{}, err
	}
	return protocol.Inventory{
		Hostname: system.Hostname, OS: system.OS, OSVersion: system.OSVersion,
		Architecture: system.Architecture, CPUCores: system.CPUCores, MemoryTotal: system.MemoryTotal,
		Interfaces: interfaces, PrimaryLocalAddress: primaryLocalAddress(interfaces),
	}, nil
}

func (*Darwin) Collect() (protocol.SystemModule, protocol.MetricsModule, protocol.DockerModule, protocol.ServicesModule, protocol.IngressModule) {
	info, err := macSystem()
	system := protocol.SystemModule{Data: info}
	if err != nil {
		system.ErrorCode = "SYSTEM_READ_FAILED"
	} else {
		system.Success, system.Complete = true, true
	}
	// Never report a complete empty snapshot for modules we cannot observe.
	state := protocol.ModuleState{ErrorCode: "UNSUPPORTED_OS"}
	return system, protocol.MetricsModule{ModuleState: state}, protocol.DockerModule{ModuleState: state},
		protocol.ServicesModule{ModuleState: state}, protocol.IngressModule{ModuleState: state}
}
