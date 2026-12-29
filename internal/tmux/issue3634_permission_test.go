//go:build !windows

package tmux

import (
	"fmt"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssue3634_DeniedProcessProbe(t *testing.T) {
	for _, initial := range []bool{false, true} {
		t.Run(fmt.Sprintf("initiallyDenied=%t", initial), func(t *testing.T) {
			hideKernelSocketTable(t)
			pid := privateTmuxServerPID(t)
			socket, path := refusingSocketOnly(t)
			t.Cleanup(func() { forgetServerPIDForTest(path) })
			original := probeServerProcess
			t.Cleanup(func() { probeServerProcess = original })
			var denial error
			probeServerProcess = func(p int) error {
				if p == pid && denial != nil {
					return denial
				}
				return original(p)
			}
			if initial {
				denial = syscall.EPERM
			}
			RecordServerPID(socket, pid)
			key := serverPIDKey(path)
			serverPIDsMu.Lock()
			r := serverPIDs[key]
			r.at = time.Now().Add(-2 * socketSessionCacheTTL)
			serverPIDs[key] = r
			serverPIDsMu.Unlock()
			require.Equal(t, initial, r.start == "")
			require.True(t, r.matchesSocket(socketFile(path)))

			denial = syscall.EPERM
			id, gone := readProcessStartID(pid)
			assert.Empty(t, id)
			assert.False(t, gone, "permission denial cannot prove exit")
			assert.True(t, serverKnownRunning(socket), "keep the guarded start after listing expiry")
			s := &Session{Name: "agentdeck_guard_0123abcd", SocketName: socket}
			assert.Equal(t, LivenessIndeterminate, s.AttachState(), "denied process evidence is inconclusive")
			assert.False(t, ProcessIsTmux(pid))
			_, _, verified := VerifiedServerPID(socket)
			assert.False(t, verified, "never suggest a signal on denied evidence")

			// Start a fresh observation after the independent refusal cache.
			forgetNoServerProof(socket)
			denial = syscall.ESRCH
			_, gone = readProcessStartID(pid)
			assert.True(t, gone)
			assert.False(t, serverKnownRunning(socket), "an exited owner must permit normal recovery")
			assert.Equal(t, LivenessAbsent, s.AttachState())
		})
	}
}
