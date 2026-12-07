package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func (s *Postgres) ReconcileProblems(ctx context.Context, offlineThreshold, staleThreshold time.Duration) error {
	offlineCutoff := time.Now().UTC().Add(-offlineThreshold)
	staleCutoff := time.Now().UTC().Add(-staleThreshold)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(76438291)`); err != nil {
		return err
	}
	statements := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO problems(problem_key,type,severity,node_id,message,detected_at,last_observed_at)
			SELECT 'node_offline:'||id,'NODE_OFFLINE','CRITICAL',id,'Node '||name||' is offline',now(),now() FROM nodes WHERE last_seen_at IS NOT NULL AND last_seen_at < $1
			ON CONFLICT(problem_key) WHERE resolved_at IS NULL DO UPDATE SET message=excluded.message,last_observed_at=now()`, []any{offlineCutoff}},
		{`UPDATE problems p SET resolved_at=now(),last_observed_at=now() FROM nodes n WHERE p.node_id=n.id AND p.type='NODE_OFFLINE' AND p.resolved_at IS NULL AND n.last_seen_at >= $1`, []any{offlineCutoff}},
		{`INSERT INTO problems(problem_key,type,severity,node_id,message,detected_at,last_observed_at)
			SELECT 'memory_high:'||n.id,'MEMORY_HIGH','WARNING',n.id,'Memory usage is '||round(m.memory_usage_percent::numeric,1)||'%',now(),now()
			FROM nodes n JOIN node_metrics m ON m.node_id=n.id WHERE n.last_seen_at >= $1 AND n.metrics_last_success_at >= $2 AND m.memory_usage_percent > 90
			ON CONFLICT(problem_key) WHERE resolved_at IS NULL DO UPDATE SET message=excluded.message,last_observed_at=now()`, []any{offlineCutoff, staleCutoff}},
		{`UPDATE problems p SET resolved_at=now(),last_observed_at=now() FROM nodes n JOIN node_metrics m ON m.node_id=n.id
			WHERE p.node_id=n.id AND p.type='MEMORY_HIGH' AND p.resolved_at IS NULL AND n.last_seen_at >= $1 AND n.metrics_last_success_at >= $2 AND m.memory_usage_percent <= 90`, []any{offlineCutoff, staleCutoff}},
		{`INSERT INTO problems(problem_key,type,severity,node_id,resource_key,message,detected_at,last_observed_at)
			SELECT 'disk_high:'||n.id||':'||(d->>'mount_point'),'DISK_HIGH','WARNING',n.id,d->>'mount_point','Disk '||(d->>'mount_point')||' usage is '||round(((d->>'usage_percent')::double precision)::numeric,1)||'%',now(),now()
			FROM nodes n JOIN node_metrics m ON m.node_id=n.id CROSS JOIN LATERAL jsonb_array_elements(m.disks) d
			WHERE n.last_seen_at >= $1 AND n.metrics_last_success_at >= $2 AND (d->>'usage_percent')::double precision > 85
			ON CONFLICT(problem_key) WHERE resolved_at IS NULL DO UPDATE SET message=excluded.message,last_observed_at=now()`, []any{offlineCutoff, staleCutoff}},
		{`UPDATE problems p SET resolved_at=now(),last_observed_at=now() FROM nodes n JOIN node_metrics m ON m.node_id=n.id
			WHERE p.node_id=n.id AND p.type='DISK_HIGH' AND p.resolved_at IS NULL AND n.last_seen_at >= $1 AND n.metrics_last_success_at >= $2
			AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(m.disks) d WHERE d->>'mount_point'=p.resource_key AND (d->>'usage_percent')::double precision > 85)`, []any{offlineCutoff, staleCutoff}},
		{`INSERT INTO problems(problem_key,type,severity,node_id,message,detected_at,last_observed_at)
			SELECT 'docker_failed:'||id,'DOCKER_COLLECTION_FAILED','WARNING',id,'Docker collection failed: '||docker_error_code,now(),now() FROM nodes
			WHERE last_seen_at >= $1 AND docker_last_attempt_at >= $2 AND docker_error_code IS NOT NULL AND (docker_last_success_at IS NULL OR docker_last_success_at < $2)
			AND NOT (docker_error_code='DOCKER_NOT_FOUND' AND docker_last_success_at IS NULL)
			ON CONFLICT(problem_key) WHERE resolved_at IS NULL DO UPDATE SET message=excluded.message,last_observed_at=now()`, []any{offlineCutoff, staleCutoff}},
		{`UPDATE problems p SET resolved_at=now(),last_observed_at=now() FROM nodes n WHERE p.node_id=n.id AND p.type='DOCKER_COLLECTION_FAILED' AND p.resolved_at IS NULL
			AND n.last_seen_at >= $1 AND (n.docker_last_success_at >= $2 OR (n.docker_error_code='DOCKER_NOT_FOUND' AND n.docker_last_success_at IS NULL))`, []any{offlineCutoff, staleCutoff}},
	}
	for _, statement := range statements {
		if _, err = tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			return err
		}
	}
	if err = reconcileContainerProblems(ctx, tx, offlineCutoff, staleCutoff); err != nil {
		return err
	}
	if err = reconcileTLSProblems(ctx, tx, offlineCutoff); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func reconcileTLSProblems(ctx context.Context, tx pgx.Tx, offlineCutoff time.Time) error {
	probeCutoff := time.Now().UTC().Add(-30 * time.Minute)
	if _, err := tx.Exec(ctx, `INSERT INTO problems(problem_key,type,severity,node_id,resource_key,message,detected_at,last_observed_at)
		SELECT 'tls_cert:'||r.node_id||':'||r.source||':'||r.route_key,'TLS_CERTIFICATE',
		CASE WHEN r.tls_status='warning' THEN 'WARNING' ELSE 'CRITICAL' END,r.node_id,r.source||':'||r.route_key,
		'TLS '||r.hostname||' ('||r.source||'/'||r.source_instance||'): '||r.tls_error_code,now(),now()
		FROM node_ingress_routes r JOIN node_ingress_sources s ON s.node_id=r.node_id AND s.source=r.source AND s.instance=r.source_instance
		JOIN nodes n ON n.id=r.node_id
		WHERE n.last_seen_at >= $1 AND r.removed_at IS NULL AND s.removed_at IS NULL AND s.status IN ('complete','partial')
		AND r.last_seen_at >= s.last_attempt_at AND r.tls_checked_at >= $2 AND r.tls_status IN ('warning','critical','error')
		ON CONFLICT(problem_key) WHERE resolved_at IS NULL DO UPDATE SET severity=excluded.severity,message=excluded.message,last_observed_at=now()`, offlineCutoff, probeCutoff); err != nil {
		return err
	}
	// A trustworthy healthy check resolves a problem. Unknown, failed collection,
	// and offline observations never clear an existing problem.
	if _, err := tx.Exec(ctx, `UPDATE problems p SET resolved_at=now(),last_observed_at=now()
		FROM node_ingress_routes r JOIN node_ingress_sources s ON s.node_id=r.node_id AND s.source=r.source AND s.instance=r.source_instance
		JOIN nodes n ON n.id=r.node_id
		WHERE p.type='TLS_CERTIFICATE' AND p.resolved_at IS NULL AND p.node_id=r.node_id AND p.resource_key=r.source||':'||r.route_key
		AND n.last_seen_at >= $1 AND s.status IN ('complete','partial') AND s.removed_at IS NULL
		AND r.last_seen_at >= s.last_attempt_at AND ((r.tls_checked_at >= $2 AND r.tls_status='healthy') OR (NOT r.tls_enabled AND s.status='complete'))`, offlineCutoff, probeCutoff); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE problems p SET resolved_at=now(),last_observed_at=now()
		FROM node_ingress_routes r JOIN node_ingress_sources s ON s.node_id=r.node_id AND s.source=r.source AND s.instance=r.source_instance
		JOIN nodes n ON n.id=r.node_id
		WHERE p.type='TLS_CERTIFICATE' AND p.resolved_at IS NULL AND p.node_id=r.node_id AND p.resource_key=r.source||':'||r.route_key
		AND n.last_seen_at >= $1 AND r.removed_at IS NOT NULL AND (s.status='complete' OR s.removed_at IS NOT NULL)`, offlineCutoff); err != nil {
		return err
	}
	return nil
}

func reconcileContainerProblems(ctx context.Context, tx pgx.Tx, offlineCutoff, staleCutoff time.Time) error {
	// A stopped container alone is not proof of a fault.
	rules := []struct{ name, severity, condition, message string }{
		{"CONTAINER_UNHEALTHY", "WARNING", `lower(c.state)='running' AND lower(coalesce(c.health_status,''))='unhealthy'`, `'Container '||w.name||' is unhealthy'`},
		{"CONTAINER_ABNORMAL", "WARNING", `(lower(c.state) IN ('dead','restarting') OR (lower(c.state)='exited' AND coalesce(c.exit_code,0)<>0 AND c.restart_policy='on-failure'))`, `'Container '||w.name||' is in an abnormal state ('||c.state||')'`},
	}
	for _, rule := range rules {
		condition := `w.removed_at IS NULL AND c.details_collected_at >= $2 AND (` + rule.condition + `)`
		if rule.name == "CONTAINER_ABNORMAL" {
			condition += ` AND c.swarm_service_id IS NULL`
		}
		insert := `INSERT INTO problems(problem_key,type,severity,node_id,workload_id,message,detected_at,last_observed_at)
            SELECT lower($3)||':'||w.id,$3,$4,w.node_id,w.id,` + rule.message + `,now(),now()
            FROM workloads w JOIN containers c ON c.workload_id=w.id JOIN nodes n ON n.id=w.node_id
            WHERE n.last_seen_at >= $1 AND n.docker_last_success_at >= $2 AND ` + condition + `
            ON CONFLICT(problem_key) WHERE resolved_at IS NULL DO UPDATE SET message=excluded.message,last_observed_at=now()`
		if _, err := tx.Exec(ctx, insert, offlineCutoff, staleCutoff, rule.name, rule.severity); err != nil {
			return err
		}
		resolve := `UPDATE problems p SET resolved_at=now(),last_observed_at=now() FROM nodes n
            WHERE p.node_id=n.id AND p.type=$3 AND p.resolved_at IS NULL AND n.last_seen_at >= $1 AND n.docker_last_success_at >= $2
            AND NOT EXISTS (SELECT 1 FROM workloads w JOIN containers c ON c.workload_id=w.id WHERE w.id=p.workload_id AND ` + condition + `)`
		if _, err := tx.Exec(ctx, resolve, offlineCutoff, staleCutoff, rule.name); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE problems SET resolved_at=now(),last_observed_at=now() WHERE type='CONTAINER_NOT_RUNNING' AND resolved_at IS NULL`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO problems(problem_key,type,severity,node_id,resource_key,message,detected_at,last_observed_at)
        SELECT 'swarm_replicas:'||s.node_id||':'||s.service_id,'SWARM_REPLICAS','WARNING',s.node_id,s.service_id,
        'Swarm service '||s.name||' has '||s.running||'/'||s.desired||' running replicas',now(),now()
        FROM swarm_services s JOIN nodes n ON n.id=s.node_id
        WHERE s.removed_at IS NULL AND s.last_seen_at >= $2 AND n.last_seen_at >= $1 AND s.running<>s.desired
        ON CONFLICT(problem_key) WHERE resolved_at IS NULL DO UPDATE SET message=excluded.message,last_observed_at=now()`, offlineCutoff, staleCutoff); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE problems p SET resolved_at=now(),last_observed_at=now() FROM swarm_services s JOIN nodes n ON n.id=s.node_id
        WHERE p.type='SWARM_REPLICAS' AND p.resolved_at IS NULL AND p.node_id=s.node_id AND p.resource_key=s.service_id
        AND n.last_seen_at >= $1 AND s.last_seen_at >= $2 AND (s.removed_at IS NOT NULL OR s.running=s.desired)`, offlineCutoff, staleCutoff); err != nil {
		return err
	}
	return nil
}

const problemConfirmedSQL = `CASE
    WHEN p.type='NODE_OFFLINE' THEN n.last_seen_at IS NOT NULL AND n.last_seen_at < $3
    WHEN p.type IN ('MEMORY_HIGH','DISK_HIGH') THEN n.last_seen_at >= $3 AND n.metrics_last_success_at >= $4
    WHEN p.type='DOCKER_COLLECTION_FAILED' THEN n.last_seen_at >= $3 AND n.docker_last_attempt_at >= $4 AND n.docker_error_code IS NOT NULL
    WHEN p.type='CONTAINER_UNHEALTHY' THEN n.last_seen_at >= $3 AND n.docker_last_success_at >= $4 AND w.removed_at IS NULL AND c.details_collected_at >= $4 AND lower(c.state)='running' AND lower(coalesce(c.health_status,''))='unhealthy'
    WHEN p.type='CONTAINER_ABNORMAL' THEN n.last_seen_at >= $3 AND n.docker_last_success_at >= $4 AND w.removed_at IS NULL AND c.details_collected_at >= $4 AND c.swarm_service_id IS NULL AND (lower(c.state) IN ('dead','restarting') OR (lower(c.state)='exited' AND coalesce(c.exit_code,0)<>0 AND c.restart_policy='on-failure'))
    WHEN p.type='SWARM_REPLICAS' THEN n.last_seen_at >= $3 AND ss.removed_at IS NULL AND ss.last_seen_at >= $4 AND ss.running<>ss.desired
    WHEN p.type='TLS_CERTIFICATE' THEN n.last_seen_at >= $3 AND ir.removed_at IS NULL AND src.removed_at IS NULL AND src.status IN ('complete','partial') AND ir.last_seen_at >= src.last_attempt_at AND ir.tls_checked_at >= now()-interval '30 minutes' AND ir.tls_status IN ('warning','critical','error')
    ELSE false END`

const problemConfirmedOverviewSQL = `CASE
    WHEN p.type='NODE_OFFLINE' THEN n.last_seen_at IS NOT NULL AND n.last_seen_at < $1
    WHEN p.type IN ('MEMORY_HIGH','DISK_HIGH') THEN n.last_seen_at >= $1 AND n.metrics_last_success_at >= $2
    WHEN p.type='DOCKER_COLLECTION_FAILED' THEN n.last_seen_at >= $1 AND n.docker_last_attempt_at >= $2 AND n.docker_error_code IS NOT NULL
    WHEN p.type='CONTAINER_UNHEALTHY' THEN n.last_seen_at >= $1 AND n.docker_last_success_at >= $2 AND w.removed_at IS NULL AND c.details_collected_at >= $2 AND lower(c.state)='running' AND lower(coalesce(c.health_status,''))='unhealthy'
    WHEN p.type='CONTAINER_ABNORMAL' THEN n.last_seen_at >= $1 AND n.docker_last_success_at >= $2 AND w.removed_at IS NULL AND c.details_collected_at >= $2 AND c.swarm_service_id IS NULL AND (lower(c.state) IN ('dead','restarting') OR (lower(c.state)='exited' AND coalesce(c.exit_code,0)<>0 AND c.restart_policy='on-failure'))
    WHEN p.type='SWARM_REPLICAS' THEN n.last_seen_at >= $1 AND ss.removed_at IS NULL AND ss.last_seen_at >= $2 AND ss.running<>ss.desired
    WHEN p.type='TLS_CERTIFICATE' THEN n.last_seen_at >= $1 AND ir.removed_at IS NULL AND src.removed_at IS NULL AND src.status IN ('complete','partial') AND ir.last_seen_at >= src.last_attempt_at AND ir.tls_checked_at >= now()-interval '30 minutes' AND ir.tls_status IN ('warning','critical','error')
    ELSE false END`

func (s *Postgres) ListProblems(ctx context.Context, limit, offset int, offlineThreshold, staleThreshold time.Duration) ([]domain.Problem, error) {
	offlineCutoff := time.Now().UTC().Add(-offlineThreshold)
	staleCutoff := time.Now().UTC().Add(-staleThreshold)
	rows, err := s.pool.Query(ctx, `SELECT p.id::text,p.problem_key,p.type,p.severity,p.node_id::text,n.name,p.workload_id::text,w.name,p.resource_key,p.message,p.detected_at,p.last_observed_at,p.resolved_at,`+problemConfirmedSQL+`,p.acknowledged_at
		FROM problems p JOIN nodes n ON n.id=p.node_id LEFT JOIN workloads w ON w.id=p.workload_id LEFT JOIN containers c ON c.workload_id=w.id LEFT JOIN swarm_services ss ON ss.node_id=p.node_id AND ss.service_id=p.resource_key
		LEFT JOIN node_ingress_routes ir ON p.type='TLS_CERTIFICATE' AND ir.node_id=p.node_id AND ir.source||':'||ir.route_key=p.resource_key
		LEFT JOIN node_ingress_sources src ON src.node_id=ir.node_id AND src.source=ir.source AND src.instance=ir.source_instance
		WHERE p.resolved_at IS NULL AND (`+problemConfirmedSQL+`)
		ORDER BY CASE p.severity WHEN 'CRITICAL' THEN 1 WHEN 'WARNING' THEN 2 ELSE 3 END,p.detected_at,p.id LIMIT $1 OFFSET $2`, limit, offset, offlineCutoff, staleCutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Problem, 0)
	for rows.Next() {
		var p domain.Problem
		if err := rows.Scan(&p.ID, &p.ProblemKey, &p.Type, &p.Severity, &p.NodeID, &p.NodeName, &p.WorkloadID, &p.WorkloadName, &p.ResourceKey, &p.Message, &p.DetectedAt, &p.LastObservedAt, &p.ResolvedAt, &p.Confirmed, &p.AcknowledgedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Postgres) SetProblemAcknowledged(ctx context.Context, id, userID string, acknowledged bool) (bool, error) {
	var tag pgconn.CommandTag
	var err error
	if acknowledged {
		tag, err = s.pool.Exec(ctx, `UPDATE problems SET acknowledged_at=coalesce(acknowledged_at,now()),acknowledged_by=coalesce(acknowledged_by,$2::uuid) WHERE id=$1 AND resolved_at IS NULL`, id, userID)
	} else {
		tag, err = s.pool.Exec(ctx, `UPDATE problems SET acknowledged_at=NULL,acknowledged_by=NULL WHERE id=$1 AND resolved_at IS NULL`, id)
	}
	return tag.RowsAffected() > 0, err
}

func (s *Postgres) GetOverview(ctx context.Context, offlineThreshold, staleThreshold time.Duration) (domain.Overview, error) {
	offlineCutoff := time.Now().UTC().Add(-offlineThreshold)
	staleCutoff := time.Now().UTC().Add(-staleThreshold)
	var out domain.Overview
	if err := s.pool.QueryRow(ctx, `SELECT count(*)::int,count(*) FILTER (WHERE last_seen_at >= $1)::int,count(*) FILTER (WHERE last_seen_at IS NOT NULL AND last_seen_at < $1)::int,count(*) FILTER (WHERE last_seen_at IS NULL)::int FROM nodes`, offlineCutoff).Scan(&out.Nodes, &out.OnlineNodes, &out.OfflineNodes, &out.UnknownNodes); err != nil {
		return domain.Overview{}, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)::int,
		count(*) FILTER (WHERE n.last_seen_at >= $1 AND n.docker_last_success_at >= $2 AND lower(c.state)='running')::int,
		count(*) FILTER (WHERE n.last_seen_at IS NULL OR n.last_seen_at < $1 OR n.docker_last_success_at IS NULL OR n.docker_last_success_at < $2)::int
		FROM workloads w JOIN containers c ON c.workload_id=w.id JOIN nodes n ON n.id=w.node_id WHERE w.removed_at IS NULL`, offlineCutoff, staleCutoff).Scan(&out.Containers, &out.RunningContainers, &out.StaleContainers); err != nil {
		return domain.Overview{}, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE p.severity IN ('WARNING','CRITICAL') AND (`+problemConfirmedOverviewSQL+`))::int,
		count(*) FILTER (WHERE p.severity='INFO' AND (`+problemConfirmedOverviewSQL+`))::int,
		count(*) FILTER (WHERE NOT (`+problemConfirmedOverviewSQL+`))::int
		FROM problems p JOIN nodes n ON n.id=p.node_id LEFT JOIN workloads w ON w.id=p.workload_id LEFT JOIN containers c ON c.workload_id=w.id LEFT JOIN swarm_services ss ON ss.node_id=p.node_id AND ss.service_id=p.resource_key
		LEFT JOIN node_ingress_routes ir ON p.type='TLS_CERTIFICATE' AND ir.node_id=p.node_id AND ir.source||':'||ir.route_key=p.resource_key
		LEFT JOIN node_ingress_sources src ON src.node_id=ir.node_id AND src.source=ir.source AND src.instance=ir.source_instance
		WHERE p.resolved_at IS NULL`, offlineCutoff, staleCutoff).Scan(&out.Problems, &out.InfoProblems, &out.PendingProblems); err != nil {
		return domain.Overview{}, err
	}
	return out, nil
}
