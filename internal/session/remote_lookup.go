package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// RemoteIncludeSupersededFlag asks `list --json` for the archived sources
// of cross-harness switches too, which its listings hide by default.
const RemoteIncludeSupersededFlag = "--include-superseded"

// errRemoteLookupReply is a lookup reply this client cannot read.
var errRemoteLookupReply = errors.New("remote origin lookup: unreadable reply")

// LookupSessions asks the remote, in one request, for the rows of ids in
// either scope, the archived sources of cross-harness switches included
// (--include-superseded). It is the fork-origin lookup (#3639): a switched
// origin is hidden from every listing, so only a request that includes
// superseded rows can tell it from a deleted one.
//
// It shares nothing with the sync slot: no cursor is sent and no row is
// stored, so a retained source never enters the poll's listing (the remote
// answers such a request without its journal, RemoteSyncLookupAnswer). A
// remote without --sync answers from its plain listing. Any error, a
// rejected --include-superseded included, is returned: the caller then
// records nothing.
func (r *SSHRunner) LookupSessions(ctx context.Context, ids []string) ([]RemoteSessionInfo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if r.remoteSupportsSync() {
		args := []string{"list", "--json", RemoteSyncFlag, "--scope", RemoteSyncScopeAll, "--focus", strings.Join(ids, ","), RemoteIncludeSupersededFlag}
		stdout, _, err := r.fetchListOnce(ctx, args)
		switch {
		case err != nil && isRemoteSyncFlagRejected(err):
			// A remote built before --sync: ask its plain listing below.
		case err != nil:
			return nil, err
		default:
			return parseRemoteLookupReply(stdout)
		}
	}
	stdout, _, err := r.fetchListOnce(ctx, []string{"list", "--json", RemoteIncludeSupersededFlag})
	if err != nil {
		return nil, err
	}
	return parseRemoteLookupReply(stdout)
}

// parseRemoteLookupReply reads a lookup reply: a v1 sync envelope, or the
// plain `list --json` array of a remote that ignored --sync. Rows are
// sanitized like any other remote row.
func parseRemoteLookupReply(stdout []byte) ([]RemoteSessionInfo, error) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return parseRemoteSessions(trimmed)
	}
	var env RemoteSyncEnvelope
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &env) != nil || env.Sync != RemoteSyncVersion {
		return nil, errRemoteLookupReply
	}
	rows := make([]RemoteSessionInfo, 0, len(env.Sessions))
	for _, row := range env.Sessions {
		rows = append(rows, row.RemoteSessionInfo)
	}
	return sanitizeRemoteSessions("", rows), nil
}
