package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/miaonex/noderivo/internal/protocol"
)

type dockerEndpoint struct {
	port                int
	source, address     string
	webProtocol         string
	declared, listening bool
}

func endpointEvidence(c protocol.Container) []dockerEndpoint {
	byPort := map[int]dockerEndpoint{}
	for _, p := range c.Ports {
		if p.Protocol == "tcp" && p.ContainerPort > 0 && p.ContainerPort <= 65535 {
			byPort[p.ContainerPort] = dockerEndpoint{port: p.ContainerPort, source: "declared", declared: true}
		}
	}
	for _, p := range c.TCPEndpoints {
		if p.Port < 1 || p.Port > 65535 || (p.Source != "declared" && p.Source != "listening") {
			continue
		}
		// Docker's embedded DNS listens on a random port at 127.0.0.11.
		// It belongs to Docker, not the container application.
		if p.Source == "listening" && p.Address == "127.0.0.11" {
			continue
		}
		item := byPort[p.Port]
		item.port = p.Port
		if p.WebProtocol == "http/1.1" {
			item.webProtocol = p.WebProtocol
		}
		if p.Source == "declared" {
			item.declared = true
		}
		if p.Source == "listening" {
			item.listening = true
			if preferListenAddress(item.address, p.Address) {
				item.address = p.Address
			}
		}
		if item.listening {
			item.source = "listening"
		} else {
			item.source = "declared"
		}
		byPort[p.Port] = item
	}
	// Old Agents and PostgreSQL images without EXPOSE continue to provide the
	// qualified 5432 discovery behavior during a staggered rollout.
	if _, ok := byPort[5432]; !ok {
		if _, postgres := discoverPostgres(c); postgres {
			byPort[5432] = dockerEndpoint{port: 5432, source: "inferred"}
		}
	}
	out := make([]dockerEndpoint, 0, len(byPort))
	for _, p := range byPort {
		out = append(out, p)
	}
	return out
}

func preferListenAddress(current, next string) bool {
	if current == "" {
		return true
	}
	if next == "0.0.0.0" && current != "0.0.0.0" {
		return true
	}
	currentIP, nextIP := net.ParseIP(current), net.ParseIP(next)
	if currentIP == nil || nextIP == nil {
		return false
	}
	return (nextIP.IsUnspecified() && !currentIP.IsUnspecified()) || (currentIP.IsLoopback() && !nextIP.IsLoopback())
}

func endpointKey(c protocol.Container, port, replicas int) string {
	if slot := swarmTaskSlot(c); slot != 0 {
		return fmt.Sprintf("tcp:v2:swarm:%s:slot:%d:%d", c.SwarmServiceID, slot, port)
	}
	if c.ComposeProject != "" && c.ComposeService != "" && !c.ComposeOneoff {
		base := "compose:" + c.ComposeProject + ":" + c.ComposeService
		if replicas == 1 {
			return fmt.Sprintf("tcp:v1:%s:%d", base, port)
		}
		if c.ComposeNumber != "" {
			return fmt.Sprintf("tcp:v1:%s:replica:%s:%d", base, c.ComposeNumber, port)
		}
	}
	// Container ID is deliberately conservative for standalone containers and
	// Compose replicas lacking a reliable instance number.
	return fmt.Sprintf("tcp:v1:container:%s:%d", c.ContainerID, port)
}

// A Swarm service ID survives task replacement; the slot keeps replicas
// distinct. An incomplete or inconsistent Docker label set stays on the
// conservative container-ID identity path.
func swarmTaskSlot(c protocol.Container) int {
	if len(c.SwarmServiceID) < 12 || len(c.SwarmServiceID) > 64 || c.SwarmServiceName == "" || c.SwarmTaskID == "" {
		return 0
	}
	for _, value := range []string{c.SwarmServiceID, c.SwarmTaskID} {
		for _, char := range value {
			if !((char >= 'a' && char <= 'z') || (char >= '0' && char <= '9')) {
				return 0
			}
		}
	}
	name := strings.TrimPrefix(c.SwarmTaskName, c.SwarmServiceName+".")
	if name == c.SwarmTaskName || name == "" {
		return 0
	}
	name = strings.TrimSuffix(name, "."+c.SwarmTaskID)
	if strings.Contains(name, ".") {
		return 0
	}
	slot, err := strconv.Atoi(name)
	if err != nil || slot < 1 || slot > 1000000 {
		return 0
	}
	return slot
}

func endpointSlug(nodeID, key string) string {
	hash := sha256.Sum256([]byte(nodeID + ":" + key))
	return "tcp-" + hex.EncodeToString(hash[:12])
}

func endpointTarget(c protocol.Container, port int) (string, string, int) {
	for _, p := range c.Ports {
		if p.Protocol == "tcp" && p.ContainerPort == port && p.HostPort > 0 {
			if ip := net.ParseIP(p.HostIP); ip != nil && ip.IsLoopback() {
				return "host", p.HostIP, p.HostPort
			}
		}
	}
	return "docker", c.Name, port
}

func tcpServiceHint(port int) string {
	switch port {
	case 80, 8000, 8080:
		return "HTTP"
	case 443:
		return "HTTPS"
	case 3306:
		return "MySQL"
	case 5432:
		return "PostgreSQL"
	case 6379:
		return "Redis"
	case 27017:
		return "MongoDB"
	default:
		return ""
	}
}

func reconcileDockerEndpoints(ctx context.Context, tx pgx.Tx, nodeID string, module protocol.DockerModule) error {
	replicas := map[string]int{}
	latestSwarm := map[string]protocol.Container{}
	for _, c := range module.Data.Containers {
		if strings.EqualFold(c.State, "running") && c.ComposeProject != "" && c.ComposeService != "" && !c.ComposeOneoff {
			replicas[c.ComposeProject+"\x00"+c.ComposeService]++
		}
	}
	for _, c := range module.Data.Containers {
		if !strings.EqualFold(c.State, "running") {
			continue
		}
		for _, p := range endpointEvidence(c) {
			key := endpointKey(c, p.port, replicas[c.ComposeProject+"\x00"+c.ComposeService])
			if !strings.HasPrefix(key, "tcp:v2:swarm:") {
				continue
			}
			previous, exists := latestSwarm[key]
			if !exists || c.CreatedAt != nil && (previous.CreatedAt == nil || c.CreatedAt.After(*previous.CreatedAt)) {
				latestSwarm[key] = c
			}
		}
	}
	seen := make([]string, 0)
	uncertain := make([]string, 0)
	containerIDs := make([]string, 0, len(module.Data.Containers))
	for _, c := range module.Data.Containers {
		containerIDs = append(containerIDs, c.ContainerID)
		if !strings.EqualFold(c.State, "running") {
			continue
		}
		if c.EndpointScan != "complete" {
			uncertain = append(uncertain, c.ContainerID)
		}
		count := replicas[c.ComposeProject+"\x00"+c.ComposeService]
		for _, p := range endpointEvidence(c) {
			key := endpointKey(c, p.port, count)
			if latest, ok := latestSwarm[key]; ok && latest.ContainerID != c.ContainerID {
				continue
			}
			candidateKey := key
			kind := "tcp"
			if p.port == 5432 {
				imageMatch, _ := postgresImage(c.Image)
				if imageMatch || strings.EqualFold(c.NoderivoType, "postgres") {
					kind = "postgres"
				}
			}
			targetType, targetHost, targetPort := endpointTarget(c, p.port)
			// A unique old PostgreSQL service keeps its Service/Resource identity.
			// A scaled Compose service is ambiguous under the old key and is never
			// rebound to an arbitrary replica.
			if p.port == 5432 && count <= 1 {
				legacy, legacyMatch := discoverPostgres(c)
				if legacyMatch {
					candidateKey = legacy.Key
				}
				var oldKey string
				err := tx.QueryRow(ctx, `SELECT discovery_key FROM component_placements WHERE node_id=$1 AND discovery_key=$2 AND source='discovery' AND target_type='postgres'`, nodeID, legacy.Key).Scan(&oldKey)
				if err == nil {
					key = oldKey
					kind = "postgres"
				} else if err != pgx.ErrNoRows {
					return err
				}
				if err == pgx.ErrNoRows && legacyMatch {
					var candidateState string
					err = tx.QueryRow(ctx, `SELECT state FROM service_candidates WHERE node_id=$1 AND discovery_key=$2`, nodeID, legacy.Key).Scan(&candidateState)
					if err == nil {
						kind = "postgres"
					} else if err != pgx.ErrNoRows {
						return err
					}
				}
			}
			seen = append(seen, key)
			slug := endpointSlug(nodeID, key)
			name := c.Name
			if c.ComposeService != "" {
				name = c.ComposeProject + "/" + c.ComposeService
			}
			if name == "" {
				name = c.ContainerID[:min(len(c.ContainerID), 12)]
			}
			name = fmt.Sprintf("TCP %s:%d %s", name, p.port, slug[4:12])
			if len(name) > 100 {
				name = name[:100]
			}
			autoName := strings.TrimSpace(c.NoderivoName)
			if autoName == "" {
				autoName = c.Name
			}
			if autoName == "" {
				autoName = "Container"
			}
			autoName = fmt.Sprintf("%s:%d", autoName, p.port)
			if len(autoName) > 100 {
				autoName = autoName[:100]
			}
			status := "RUNNING"
			if strings.EqualFold(c.HealthStatus, "unhealthy") {
				status = "DEGRADED"
			}
			var targetID string
			err := tx.QueryRow(ctx, `SELECT legacy_service_id::text FROM component_placements WHERE node_id=$1 AND discovery_key=$2 AND source='discovery'`, nodeID, key).Scan(&targetID)
			if err != nil && err != pgx.ErrNoRows {
				return err
			}
			if err == pgx.ErrNoRows {
				if strings.HasPrefix(key, "tcp:v2:swarm:") {
					// The first upgraded Agent report proves continuity with the
					// previously discovered *same container and port*. Never
					// rebind by a matching name, port, or old task alone.
					oldKey := fmt.Sprintf("tcp:v1:container:%s:%d", c.ContainerID, p.port)
					var oldID string
					err = tx.QueryRow(ctx, `SELECT legacy_service_id::text FROM component_placements WHERE node_id=$1 AND discovery_key=$2 AND source='discovery' AND runtime_ref=$3 AND endpoint_port=$4 FOR UPDATE`, nodeID, oldKey, c.ContainerID, p.port).Scan(&oldID)
					if err == nil {
						_, err = tx.Exec(ctx, `UPDATE component_placements SET discovery_key=$2,updated_at=now() WHERE legacy_service_id=$1`, oldID, key)
						targetID = oldID
					} else if err != pgx.ErrNoRows {
						return err
					}
				}
			}
			if targetID == "" {
				var resourceID string
				candidateErr := tx.QueryRow(ctx, `SELECT classified_component_id::text FROM service_candidates
					WHERE node_id=$1 AND discovery_key=$2 AND state='CLASSIFIED' AND classified_component_id IS NOT NULL`, nodeID, candidateKey).Scan(&resourceID)
				if candidateErr != nil && candidateErr != pgx.ErrNoRows {
					return candidateErr
				}
				if candidateErr == pgx.ErrNoRows {
					err = tx.QueryRow(ctx, `WITH new_id AS (SELECT gen_random_uuid() AS id)
						INSERT INTO components(id,slug,name,kind,status,source,legacy_service_id,workspace_id,managed_at,auto_discovered)
						SELECT new_id.id,$2,$3,$4,$5,'discovery',new_id.id,n.workspace_id,now(),true
						FROM new_id,nodes n WHERE n.id=$1 RETURNING id::text`, nodeID, slug, name, kind, status).Scan(&resourceID)
					if err != nil {
						return err
					}
					targetID = resourceID
				} else {
					err = tx.QueryRow(ctx, `SELECT gen_random_uuid()::text`).Scan(&targetID)
					if err != nil {
						return err
					}
				}
				_, err = tx.Exec(ctx, `INSERT INTO component_placements
					(component_id,node_id,runtime_type,runtime_ref,endpoint_type,endpoint_host,endpoint_port,status,source,legacy_service_id,target_type,discovery_key,internal_host,internal_port)
					VALUES($1,$2,'docker',$3,$4,$5,$6,$7,'discovery',$8,$9,$10,$11,$12)`, resourceID, nodeID, c.ContainerID, targetType, targetHost, targetPort, status, targetID, kind, key, c.Name, p.port)
				if err == nil {
					_, err = tx.Exec(ctx, `INSERT INTO component_capabilities(component_id,type,status,legacy_service_id)
						VALUES($1,$2,CASE WHEN $3 IN ('RUNNING','UNKNOWN') THEN 'AVAILABLE' ELSE 'UNAVAILABLE' END,$4)
						ON CONFLICT(component_id,type) DO UPDATE SET status=EXCLUDED.status,updated_at=now()`, resourceID, kind, status, targetID)
				}
			} else {
				_, err = tx.Exec(ctx, `UPDATE component_placements SET status=$2,runtime_ref=$3,endpoint_type=$4,endpoint_host=$5,endpoint_port=$6,internal_host=$7,internal_port=$8,updated_at=now()
					WHERE legacy_service_id=$1 AND (status,runtime_ref,endpoint_type,endpoint_host,endpoint_port,internal_host,internal_port) IS DISTINCT FROM ($2,$3,$4,$5,$6,$7,$8)`, targetID, status, c.ContainerID, targetType, targetHost, targetPort, c.Name, p.port)
			}
			if err != nil {
				return err
			}
			// Runtime target updates and Resource presentation remain separate.
			_, err = tx.Exec(ctx, `UPDATE components SET archived_at=CASE WHEN managed_at IS NOT NULL THEN NULL ELSE archived_at END,
				managed_at=CASE WHEN archived_at IS NULL THEN COALESCE(managed_at,now()) ELSE managed_at END,
				auto_discovered=CASE WHEN managed_at IS NULL AND archived_at IS NULL THEN true ELSE auto_discovered END,
				slug=CASE WHEN managed_at IS NULL AND archived_at IS NULL THEN $2 ELSE slug END,
				container_name=$3,container_image=$4,container_network_mode=NULLIF($5,''),compose_project=NULLIF($6,''),compose_service=NULLIF($7,''),tcp_port=$8,service_hint=NULLIF($9,''),web_protocol=NULLIF($16,''),
				endpoint_source=$10,endpoint_declared=$11,endpoint_listening=$12,listen_address=NULLIF($13,''),discovery_state='CURRENT',last_discovered_at=now(),
				name=CASE WHEN $14 AND NOT user_renamed THEN $15 ELSE name END
				WHERE id=(SELECT component_id FROM component_placements WHERE legacy_service_id=$1)`, targetID, slug, c.Name, c.Image, c.NetworkMode, c.ComposeProject, c.ComposeService, p.port, tcpServiceHint(p.port), p.source, p.declared, p.listening, p.address, strings.HasPrefix(key, "tcp:v1:") || strings.HasPrefix(key, "tcp:v2:"), autoName, p.webProtocol)
			if err != nil {
				return err
			}
			if kind == "postgres" {
				// Existing ignored decisions become hidden resources. Classified
				// candidates and their association remain untouched.
				if _, err = tx.Exec(ctx, `UPDATE components SET hidden=true WHERE id=(SELECT component_id FROM component_placements WHERE legacy_service_id=$1)
					AND EXISTS(SELECT 1 FROM service_candidates WHERE node_id=$2 AND discovery_key=$3 AND state='IGNORED')`, targetID, nodeID, candidateKey); err != nil {
					return err
				}
				if _, err = tx.Exec(ctx, `UPDATE service_candidates SET state='CLASSIFIED',classified_component_id=(SELECT component_id FROM component_placements WHERE legacy_service_id=$1),classified_at=COALESCE(classified_at,now())
					WHERE node_id=$2 AND discovery_key=$3 AND state IN ('PENDING','IGNORED')`, targetID, nodeID, candidateKey); err != nil {
					return err
				}
			}
		}
	}
	if !module.Complete {
		return nil
	}
	// An unavailable LISTEN read cannot prove that an unexposed endpoint has
	// disappeared. A missing/stopped container or a complete scan can.
	_, err := tx.Exec(ctx, `UPDATE component_placements SET status=CASE WHEN runtime_ref=ANY($3::text[]) THEN 'UNKNOWN' ELSE 'STOPPED' END,updated_at=now()
		WHERE node_id=$1 AND source='discovery' AND runtime_type='docker' AND discovery_key IS NOT NULL AND NOT (discovery_key=ANY($2::text[]))
		AND status IS DISTINCT FROM CASE WHEN runtime_ref=ANY($3::text[]) THEN 'UNKNOWN' ELSE 'STOPPED' END`, nodeID, seen, uncertain)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE components c SET discovery_state='MISSING' FROM component_placements p
		WHERE c.id=p.component_id AND p.node_id=$1 AND p.source='discovery' AND p.runtime_type='docker' AND p.discovery_key IS NOT NULL
		AND NOT (p.discovery_key=ANY($2::text[])) AND NOT (p.runtime_ref=ANY($3::text[])) AND NOT (p.runtime_ref=ANY($4::text[])) AND c.discovery_state<>'MISSING'`, nodeID, seen, uncertain, containerIDs)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE components c SET discovery_state='CURRENT' FROM component_placements p
		WHERE c.id=p.component_id AND p.node_id=$1 AND p.source='discovery' AND p.runtime_type='docker'
		AND p.runtime_ref=ANY($2::text[]) AND c.discovery_state='MISSING'`, nodeID, containerIDs)
	if err != nil {
		return err
	}
	// The container can still exist while stopped or while its endpoint scan is
	// incomplete. Only a complete Docker inventory proves that it was removed.
	// Keep managed_at and every dependent row so the same trusted discovery key
	// can reactivate the Resource without losing its Profile or audit identity.
	_, err = tx.Exec(ctx, `UPDATE components c SET archived_at=now(),discovery_state='MISSING',updated_at=now()
		WHERE c.managed_at IS NOT NULL AND c.archived_at IS NULL
		AND EXISTS (SELECT 1 FROM component_placements p WHERE p.component_id=c.id AND p.node_id=$1
			AND p.source='discovery' AND p.runtime_type='docker' AND p.discovery_key IS NOT NULL)
		AND NOT EXISTS (SELECT 1 FROM component_placements p WHERE p.component_id=c.id
			AND (p.node_id<>$1 OR p.source<>'discovery' OR p.runtime_type<>'docker'
				OR p.discovery_key IS NULL OR p.runtime_ref IS NULL OR p.runtime_ref=ANY($2::text[])))`, nodeID, containerIDs)
	return err
}
