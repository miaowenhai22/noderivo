package store

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// A failed remote attempt is historical once a manually installed Agent runs
// a newer version. Keep the failed audit, but stop presenting it as the
// current Agent state.
func supersededFailedUpgrade(ctx context.Context, tx pgx.Tx, nodeID, agentVersion string) (bool, error) {
	var desiredVersion, status *string
	if err := tx.QueryRow(ctx, `SELECT desired_agent_version,agent_upgrade_status FROM nodes WHERE id=$1 FOR UPDATE`, nodeID).Scan(&desiredVersion, &status); err != nil {
		return false, notFound(err)
	}
	return desiredVersion != nil && status != nil && *status == "FAILED" && newerAgentVersion(agentVersion, *desiredVersion), nil
}

func newerAgentVersion(actual, target string) bool {
	parse := func(value string) ([3]int, bool) {
		var parts [3]int
		segments := strings.Split(strings.TrimPrefix(value, "v"), ".")
		if len(segments) != len(parts) {
			return parts, false
		}
		for i, segment := range segments {
			number, err := strconv.Atoi(segment)
			if err != nil || number < 0 {
				return parts, false
			}
			parts[i] = number
		}
		return parts, true
	}
	current, currentOK := parse(actual)
	wanted, wantedOK := parse(target)
	if !currentOK || !wantedOK {
		return false
	}
	for i := range current {
		if current[i] != wanted[i] {
			return current[i] > wanted[i]
		}
	}
	return false
}
