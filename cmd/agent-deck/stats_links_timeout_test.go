package main

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/links"
)

// Every session's scan runs under its own deadline, so one transcript that
// makes a scan hang cannot stop `stats collect`.
func TestScanLinkTargetsPerSessionDeadline(t *testing.T) {
	home := t.TempDir()
	profileDir := seedFleetProfile(t, home)
	oldTimeout, oldScan := linkScanTimeout, scanOneLink
	linkScanTimeout = 200 * time.Millisecond
	scanOneLink = func(ctx context.Context, _ *sql.DB, _ []links.Root, _ links.Session) (int, int, error) {
		<-ctx.Done()
		return 0, 0, ctx.Err()
	}
	t.Cleanup(func() { linkScanTimeout, scanOneLink = oldTimeout, oldScan })
	targets := []linkScanTarget{{id: "a", tool: "claude", path: "/nowhere/a.jsonl"}, {id: "b", tool: "claude", path: "/nowhere/b.jsonl"}}
	start := time.Now()
	scanned, failed, err := scanLinkTargets(context.Background(), targets, profileDir)
	require.Error(t, err)
	require.Zero(t, scanned)
	require.Equal(t, 2, failed)
	require.Less(t, time.Since(start), 5*time.Second)
}
