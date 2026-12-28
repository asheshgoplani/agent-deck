//go:build !windows

package tmux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIssue3634_DelayedCapture(t *testing.T) {
	for _, newer := range []bool{false, true} {
		t.Run(fmt.Sprintf("newer=%t", newer), func(t *testing.T) {
			hideKernelSocketTable(t)
			pid := privateTmuxServerPID(t)
			socket, path := refusingSocketOnly(t)
			t.Cleanup(func() { forgetServerPIDForTest(path) })
			start := "old"
			fakeStartID(t, &start)
			calls := 0
			run := fakeCaptureBatch(t, nil, &calls)
			withCaptureBatchRun(t, func(ctx context.Context, s string, args []string) ([]byte, error) {
				out, err := run(ctx, s, args)
				if e := os.Rename(path, path+".old"); e != nil {
					return nil, e
				}
				refusingSocketFile(t, path)
				if newer {
					RecordServerPID(socket, 1234567)
				}
				line := strings.ReplaceAll(string(out), "#{pid}", fmt.Sprint(pid))
				return regexp.MustCompile(`#\{[a-z_]+\}`).ReplaceAll([]byte(line), []byte("1")), err
			})
			primed := PrimePaneCaptures(batchSessions(2, socket))
			require.Equal(t, 1, calls, "capture must run once before testing ownership")
			require.Equal(t, 2, primed)
			if newer {
				got, _ := RecordedServerPID(socket)
				require.Equal(t, 1234567, got, "older capture replaced newer owner")
				return
			}
			start = "other"
			s := &Session{Name: "agentdeck_busy_0123abcd", SocketName: socket}
			require.Equal(t, LivenessUnknown, s.AttachState(), "old reply assigned to replacement socket")
			require.True(t, serverKnownRunning(socket))
		})
	}
}

func TestIssue3634_DirectStartReplacement(t *testing.T) {
	for _, upgrade := range []bool{true, false} {
		t.Run(fmt.Sprintf("upgrade=%t", upgrade), func(t *testing.T) {
			socket, path := refusingSocketOnly(t)
			RecordServerPID(socket, privateTmuxServerPID(t))
			t.Cleanup(func() { forgetServerPIDForTest(path) })
			log := filepath.Join(t.TempDir(), "spawn")
			stub := func(modern bool) string {
				ver := "3.1c"
				if modern {
					ver = "3.8a"
				}
				return writeTmuxStub(t, "if [ \"$1\" = '-V' ]; then echo 'tmux "+ver+"'; exit 0; fi\ncase \" $* \" in *' new-session '*) echo \" $* \" >> '"+log+"' ;; esac\nexit 1")
			}
			exe := stub(!upgrade)
			setSocketBinariesForTest(t, map[string]string{socket: exe})
			require.Equal(t, !upgrade, noStartServerSupported(socket))
			require.NoError(t, os.Rename(stub(upgrade), exe))
			s := NewSession("replaced", t.TempDir())
			s.SocketName = socket
			require.True(t, serverKnownRunning(socket))
			_ = s.Start("")
			out, err := os.ReadFile(log)
			require.NoError(t, err)
			require.Equal(t, upgrade, strings.Contains(string(out), " -N "))
		})
	}
}
