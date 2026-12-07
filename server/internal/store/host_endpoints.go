package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/miaonex/noderivo/internal/protocol"
)

// reconcileHostEndpoints gives each observed socket its own Resource identity.
// A replacement listener on the same port cannot inherit an old HTTP Profile.
func reconcileHostEndpoints(ctx context.Context, tx pgx.Tx, nodeID string, snapshot *protocol.ServicesSnapshot) error {
	if snapshot == nil || !snapshot.HostTCPComplete {
		return nil
	}
	seen := make([]string, 0, len(snapshot.HostTCP))
	for _, listener := range snapshot.HostTCP {
		ip := net.ParseIP(listener.Address)
		if ip == nil || (!ip.IsLoopback() && !ip.IsUnspecified()) || listener.Port < 1 || listener.Port > 65535 {
			return fmt.Errorf("invalid host listener")
		}
		if _, err := strconv.ParseUint(listener.Inode, 10, 64); err != nil {
			return err
		}
		target := "::1"
		if ip.To4() != nil {
			target = "127.0.0.1"
		}
		ref := "socket:" + listener.Inode
		var serviceID, resourceID, key string
		err := tx.QueryRow(ctx, `SELECT p.legacy_service_id::text,p.component_id::text,p.discovery_key FROM component_placements p JOIN components c ON c.id=p.component_id
			WHERE p.node_id=$1 AND p.source='discovery' AND p.runtime_type='systemd' AND p.runtime_ref=$2
			AND p.endpoint_type='host' AND p.endpoint_host=$3 AND p.endpoint_port=$4 AND c.archived_at IS NULL FOR UPDATE`, nodeID, ref, target, listener.Port).Scan(&serviceID, &resourceID, &key)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if err == pgx.ErrNoRows {
			// The UUID keeps a previously archived identity from being reused even
			// if Linux eventually recycles a socket inode.
			if err := tx.QueryRow(ctx, `SELECT gen_random_uuid()::text`).Scan(&key); err != nil {
				return err
			}
			key = "host:tcp:" + key
			hash := sha256.Sum256([]byte(nodeID + ":" + key))
			slug := "tcp-" + hex.EncodeToString(hash[:12])
			name := fmt.Sprintf("Host TCP :%d", listener.Port)
			if err := tx.QueryRow(ctx, `WITH new_id AS (SELECT gen_random_uuid() AS id)
				INSERT INTO components(id,slug,name,kind,status,source,legacy_service_id,workspace_id,managed_at,auto_discovered,discovery_state,last_discovered_at,tcp_port,endpoint_source,endpoint_listening,listen_address)
				SELECT new_id.id,$2,$3,'tcp','RUNNING','discovery',new_id.id,n.workspace_id,now(),true,'CURRENT',now(),$4,'listening',true,$5
				FROM new_id,nodes n WHERE n.id=$1 RETURNING id::text`, nodeID, slug, name, listener.Port, listener.Address).Scan(&resourceID); err != nil {
				return err
			}
			serviceID = resourceID
			if _, err := tx.Exec(ctx, `INSERT INTO component_placements(component_id,node_id,runtime_type,runtime_ref,endpoint_type,endpoint_host,endpoint_port,status,source,legacy_service_id,target_type,discovery_key)
				VALUES($1,$2,'systemd',$3,'host',$4,$5,'RUNNING','discovery',$1,'tcp',$6)`, resourceID, nodeID, ref, target, listener.Port, key); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO component_capabilities(component_id,type,status,legacy_service_id) VALUES($1,'tcp','AVAILABLE',$1)`, resourceID); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, `UPDATE component_placements SET status='RUNNING',updated_at=now() WHERE legacy_service_id=$1 AND status<>'RUNNING'`, serviceID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE components SET status='RUNNING',discovery_state='CURRENT',last_discovered_at=now() WHERE id=$1`, resourceID); err != nil {
				return err
			}
		}
		seen = append(seen, key)
	}
	_, err := tx.Exec(ctx, `UPDATE component_placements SET status='STOPPED',updated_at=now()
		WHERE node_id=$1 AND source='discovery' AND runtime_type='systemd' AND discovery_key LIKE 'host:tcp:%'
		AND NOT (discovery_key=ANY($2::text[])) AND status<>'STOPPED'`, nodeID, seen)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE components c SET status='STOPPED',archived_at=now(),discovery_state='MISSING',updated_at=now()
		FROM component_placements p WHERE p.component_id=c.id AND p.node_id=$1 AND p.source='discovery'
		AND p.runtime_type='systemd' AND p.discovery_key LIKE 'host:tcp:%'
		AND NOT (p.discovery_key=ANY($2::text[])) AND c.archived_at IS NULL`, nodeID, seen)
	return err
}
