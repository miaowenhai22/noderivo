//go:build !linux && !darwin

package collector

import (
	"fmt"

	"github.com/miaonex/noderivo/internal/protocol"
)

type Unsupported struct{}

func New(string, ...string) Collector { return &Unsupported{} }
func (*Unsupported) Collect() (protocol.SystemModule, protocol.MetricsModule, protocol.DockerModule, protocol.ServicesModule, protocol.IngressModule) {
	state := protocol.ModuleState{Success: false, Complete: false, ErrorCode: "UNSUPPORTED_OS"}
	return protocol.SystemModule{ModuleState: state}, protocol.MetricsModule{ModuleState: state}, protocol.DockerModule{ModuleState: state}, protocol.ServicesModule{ModuleState: state}, protocol.IngressModule{ModuleState: state}
}
func (*Unsupported) CollectInventory() (protocol.Inventory, error) {
	return protocol.Inventory{}, fmt.Errorf("inventory is unsupported on this operating system")
}
