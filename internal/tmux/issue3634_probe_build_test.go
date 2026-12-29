//go:build !windows

package tmux

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIssue3634_ProbeBuild(t *testing.T) {
	for _, mode := range []string{"during", "warm", "disk"} {
		for _, direct := range []bool{false, true} {
			for _, modern := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/direct=%t/modern=%t", mode, direct, modern), func(t *testing.T) {
					log := filepath.Join(t.TempDir(), "spawn")
					stub := func(newer bool) string {
						ver := "3.1c"
						if newer {
							ver = "3.8a"
						}
						exe := writeTmuxStub(t, `if [ "$1" = '-V' ]; then
 if [ -f "$0.next" ]; then mv "$0.next" "$0" || exit 2; fi
 echo 'tmux `+ver+`'
 exit 0
 fi
 case " $* " in *' new-session '*) echo " $* " >> '`+log+`' ;; esac
 exit 1`)
						stamp := time.Unix(1600000000, 0)
						require.NoError(t, os.Chtimes(exe, stamp, stamp))
						return exe
					}
					exe := stub(!modern)
					next := stub(modern)
					if mode == "during" {
						stamp := time.Unix(1650000000, 0)
						require.NoError(t, os.Chtimes(next, stamp, stamp))
						require.NoError(t, os.Rename(next, exe+".next"))
					} else {
						old := executableVersion(exe)
						require.Equal(t, !modern, tmuxSupportsNoStartServer(old.ver))
						if mode == "disk" {
							forgetExecutableVersion(exe, old)
						}
						require.NoError(t, os.Rename(next, exe))
					}
					if !direct {
						require.Equal(t, modern, strings.Contains(" "+strings.Join(AttachArgsForBinary(exe, attachArgv...), " ")+" ", " -N "))
						return
					}
					socket, path := refusingSocketOnly(t)
					RecordServerPID(socket, privateTmuxServerPID(t))
					t.Cleanup(func() { forgetServerPIDForTest(path) })
					setSocketBinariesForTest(t, map[string]string{socket: exe})
					s := NewSession("probe-build", t.TempDir())
					s.SocketName = socket
					require.True(t, serverKnownRunning(socket))
					_ = s.Start("")
					out, err := os.ReadFile(log)
					require.NoError(t, err)
					require.Equal(t, modern, strings.Contains(string(out), " -N "))
				})
			}
		}
	}
}
