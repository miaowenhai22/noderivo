//go:build linux

package collector

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/miaonex/noderivo/internal/protocol"
)

func (c *Linux) CollectInventory() (protocol.Inventory, error) {
	system, err := collectSystem()
	if err != nil {
		return protocol.Inventory{}, err
	}
	interfaces, err := collectNetworkInterfaces(linuxDefaultRouteInterfaces())
	if err != nil {
		return protocol.Inventory{}, err
	}
	machineID := ""
	if data, readErr := os.ReadFile("/etc/machine-id"); readErr == nil {
		candidate := strings.TrimSpace(string(data))
		if len(candidate) <= 128 {
			machineID = candidate
		}
	}
	return protocol.Inventory{
		Hostname: system.Hostname, MachineID: machineID, OS: system.OS,
		OSVersion: system.OSVersion, Architecture: runtime.GOARCH,
		CPUCores: system.CPUCores, MemoryTotal: system.MemoryTotal,
		Interfaces: interfaces, PrimaryLocalAddress: primaryLocalAddress(interfaces),
	}, nil
}

func linuxDefaultRouteInterfaces() map[string]bool {
	result := map[string]bool{}
	if file, err := os.Open("/proc/net/route"); err == nil {
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) >= 4 && fields[1] == "00000000" && usableRouteFlags(fields[3]) {
				result[fields[0]] = true
			}
		}
		_ = file.Close()
	}
	if file, err := os.Open("/proc/net/ipv6_route"); err == nil {
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) >= 10 && fields[0] == strings.Repeat("0", 32) && fields[1] == "00" && usableRouteFlags(fields[8]) {
				result[fields[len(fields)-1]] = true
			}
		}
		_ = file.Close()
	}
	return result
}

func usableRouteFlags(raw string) bool {
	flags, err := strconv.ParseUint(raw, 16, 32)
	return err == nil && flags&0x1 != 0 && flags&0x200 == 0
}
