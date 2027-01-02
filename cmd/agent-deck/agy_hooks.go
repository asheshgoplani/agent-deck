package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Keep native protojson fields separate from the Claude/Cursor envelope.
// Missing counters and continuation flags must never start another turn.
type agyHookPayload struct {
	AgyEvent         string  `json:"hookEventName"`
	AgyConversation  string  `json:"conversationId"`
	RootConversation string  `json:"rootConversationId"`
	Invocation       *int    `json:"invocationNum"`
	Continuation     *bool   `json:"continuationActive"`
	FullyIdle        bool    `json:"fullyIdle"`
	Termination      string  `json:"terminationReason"`
	Execution        *int    `json:"executionNum"`
	Error            *string `json:"error"`
}

// An inherited instance ID can also belong to a nested invocation. Require
// the registered native conversation, without adopting a hook-supplied ID.
// This correlates status only. It never grants authority to consume records.
func matchesAgyHook(id, conversation string, until time.Time) bool {
	profile, err := session.ResolveProfileForStorageQuiet(os.Getenv("AGENTDECK_PROFILE"))
	if err != nil {
		return false
	}
	store, err := session.NewLiveReadOnlyStorageWithProfile(profile)
	if err != nil {
		return false
	}
	defer store.Close()
	return store.MatchesAgyConversation(id, conversation, until)
}

func handleAgyHook(id string, p agyHookPayload, receivedAt time.Time) {
	var until time.Time
	status := "waiting"
	switch p.AgyEvent {
	case "SessionStart":
		until = receivedAt.Add(6 * time.Second)
	case "PreInvocation":
		status = "running"
		if p.Invocation == nil || *p.Invocation != 0 {
			return
		}
	case "Stop":
		if !p.FullyIdle {
			return
		}
	default:
		return
	}
	if p.AgyConversation == "" || p.RootConversation != p.AgyConversation || !matchesAgyHook(id, p.AgyConversation, until) {
		return
	}
	// A continuation is still part of the current turn. Wait for its own
	// Stop before publishing the waiting edge or incrementing turn_seq.
	canContinue := p.AgyEvent == "Stop" && p.Continuation != nil && !*p.Continuation &&
		p.Execution != nil && *p.Execution == 0 &&
		p.Termination == "NO_TOOL_CALL" && p.Error != nil && *p.Error == ""
	pending := (canContinue || p.AgyEvent == "PreInvocation") && session.InboxHasPending(id)
	continuing := canContinue && pending
	event := p.AgyEvent
	if continuing {
		event, status = "AgyContinuation", "running"
	}
	if !writeHookStatusFull(id, status, p.AgyConversation, event, "", "", "", doneScanResult{}, receivedAt, piRunInfo{}, "") || !pending {
		return
	}
	// No event bodies or credentials in a system message. A hook can time
	// out after printing. Keep the inbox pending until its normal consumer
	// handles it, even when the reminder reached the model.
	const reminder = "Agent Deck has pending inbox records. Use agent-deck inbox peek to inspect them."
	switch {
	case p.AgyEvent == "PreInvocation":
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]string{"systemMessage": reminder}}}})
	case continuing:
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"decision": "continue", "reason": reminder})
	}
}

// Allow only a change of executable path, preserving exact event,
// timeout and argument ownership. Never run or source the old command.
func ownedAgyGroup(raw json.RawMessage, expected map[string][]map[string]any) bool {
	var previous map[string][]map[string]any
	if json.Unmarshal(raw, &previous) != nil || len(previous) != len(expected) {
		return false
	}
	old := ""
	for event, hooks := range previous {
		if len(hooks) != 1 || len(expected[event]) != 1 {
			return false
		}
		cmd, ok := hooks[0]["command"].(string)
		args, err := splitShellTokens(cmd)
		if !ok || err != nil || len(args) != 2 || !filepath.IsAbs(args[0]) ||
			cmd != shellescape.Quote(args[0])+" hook-handler" || (old != "" && cmd != old) {
			return false
		}
		old = cmd
		hooks[0]["command"] = expected[event][0]["command"]
	}
	return reflect.DeepEqual(previous, expected)
}

// Antigravity uses a map of named groups. Own only the exact group we
// install and preserve all other groups, including unknown fields.
func configureAgyHooks(install bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := filepath.Join(home, ".gemini", "config", "hooks.json")
	for _, dir := range []string{filepath.Join(home, ".gemini"), filepath.Dir(path)} {
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			if !install {
				return nil
			}
			if err := os.Mkdir(dir, 0700); err != nil {
				return err
			}
		} else if err != nil || !info.IsDir() {
			return fmt.Errorf("invalid Antigravity configuration directory")
		}
	}
	if _, err := os.Lstat(path); !install && os.IsNotExist(err) {
		return nil
	}
	lock, err := session.AcquireConfigFileLock(path)
	if err != nil {
		return err
	}
	defer lock.Release()
	groups := map[string]json.RawMessage{}
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("hooks.json must be a regular file")
		}
		f, info, err := session.OpenHookFileNoFollow(path)
		if err != nil {
			return err
		}
		defer f.Close()
		const maxSize = 4 << 20
		if !os.SameFile(info, fi) || info.Size() > maxSize {
			return fmt.Errorf("hooks.json changed or exceeds size limit")
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
		if err != nil {
			return err
		}
		if int64(len(raw)) != info.Size() || json.Unmarshal(raw, &groups) != nil || groups == nil {
			return fmt.Errorf("invalid hooks.json object")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	group := map[string][]map[string]any{}
	for _, event := range []string{"SessionStart", "PreInvocation", "Stop"} {
		group[event] = []map[string]any{{"type": "command", "command": shellescape.Quote(exe) + " hook-handler", "timeout": float64(10)}}
	}
	const key = "agent-deck"
	old, exists := groups[key]
	if exists && !ownedAgyGroup(old, group) {
		return fmt.Errorf("existing agent-deck hook group differs, leaving it untouched")
	}
	if !exists && !install {
		return nil
	}
	if install {
		groups[key], err = json.Marshal(group)
		if err != nil {
			return err
		}
	} else {
		delete(groups, key)
	}
	data, err := json.MarshalIndent(groups, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.ReplacePrivate(path, append(data, '\n'))
}
