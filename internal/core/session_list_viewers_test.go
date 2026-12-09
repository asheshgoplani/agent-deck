package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// viewerProofTmux is a fake tmux that logs one line per process, expands the
// -F format of list-windows field by field (so it answers whatever format
// the session listing asks for), and lists one viewer for every session
// named in $VIEWER_PROOF/attached.
const viewerProofTmux = `#!/bin/sh
set -f
printf '%s\n' "$*" >> "$VIEWER_PROOF/calls"
if [ "$1" = -u ]; then shift; fi
if [ "$1" = -L ] || [ "$1" = -S ]; then shift 2; fi
attached() { grep -qxF "$1" "$VIEWER_PROOF/attached" 2>/dev/null; }
run() {
 set -- $1
 f=""; prev=""
 for a in "$@"; do if [ "$prev" = -F ]; then f=$a; fi; prev=$a; done
 case "$1" in
 list-sessions) cat "$VIEWER_PROOF/names";;
 list-windows)
  while IFS= read -r n; do
   a=0; if attached "$n"; then a=1; fi
   printf '%s\n' "$f" | sed -e "s/#{session_name}/$n/g" -e 's/#{window_activity}/1700000000/g' \
    -e 's/#{window_index}/0/g' -e 's/#{window_id}/@1/g' -e 's/#{window_name}/claude/g' \
    -e 's/#{version}/3.6a/g' -e "s/#{?session_attached_list,1,0}/$a/g"
  done < "$VIEWER_PROOF/names";;
 list-panes) while IFS= read -r n; do printf '%s|claude|0|0|0|claude\n' "$n"; done < "$VIEWER_PROOF/names";;
 list-clients)
  while IFS= read -r n; do
   if attached "$n"; then printf '%s\t/dev/pts/77\t/dev/pts/77\t120x40\t1700000000\tviewer\t0\n' "$n"; fi
  done < "$VIEWER_PROOF/names";;
 capture-pane)
  t=""
  while [ $# -gt 0 ]; do if [ "$1" = -t ]; then t=$2; fi; shift; done
  printf 'frame of %s\n\n> \n' "$t";;
 display-message) last=""; for a in "$@"; do last=$a; done; printf '%s\n' "$last";;
 *) ;;
 esac
}
cur=""
for a in "$@"; do
 if [ "$a" = ";" ]; then run "$cur"; cur=""; else cur="$cur $a"; fi
done
if [ -n "$cur" ]; then run "$cur"; fi
exit 0
`

// TestSessionListSkipsListClientsWhenNobodyAttached: a live listing prints
// every row's viewers, [] for "nobody". When the session listing the status
// pass already runs shows no client on any session, the viewers are known
// to be empty and the listing must not start a list-clients client for them.
// With a client on one session it still asks list-clients and fills that
// row's viewers.
func TestSessionListSkipsListClientsWhenNobodyAttached(t *testing.T) {
	list := func(t *testing.T, attachedRow int) (SessionListOut, []string, []*session.Instance) {
		t.Helper()
		dir := t.TempDir()
		t.Setenv("VIEWER_PROOF", dir)
		profile := fmt.Sprintf("_core_viewer_proof_%d", attachedRow+1)
		instances := make([]*session.Instance, 0, 4)
		var names, attached strings.Builder
		for j := 0; j < 4; j++ {
			inst := session.NewInstanceWithTool(fmt.Sprintf("viewers-%d", j), t.TempDir(), "claude")
			inst.Status = session.StatusWaiting
			instances = append(instances, inst)
			fmt.Fprintln(&names, inst.GetTmuxSession().Name)
			if j == attachedRow {
				fmt.Fprintln(&attached, inst.GetTmuxSession().Name)
			}
		}
		for name, body := range map[string]string{"names": names.String(), "attached": attached.String()} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(viewerProofTmux), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		seedStore(t, profile, nil, instances...)

		out, res := Invoke[SessionListOut](context.Background(), testRegistry(t, Deps{}), IDSessionList, SessionListIn{Profile: profile, LiveStatus: true})
		if res.Err != nil {
			t.Fatal(res.Err)
		}
		if len(out.Sessions) != len(instances) {
			t.Fatalf("listed %d sessions, want %d", len(out.Sessions), len(instances))
		}
		raw, err := os.ReadFile(filepath.Join(dir, "calls"))
		if err != nil {
			t.Fatal(err)
		}
		return out, strings.Split(strings.TrimSpace(string(raw)), "\n"), instances
	}
	listClientsCalls := func(calls []string) int {
		n := 0
		for _, c := range calls {
			if strings.Contains(c, "list-clients") {
				n++
			}
		}
		return n
	}

	t.Run("nobody attached", func(t *testing.T) {
		out, calls, _ := list(t, -1)
		if n := listClientsCalls(calls); n != 0 {
			t.Errorf("started %d list-clients clients although the session listing shows no client on any session; calls:\n%s", n, strings.Join(calls, "\n"))
		}
		for _, row := range out.Sessions {
			if row.Viewers == nil {
				t.Errorf("%s: viewers absent (unknown), want [] (nobody)", row.Title)
			} else if len(*row.Viewers) != 0 {
				t.Errorf("%s: viewers %v, want []", row.Title, *row.Viewers)
			}
		}
	})

	t.Run("one attached", func(t *testing.T) {
		out, calls, instances := list(t, 1)
		if n := listClientsCalls(calls); n != 1 {
			t.Errorf("started %d list-clients clients, want 1 when a session has a client", n)
		}
		watched := instances[1].GetTmuxSession().Name
		for _, row := range out.Sessions {
			if row.Viewers == nil {
				t.Fatalf("%s: viewers absent (unknown)", row.Title)
			}
			want := 0
			if row.TmuxSession == watched {
				want = 1
			}
			if len(*row.Viewers) != want {
				t.Errorf("%s: %d viewers, want %d", row.Title, len(*row.Viewers), want)
			}
		}
	})
}
