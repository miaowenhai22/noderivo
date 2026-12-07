package collector

import "github.com/miaonex/noderivo/internal/protocol"

type Collector interface {
	Collect() (protocol.SystemModule, protocol.MetricsModule, protocol.DockerModule, protocol.ServicesModule, protocol.IngressModule)
	CollectInventory() (protocol.Inventory, error)
}
