package store

import (
	"testing"

	"github.com/miaonex/noderivo/internal/protocol"
)

func TestDiscoverPostgresFromDockerMetadata(t *testing.T) {
	tests := []struct {
		name          string
		container     protocol.Container
		want          bool
		endpointType  string
		endpointHost  string
		endpointPort  int
		serviceName   string
		serviceStatus string
	}{
		{
			name:      "official image on internal network",
			container: protocol.Container{ContainerID: "1234567890abcdef", Name: "sample-postgresql-1", Image: "postgres:17-alpine", State: "running", ComposeProject: "sample-postgresql", ComposeService: "postgres"},
			want:      true, endpointType: "docker", endpointHost: "sample-postgresql-1", endpointPort: 5432, serviceName: "postgres", serviceStatus: "RUNNING",
		},
		{
			name:      "safe loopback publication",
			container: protocol.Container{ContainerID: "2234567890abcdef", Name: "pg-main", Image: "postgres:16", State: "running", Ports: []protocol.Port{{Protocol: "tcp", ContainerPort: 5432, HostIP: "127.0.0.1", HostPort: 15432}}},
			want:      true, endpointType: "host", endpointHost: "127.0.0.1", endpointPort: 15432, serviceName: "pg-main", serviceStatus: "RUNNING",
		},
		{
			name:      "public publication is not selected",
			container: protocol.Container{ContainerID: "3234567890abcdef", Name: "pg-public", Image: "postgres:15", State: "running", Ports: []protocol.Port{{Protocol: "tcp", ContainerPort: 5432, HostIP: "0.0.0.0", HostPort: 5432}}},
			want:      true, endpointType: "docker", endpointHost: "pg-public", endpointPort: 5432, serviceName: "pg-public", serviceStatus: "RUNNING",
		},
		{
			name:      "explicit label",
			container: protocol.Container{ContainerID: "4234567890abcdef", Name: "custom-db", Image: "company/database:v1", State: "exited", NoderivoType: "postgres", NoderivoName: "orders-db"},
			want:      true, endpointType: "docker", endpointHost: "custom-db", endpointPort: 5432, serviceName: "orders-db", serviceStatus: "STOPPED",
		},
		{
			name:      "unrelated container",
			container: protocol.Container{ContainerID: "5234567890abcdef", Name: "web", Image: "nginx:latest", State: "running"},
			want:      false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service, ok := discoverPostgres(tt.container)
			if ok != tt.want {
				t.Fatalf("discovered=%v, want %v", ok, tt.want)
			}
			if !ok {
				return
			}
			if service.EndpointType != tt.endpointType || service.EndpointHost != tt.endpointHost || service.EndpointPort != tt.endpointPort || service.Name != tt.serviceName || service.Status != tt.serviceStatus {
				t.Fatalf("unexpected service: %#v", service)
			}
		})
	}
}

func TestPostgresImage(t *testing.T) {
	for _, test := range []struct {
		image, version string
		match          bool
	}{
		{"postgres:17-alpine", "17", true},
		{"registry.example.com/team/postgres:16", "16", true},
		{"bitnami/postgresql:17.6.0", "17.6.0", true},
		{"nginx:latest", "latest", false},
	} {
		match, version := postgresImage(test.image)
		if match != test.match || version != test.version {
			t.Errorf("postgresImage(%q)=(%v,%q), want (%v,%q)", test.image, match, version, test.match, test.version)
		}
	}
}
