package ui

import (
	"errors"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/telemetry"
	tea "github.com/charmbracelet/bubbletea"
)

// telemetryUploadInterval is how often the TUI checks for an upload. The
// telemetry package decides whether one is due (every 6 hours, completed
// hours only, never on the consent day); this is only the check cadence.
const telemetryUploadInterval = time.Hour

// telemetryUploadTickMsg re-arms the hourly upload check.
type telemetryUploadTickMsg struct{}

// homeTelemetry is the TUI's opt-in telemetry state. Every call below is a
// no-op without consent: the telemetry package checks consent, TTY and all
// kill switches itself.
type homeTelemetry struct {
	sampler   *telemetry.Sampler
	startedAt time.Time
	started   bool
	closeOnce sync.Once

	attachTool string
	attachAt   time.Time
}

func telemetryUploadTick() tea.Cmd {
	return tea.Tick(telemetryUploadInterval, func(time.Time) tea.Msg { return telemetryUploadTickMsg{} })
}

// telemetrySummary snapshots the loaded fleet on the TUI goroutine.
func (h *Home) telemetrySummary() session.TelemetrySummary {
	h.instancesMu.RLock()
	defer h.instancesMu.RUnlock()
	groups := 0
	if h.groupTree != nil {
		groups = h.groupTree.GroupCount()
	}
	return session.SummarizeForTelemetry(h.instances, groups)
}

// telemetryFirstLoad records this TUI's start once the fleet is loaded,
// starts hourly sampling, and snapshots the environment (once per day).
func (h *Home) telemetryFirstLoad() tea.Cmd {
	if h.tel.started {
		return nil
	}
	h.tel.started = true
	h.tel.startedAt = time.Now()
	h.tel.sampler = telemetry.NewSampler()
	alone := h.tel.sampler != nil
	sum := h.telemetrySummary()
	return func() tea.Msg {
		telemetry.TUIStarted(session.TelemetryFleet(sum), alone)
		telemetry.EnvSnapshot(session.TelemetryEnv())
		return nil
	}
}

// telemetryGranted records the consent events right after a durable grant.
func (h *Home) telemetryGranted(msg telemetryGrantedMsg) tea.Cmd {
	sum := h.telemetrySummary()
	var fleet *telemetry.FleetCounts
	if msg.source == telemetry.SourceTUIFirstRun {
		f := session.TelemetryFleet(sum)
		fleet = &f
	}
	if h.tel.sampler == nil {
		h.tel.sampler = telemetry.NewSampler()
	}
	// The sampler may have run since first load; nothing observed before
	// the grant belongs in this hour's activity.hourly.
	h.tel.sampler.Reset()
	return func() tea.Msg {
		telemetry.AfterConsent(msg.source, msg.previous, session.TelemetryBaseline(sum), fleet)
		telemetry.EnvSnapshot(session.TelemetryEnv())
		return nil
	}
}

// telemetrySample feeds the status poll to the hourly sampler.
func (h *Home) telemetrySample() {
	if h.tel.sampler == nil {
		return
	}
	h.tel.sampler.Observe(func() []telemetry.SessionSample {
		h.instancesMu.RLock()
		defer h.instancesMu.RUnlock()
		out := make([]telemetry.SessionSample, 0, len(h.instances))
		for _, inst := range h.instances {
			// A non-blocking copy: the sample runs on the update loop (#3639).
			f, _ := h.sessionFields(inst)
			out = append(out, telemetry.SessionSample{
				Tool:   f.Tool,
				Status: telemetry.SessionStatus(f.Status),
			})
		}
		return out
	})
}

// telemetryAttachStart remembers the attached session's tool and start.
func (h *Home) telemetryAttachStart(inst *session.Instance) {
	h.tel.attachTool = h.sessionTool(inst)
	h.tel.attachAt = time.Now()
}

// telemetryAttachEnd records the attach that just returned.
func (h *Home) telemetryAttachEnd() tea.Cmd {
	if h.tel.attachAt.IsZero() {
		return nil
	}
	tool, d := h.tel.attachTool, time.Since(h.tel.attachAt)
	h.tel.attachAt = time.Time{}
	return func() tea.Msg {
		telemetry.Attached(tool, telemetry.AttachTUI, d)
		return nil
	}
}

// CloseTelemetry flushes the current activity hour and app.exit to the
// local spool. It never touches the network and runs at most once. A panic
// exit is also an error (area tui, kind panic), so it shows in error counts.
func (h *Home) CloseTelemetry(kind telemetry.ExitKind) {
	h.tel.closeOnce.Do(func() {
		if kind == telemetry.ExitPanic {
			telemetry.ErrorOccurred(telemetry.AreaTUI, telemetry.KindPanic, "")
		}
		if !h.tel.started {
			return
		}
		h.tel.sampler.Close()
		telemetry.TUIExited(time.Since(h.tel.startedAt), kind)
	})
}

// CloseTelemetryAfterRun records how tea.Program.Run ended, from its error.
// bubbletea returns ErrProgramPanic (wrapped in ErrProgramKilled) after it
// recovers a panic in Update, View or a Cmd: that is the one panic report,
// app.exit kind=panic plus error area=tui kind=panic. ErrInterrupted is a
// SIGINT bubbletea saw first, recorded like agent-deck's own signal close.
// Any other error means the terminal could not be run (TTY or raw mode
// setup); it is an error classified by type, and app.exit is left out
// because none of its kinds describe it. All paths share CloseTelemetry's
// once guard, so a signal close racing behind adds nothing.
func (h *Home) CloseTelemetryAfterRun(err error) {
	switch {
	case err == nil:
		kind := telemetry.ExitQuit
		if _, ok := h.RestartTarget(); ok {
			kind = telemetry.ExitUpdateRestart
		}
		h.CloseTelemetry(kind)
	case errors.Is(err, tea.ErrProgramPanic):
		h.CloseTelemetry(telemetry.ExitPanic)
	case errors.Is(err, tea.ErrInterrupted):
		h.CloseTelemetry(telemetry.ExitSignal)
	default:
		h.tel.closeOnce.Do(func() {
			telemetry.ErrorOccurred(telemetry.AreaTUI, telemetry.ErrKindOf(err), "")
			h.tel.sampler.Close()
		})
	}
}

// telemetryDisabledMsg carries the result of turning telemetry off from
// the Settings Privacy row.
type telemetryDisabledMsg struct{ err error }

// telemetryDisable is telemetry.Disable (a seam for tests).
var telemetryDisable = telemetry.Disable

// togglePrivacyFromSettings handles the Settings Privacy row: turning off is
// immediate; turning on opens the same consent question as the first run.
// Disable can wait for an in-flight send's send lock, so it runs off the
// TUI goroutine.
func (h *Home) togglePrivacyFromSettings() tea.Cmd {
	st := telemetry.LoadState()
	if ok, _ := telemetry.Enabled(st); ok {
		return func() tea.Msg {
			return telemetryDisabledMsg{err: telemetryDisable(Version, time.Now())}
		}
	}
	if h.telemetryDialog != nil && h.telemetryDialog.ShowFromSettings(Version, st) {
		h.telemetryDialog.SetSize(h.width, h.height)
	}
	return nil
}

// telemetryFeatureFromTUI counts one TUI feature use (feature.daily) after
// its outcome is known. It runs off the TUI goroutine like the other
// telemetry writes; without consent it is a no-op.
func telemetryFeatureFromTUI(f telemetry.Feature, failed bool) tea.Cmd {
	return func() tea.Msg {
		telemetry.FeatureUsed(f, failed)
		return nil
	}
}

// telemetrySentFromTUI counts one message typed in the TUI and submitted to
// a session (send.daily, via=tui). Only the length bucket of chars is kept.
func telemetrySentFromTUI(tool string, chars int) tea.Cmd {
	return func() tea.Msg {
		telemetry.MessageSent(tool, telemetry.SendTUI, chars, false)
		return nil
	}
}
