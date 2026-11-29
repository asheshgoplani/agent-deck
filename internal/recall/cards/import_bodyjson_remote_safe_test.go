package cards

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/recall/query"
)

// Review claude-r3 (regression test from the reviewer PoC): an imported artifact's body_json is stored as the remote
// sent it; recall show/context --json print it as a json.RawMessage, which
// keeps raw U+009B (C1 CSI) and bidi characters inside its strings.
func TestImportRemote_ImportedBodyJSONIsCleaned(t *testing.T) {
	s := remoteR3Stream(t, func(m map[string]any) {
		if m["kind"] == KindArtifact {
			m["body_json"] = "{\"k\":\"a\u009b2Jb‮c\"}"
		}
	})
	dst := remoteR3Open(t)
	res, err := Import(strings.NewReader(s), dst, "lab", time.Now())
	if err != nil || res.Artifacts == 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	var sessID int64
	if err := dst.R.QueryRow(`SELECT sess_id FROM artifact LIMIT 1`).Scan(&sessID); err != nil {
		t.Fatal(err)
	}
	arts, err := query.New(dst, "").Artifacts(context.Background(), sessID)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.MarshalIndent(arts, "", "  ")
	t.Logf("json=%q", out)
	if strings.ContainsRune(string(out), '\u009b') {
		t.Errorf("recall --json output carries a raw U+009B from the remote's body_json")
	}
}
