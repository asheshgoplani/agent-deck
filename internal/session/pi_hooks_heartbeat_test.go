package session

import (
	"os"
	"strings"
	"testing"
)

// pi fires no event while a tool call runs. A long call (a build, a remote
// shell) would let the turn_start "running" record age out of the hook window,
// so the extension sends a tool_heartbeat on a timer while any tool executes.
// These tests drive the real shipped source under node, with the heartbeat
// interval cut to milliseconds, and read back what it handed to hook-handler.

const piHeartbeatDriver = `import ext from "` + "%EXT%" + `";
import { appendFileSync, readFileSync } from "node:fs";
const handlers = {};
ext({ on(ev, h) { handlers[ev] = h; } });
const ctx = { cwd: process.cwd(), sessionManager: { getSessionId() { return "pi-sess-1"; }, getSessionFile() { return "/tmp/pi-sess-1.jsonl"; } } };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
for (const step of JSON.parse(readFileSync(process.argv[2], "utf8"))) {
  // Older extensions ignore tool events. Replay them so the assertions can
  // report missing heartbeats on the merge base.
  if (step.event !== "sleep" && (handlers[step.event] || !step.event.startsWith("tool_execution_"))) {
    if (!handlers[step.event]) throw new Error("extension has no " + step.event + " handler");
    await handlers[step.event](step.payload ? { type: step.event, ...step.payload } : undefined, ctx);
  }
  if (step.sleepMs) await sleep(step.sleepMs);
  appendFileSync(process.env.PI_TEST_REC, JSON.stringify({ marker: step.event }) + "\n");
}
await sleep(300); // let the last hook-handler child finish writing
`

// piHeartbeatHarness is the settle harness with a driver that can wait, and the
// heartbeat interval set to hbMs.
func piHeartbeatHarness(t *testing.T, hbMs string) *piHarness {
	t.Helper()
	h := newPiHarness(t)
	driver := strings.Replace(piHeartbeatDriver, "%EXT%", h.extPath, 1)
	if err := os.WriteFile(h.drvPath, []byte(driver), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTDECK_PI_HEARTBEAT_MS", hbMs)
	return h
}

func piToolStart(id string) piStep {
	return piStep{Event: "tool_execution_start", Payload: map[string]any{"toolCallId": id, "toolName": "zone_exec", "args": map[string]any{}}}
}

func piToolEnd(id string) piStep {
	return piStep{Event: "tool_execution_end", Payload: map[string]any{"toolCallId": id, "toolName": "zone_exec", "result": map[string]any{}, "isError": false}}
}

func piRunOpen() []piStep {
	return []piStep{
		{Event: "agent_start", Payload: map[string]any{}},
		{Event: "turn_start", Payload: map[string]any{"turnIndex": 0, "timestamp": 1791072000000}},
	}
}

// heartbeats returns every tool_heartbeat payload sent, in order, and the
// position of each among all payloads.
func heartbeats(sent []piSent) (hb []map[string]any, positions []int) {
	n := 0
	for _, s := range sent {
		for _, p := range s.Payloads {
			if str(p, "hook_event_name") == "tool_heartbeat" {
				hb = append(hb, p)
				positions = append(positions, n)
			}
			n++
		}
	}
	return hb, positions
}

func allPayloads(sent []piSent) []map[string]any {
	var all []map[string]any
	for _, s := range sent {
		all = append(all, s.Payloads...)
	}
	return all
}

func TestPiHookExtension_HeartbeatsWhileAToolRunsAndStopsWhenItEnds(t *testing.T) {
	h := piHeartbeatHarness(t, "40")
	steps := append(piRunOpen(),
		piToolStart("call-1"),
		piStep{Event: "sleep", SleepMs: 250},
		piToolEnd("call-1"),
		piStep{Event: "sleep", SleepMs: 150},
	)
	sent := h.run(steps)

	hb, _ := heartbeats(sent)
	if len(hb) < 2 {
		t.Fatalf("a tool ran for 250 ms at a 40 ms interval and sent %d heartbeats, want at least 2", len(hb))
	}
	turnStart := sent[1].Payloads[0] // agent_start sends nothing; turn_start sends one payload
	for _, p := range hb {
		if str(p, "source") != "pi" || p["settles"] != true || str(p, "run_id") == "" || str(p, "run_id") != str(turnStart, "run_id") {
			t.Errorf("heartbeat must carry the run's identity (source pi, settles, run_id %q): %v", str(turnStart, "run_id"), p)
		}
	}
	// The tool ended 150 ms before the script did: nothing more may be sent then.
	endIdx := -1
	for i, s := range sent {
		if s.Event == "tool_execution_end" {
			endIdx = i
		}
	}
	for _, s := range sent[endIdx+1:] {
		for _, p := range s.Payloads {
			if str(p, "hook_event_name") == "tool_heartbeat" {
				t.Errorf("heartbeat sent after the tool ended: %v", p)
			}
		}
	}
}

func TestPiHookExtension_NoHeartbeatWhenNoToolRuns(t *testing.T) {
	h := piHeartbeatHarness(t, "40")
	steps := append(piRunOpen(), piStep{Event: "sleep", SleepMs: 250})
	if hb, _ := heartbeats(h.run(steps)); len(hb) != 0 {
		t.Errorf("no tool ran, but %d heartbeats were sent: the turn's own events cover it: %v", len(hb), hb)
	}
}

func TestPiHookExtension_HeartbeatKeepsGoingUntilTheLastParallelToolEnds(t *testing.T) {
	h := piHeartbeatHarness(t, "40")
	steps := append(piRunOpen(),
		piToolStart("call-1"),
		piToolStart("call-2"),
		piToolEnd("call-1"),
		piStep{Event: "sleep", SleepMs: 200},
		piToolEnd("call-2"),
		piStep{Event: "sleep", SleepMs: 150},
	)
	sent := h.run(steps)

	firstEnd := -1
	for i, s := range sent {
		if s.Event == "tool_execution_end" && firstEnd < 0 {
			firstEnd = i
		}
	}
	var after int
	for _, s := range sent[firstEnd+1:] {
		for _, p := range s.Payloads {
			if str(p, "hook_event_name") == "tool_heartbeat" {
				after++
			}
		}
	}
	if after < 2 {
		t.Fatalf("call-2 was still running for 200 ms after call-1 ended, but only %d heartbeats followed", after)
	}
}

// pi ends a turn without a tool_execution_end for a tool the user aborted. The
// turn's end must stop the timer, or the heartbeat would keep a finished turn
// "running".
func TestPiHookExtension_TurnEndStopsTheHeartbeatEvenWithoutAToolEnd(t *testing.T) {
	h := piHeartbeatHarness(t, "40")
	steps := append(piRunOpen(),
		piToolStart("call-1"),
		piStep{Event: "sleep", SleepMs: 120},
		piStep{Event: "turn_end", Payload: piTurnEndPayload("", "entry-1", "completed")},
		piStep{Event: "sleep", SleepMs: 250},
	)
	all := allPayloads(h.run(steps))

	turnEnd := -1
	for i, p := range all {
		if str(p, "hook_event_name") == "turn_end" {
			turnEnd = i
		}
	}
	if turnEnd < 0 {
		t.Fatal("test setup: no turn_end was sent")
	}
	for _, p := range all[turnEnd+1:] {
		if str(p, "hook_event_name") == "tool_heartbeat" {
			t.Errorf("heartbeat sent after turn_end: %v", p)
		}
	}
}

// An interrupted run may miss tool_execution_end, turn_end and agent_settled.
// Only the first run has a tool, so only that run should send heartbeats.
func TestPiHookExtension_NewPromptStopsInterruptedToolHeartbeat(t *testing.T) {
	h := piHeartbeatHarness(t, "40")
	steps := append(piRunOpen(),
		piToolStart("interrupted"),
		piStep{Event: "sleep", SleepMs: 250},
		piStep{Event: "before_agent_start", Payload: map[string]any{}},
	)
	steps = append(steps, piRunOpen()...)
	steps = append(steps, piStep{Event: "sleep", SleepMs: 250})
	sent := h.run(steps)

	// A heartbeat can arrive in the same step as a turn_start.
	var runs []string
	for _, p := range allPayloads(sent) {
		if str(p, "hook_event_name") == "turn_start" {
			runs = append(runs, str(p, "run_id"))
		}
	}
	if len(runs) != 2 || runs[0] == "" || runs[1] == "" || runs[0] == runs[1] {
		t.Fatalf("want two distinct run IDs, got %v", runs)
	}
	hb, _ := heartbeats(sent)
	if len(hb) == 0 {
		t.Fatal("the first run sent no heartbeat while its tool was running")
	}
	for _, p := range hb {
		if got := str(p, "run_id"); got != runs[0] {
			t.Fatalf("interrupted tool sent a heartbeat for run %q, want only %q", got, runs[0])
		}
	}
}
