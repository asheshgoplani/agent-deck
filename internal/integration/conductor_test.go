package integration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestConductor_SendToChild verifies that a child session running `cat` receives
// text sent via SendKeysAndEnter and the text appears in the child's pane content. (COND-01)
func TestConductor_SendToChild(t *testing.T) {
	h := NewTmuxHarness(t)

	inst := h.CreateSession("cond-child", "/tmp")
	inst.Command = "cat"
	require.NoError(t, inst.Start())

	WaitForCondition(t, 5*time.Second, 200*time.Millisecond,
		"session to exist",
		func() bool { return inst.Exists() })

	tmuxSess := inst.GetTmuxSession()
	require.NotNil(t, tmuxSess, "tmux session should not be nil")

	msg := "hello-from-conductor-" + t.Name()
	require.NoError(t, tmuxSess.SendKeysAndEnter(msg))

	WaitForPaneContent(t, inst, "hello-from-conductor-", 5*time.Second)
}

// TestConductor_SendMultipleMessages verifies that two sequential messages sent
// via SendKeysAndEnter both appear in the child's pane content, proving reliable
// sequential delivery. (COND-01)
func TestConductor_SendMultipleMessages(t *testing.T) {
	h := NewTmuxHarness(t)

	inst := h.CreateSession("cond-multi", "/tmp")
	inst.Command = "cat"
	require.NoError(t, inst.Start())

	WaitForCondition(t, 5*time.Second, 200*time.Millisecond,
		"session to exist",
		func() bool { return inst.Exists() })

	tmuxSess := inst.GetTmuxSession()
	require.NotNil(t, tmuxSess, "tmux session should not be nil")

	require.NoError(t, tmuxSess.SendKeysAndEnter("msg-one"))
	WaitForPaneContent(t, inst, "msg-one", 5*time.Second)

	require.NoError(t, tmuxSess.SendKeysAndEnter("msg-two"))
	WaitForPaneContent(t, inst, "msg-two", 5*time.Second)
}

// TestConductor_HeartbeatRoundTrip verifies the heartbeat pipeline: parent checks
// child existence, sends a heartbeat-prefixed message, and confirms receipt in the
// child's pane content. Mirrors the production heartbeat script logic. (COND-03)
func TestConductor_HeartbeatRoundTrip(t *testing.T) {
	h := NewTmuxHarness(t)

	inst := h.CreateSession("cond-heartbeat", "/tmp")
	inst.Command = "cat"
	require.NoError(t, inst.Start())

	// Wait for child session to exist (heartbeat first checks session status).
	WaitForCondition(t, 5*time.Second, 200*time.Millisecond,
		"session to exist",
		func() bool { return inst.Exists() })

	// Verify existence explicitly (mirrors heartbeat's "check status" step).
	require.True(t, inst.Exists(), "child session must exist before heartbeat send")

	tmuxSess := inst.GetTmuxSession()
	require.NotNil(t, tmuxSess, "tmux session should not be nil")

	// Send heartbeat message (cat echoes it back to pane).
	heartbeatMsg := "HEARTBEAT: check-all-sessions-" + t.Name()
	require.NoError(t, tmuxSess.SendKeysAndEnter(heartbeatMsg))

	// Verify receipt via polling.
	WaitForPaneContent(t, inst, "HEARTBEAT:", 5*time.Second)

	// Additionally capture and assert the full heartbeat text is present.
	content, err := tmuxSess.CapturePaneFresh()
	require.NoError(t, err)
	assert.Contains(t, content, heartbeatMsg, "pane should contain the full heartbeat message")
}

// TestConductor_ChunkedSendDelivery verifies that a message exceeding the 4096-byte
// tmux chunk threshold is delivered intact via SendKeysChunked. The large payload is
// split into multiple chunks with 50ms inter-chunk delay. (COND-04)
//
// The payload uses embedded newlines so that each chunk is flushed through the
// terminal line discipline independently (canonical mode buffers up to ~4096 bytes
// per line). A final sentinel line verifies end-to-end sequential delivery.
func TestConductor_ChunkedSendDelivery(t *testing.T) {
	h := NewTmuxHarness(t)

	inst := h.CreateSession("cond-chunked", "/tmp")
	inst.Command = "cat"
	require.NoError(t, inst.Start())

	WaitForCondition(t, 5*time.Second, 200*time.Millisecond,
		"session to exist",
		func() bool { return inst.Exists() })

	tmuxSess := inst.GetTmuxSession()
	require.NotNil(t, tmuxSess, "tmux session should not be nil")

	// Build a multi-line message >4096 bytes that triggers chunked sending.
	// Each line is short enough for the terminal line buffer, but the total
	// payload exceeds the 4096-byte chunk threshold.
	var lines []string
	lines = append(lines, "CHUNK-START")
	// Each line is ~82 bytes with newline. 55 lines = ~4510 bytes total.
	for i := 0; i < 55; i++ {
		lines = append(lines, fmt.Sprintf("LINE-%03d-%s", i, strings.Repeat("Z", 70)))
	}
	lines = append(lines, "CHUNK-END")
	bigMsg := strings.Join(lines, "\n")
	require.Greater(t, len(bigMsg), 4096, "message must exceed chunk threshold")

	// Use SendKeysChunked directly to test the chunking path in isolation.
	// The embedded newlines cause cat to echo each line as it receives it.
	require.NoError(t, tmuxSess.SendKeysChunked(bigMsg))
	require.NoError(t, tmuxSess.SendEnter())

	// Use longer timeout since chunked sending incurs 50ms inter-chunk delays.
	// Verify the last line (CHUNK-END) was delivered, proving no truncation.
	WaitForPaneContent(t, inst, "CHUNK-END", 10*time.Second)

	content, err := tmuxSess.CapturePaneFresh()
	require.NoError(t, err)
	assert.Contains(t, content, "CHUNK-END", "pane should contain end marker, proving full chunked delivery")
}

// TestConductor_SmallSendDelivery verifies that a message below the 4096-byte
// threshold is delivered via the non-chunked (single SendKeys) path. (COND-04)
func TestConductor_SmallSendDelivery(t *testing.T) {
	h := NewTmuxHarness(t)

	inst := h.CreateSession("cond-small", "/tmp")
	inst.Command = "cat"
	require.NoError(t, inst.Start())

	WaitForCondition(t, 5*time.Second, 200*time.Millisecond,
		"session to exist",
		func() bool { return inst.Exists() })

	tmuxSess := inst.GetTmuxSession()
	require.NotNil(t, tmuxSess, "tmux session should not be nil")

	// Build a small message that stays under the 4096-byte threshold.
	smallMsg := "SMALL-MSG-" + strings.Repeat("A", 100) + "-END"
	require.Less(t, len(smallMsg), 4096, "message must be under chunk threshold")

	// SendKeysChunked with small content delegates to SendKeys (no chunking).
	require.NoError(t, tmuxSess.SendKeysChunked(smallMsg))
	require.NoError(t, tmuxSess.SendEnter())

	WaitForPaneContent(t, inst, "SMALL-MSG-", 5*time.Second)

	content, err := tmuxSess.CapturePaneFresh()
	require.NoError(t, err)
	assert.Contains(t, content, "-END", "pane should contain end marker")
}
