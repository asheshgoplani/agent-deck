package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/recall"
	"github.com/asheshgoplani/agent-deck/internal/recall/reader"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// discoverUsage is the whole `agent-deck discover --help` text. It is
// pinned by testdata/goldens/help_discover.golden and docs/reference/cli.md.
const discoverUsage = `Usage: agent-deck discover [--json] [--days N] [--limit N]

List what you could bring into Agent Deck: live tmux sessions this profile
does not track, and your most recent conversations of Claude Code, Codex,
Gemini, OpenCode, pi and Hermes. Strictly read-only: nothing is imported,
started or written (no state.db, no recall index, no new files), and tmux
is only queried.

Recent conversations come from the same transcript locations the recall
index reads. Only a few hundred KiB of each transcript is read, enough for
its title and working directory. Left out: conversations this profile
already tracks (by harness session id), subagent and sidechain transcripts,
and anything that is, or resolves through a symlink to, a path outside
$HOME. Sorted by last activity, newest first.

Flags:
  --json        machine-readable output (fields below)
  --days N      only conversations active in the last N days (1-90, default 14)
  --limit N     at most N recent conversations (1-200, default 25)

JSON fields:
  tmux[]        live tmux sessions not tracked by this profile
    name          tmux session name
    cwd           working directory of its active pane
    command       command running in its active pane
    created       when the session was created (RFC3339)
    agent_deck    true for an agentdeck_* session no profile entry points at
  recent[]      recent conversations not tracked by this profile
    harness       claude, codex, gemini, opencode, pi or hermes
    native_id     the harness's own conversation id
    title         sanitized title (or first prompt), at most 80 columns
    cwd           working directory the conversation ran in ("" if unknown)
    last_active   last write to the transcript (RFC3339)
    resume_hint   a shell command that resumes it, e.g. "claude --resume <id>"
                  ("" when the harness has no resume-by-id command)
    transcript    the transcript file (or database#id for Hermes)

Examples:
  agent-deck discover
  agent-deck discover --json --days 30 --limit 50
`

const (
	discoverDefaultDays  = 14
	discoverMaxDays      = 90
	discoverDefaultLimit = 25
	discoverMaxLimit     = 200
	// discoverTitleMax is the title cap in terminal columns.
	discoverTitleMax = 80
	// discoverFileBytes caps what is read of one transcript.
	discoverFileBytes = 256 << 10
	// discoverFileTime caps the wall time spent on one transcript.
	discoverFileTime = 2 * time.Second
	// discoverParseFactor bounds how many transcripts are opened for one
	// result slot (some yield nothing: empty or aborted conversations).
	discoverParseFactor = 4
)

type discoverOptions struct {
	Days  int
	Limit int
	JSON  bool
}

type discoverReport struct {
	Tmux   []discoverTmuxSession `json:"tmux"`
	Recent []discoverRecent      `json:"recent"`
}

type discoverTmuxSession struct {
	Name      string `json:"name"`
	CWD       string `json:"cwd"`
	Command   string `json:"command,omitempty"`
	Created   string `json:"created,omitempty"`
	AgentDeck bool   `json:"agent_deck"`
}

type discoverRecent struct {
	Harness    string `json:"harness"`
	NativeID   string `json:"native_id"`
	Title      string `json:"title"`
	CWD        string `json:"cwd"`
	LastActive string `json:"last_active"`
	ResumeHint string `json:"resume_hint"`
	Transcript string `json:"transcript"`
}

// discoverLiveTmux lists the live tmux sessions another profile does not
// own. A variable so tests never reach a tmux server.
var discoverLiveTmux = func(profile string) ([]discoverTmuxSession, error) {
	if err := ensureTmuxInPath(); err != nil {
		return nil, nil // no tmux, no live sessions
	}
	sessions, err := session.ImportableTmuxSessions(profile)
	if err != nil {
		return nil, err
	}
	out := make([]discoverTmuxSession, 0, len(sessions))
	for _, s := range sessions {
		d := discoverTmuxSession{Name: s.Name, CWD: s.WorkDir, Command: s.Command,
			AgentDeck: strings.HasPrefix(s.Name, tmux.SessionPrefix)}
		if !s.Created.IsZero() {
			d.Created = s.Created.UTC().Format(time.RFC3339)
		}
		out = append(out, d)
	}
	return out, nil
}

func handleDiscover(profile string, args []string) {
	if len(args) > 0 && args[0] == "help" {
		fmt.Print(discoverUsage)
		return
	}
	opts, err := parseDiscoverArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := runDiscover(ctx, os.Stdout, profile, opts, time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
}

// parseDiscoverArgs parses and bounds the discover flags.
func parseDiscoverArgs(args []string) (discoverOptions, error) {
	fs := flag.NewFlagSet("discover", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), discoverUsage) }
	jsonOut := fs.Bool("json", false, "machine-readable output")
	days := fs.Int("days", discoverDefaultDays, "only conversations active in the last N days")
	limit := fs.Int("limit", discoverDefaultLimit, "at most N recent conversations")
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		return discoverOptions{}, err
	}
	if fs.NArg() > 0 {
		return discoverOptions{}, fmt.Errorf("discover takes no arguments, got %q", strings.Join(fs.Args(), " "))
	}
	if *days < 1 || *days > discoverMaxDays {
		return discoverOptions{}, fmt.Errorf("--days must be between 1 and %d, got %d", discoverMaxDays, *days)
	}
	if *limit < 1 || *limit > discoverMaxLimit {
		return discoverOptions{}, fmt.Errorf("--limit must be between 1 and %d, got %d", discoverMaxLimit, *limit)
	}
	return discoverOptions{Days: *days, Limit: *limit, JSON: *jsonOut}, nil
}

// runDiscover builds and prints the discover report. It only reads: the
// profile's state.db is opened read-only (never created), transcripts are
// opened read-only and partially, and tmux is only listed.
func runDiscover(ctx context.Context, w io.Writer, profile string, opts discoverOptions, now time.Time) error {
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return fmt.Errorf("resolving profile: %w", err)
	}
	ids, names, err := discoverTracked(resolved)
	if err != nil {
		return err
	}
	rep := discoverReport{Tmux: []discoverTmuxSession{}, Recent: []discoverRecent{}}
	live, err := discoverLiveTmux(resolved)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: listing tmux sessions: %v\n", err)
	}
	for _, s := range live {
		if !names[s.Name] {
			rep.Tmux = append(rep.Tmux, s)
		}
	}
	sort.Slice(rep.Tmux, func(i, j int) bool { return rep.Tmux[i].Name < rep.Tmux[j].Name })
	rep.Recent = discoverRecentConversations(ctx, ids, opts, now)

	if opts.JSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	return renderDiscover(w, rep, opts)
}

// discoverTracked returns the harness session ids and tmux names of every
// session the profile tracks (archived ones included). A profile without a
// state.db tracks nothing; the database is never created. When its WAL
// sidecars exist (an agent-deck process has it open) it is read live, so
// sessions not yet checkpointed count; otherwise it is opened immutable,
// which creates no -wal/-shm file.
func discoverTracked(profile string) (ids, names map[string]bool, err error) {
	ids, names = map[string]bool{}, map[string]bool{}
	open := session.NewReadOnlyStorageWithProfile
	if dbPath, perr := session.GetDBPathForProfile(profile); perr == nil && discoverFileExists(dbPath+"-wal") && discoverFileExists(dbPath+"-shm") {
		open = session.NewLiveReadOnlyStorageWithProfile
	}
	storage, err := open(profile)
	if errors.Is(err, os.ErrNotExist) {
		return ids, names, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("opening the sessions of profile %q: %w", profile, err)
	}
	defer storage.Close()
	data, _, err := storage.LoadLite()
	if err != nil {
		return nil, nil, fmt.Errorf("loading the sessions of profile %q: %w", profile, err)
	}
	for _, d := range data {
		if d == nil {
			continue
		}
		for _, id := range []string{d.ClaudeSessionID, d.CodexSessionID, d.GeminiSessionID, d.OpenCodeSessionID,
			d.HermesSessionID, d.KimiSessionID, d.AntigravitySessionID, d.GenericSessionID} {
			if id = strings.TrimSpace(id); id != "" {
				ids[id] = true
			}
		}
		if d.TmuxSession != "" {
			names[d.TmuxSession] = true
		}
	}
	return ids, names, nil
}

// discoverCandidate is one transcript found by a recall reader, with the
// root it was found under (for the resume hint's config dir).
type discoverCandidate struct {
	ref  reader.SourceRef
	rd   reader.Reader
	root reader.Root
}

// discoverRecentConversations walks the recall roots (session.RecallRoots,
// the same set the recall index reads) with the recall readers' own
// discovery, keeps what is recent, untracked, not a subagent and inside
// $HOME, and reads the newest of them partially for title and cwd.
func discoverRecentConversations(ctx context.Context, tracked map[string]bool, opts discoverOptions, now time.Time) []discoverRecent {
	out := []discoverRecent{}
	home := discoverHomeDir()
	if home == "" {
		return out
	}
	cutoff := now.Add(-time.Duration(opts.Days) * 24 * time.Hour).UnixNano()
	byHarness := map[string]reader.Reader{}
	for _, rd := range reader.Registry() {
		byHarness[rd.Harness()] = rd
	}
	seen := map[[2]uint64]bool{}
	var cands []discoverCandidate
	for _, root := range session.RecallRoots() {
		rd := byHarness[root.Harness]
		if rd == nil || !discoverInside(root.Dir, home) {
			continue
		}
		_ = rd.Discover(ctx, []reader.Root{root}, func(ref reader.SourceRef) error {
			if ref.IsSidechain || ref.MtimeNS < cutoff || tracked[ref.NativeID] {
				return nil
			}
			if ref.Ino != 0 {
				key := [2]uint64{ref.Dev, ref.Ino}
				if seen[key] {
					return nil
				}
				seen[key] = true
			}
			cands = append(cands, discoverCandidate{ref: ref, rd: rd, root: root})
			return nil
		})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i].ref, cands[j].ref
		if a.MtimeNS != b.MtimeNS {
			return a.MtimeNS > b.MtimeNS
		}
		if a.Harness != b.Harness {
			return a.Harness < b.Harness
		}
		return a.NativeID < b.NativeID
	})
	attempts := opts.Limit * discoverParseFactor
	for _, c := range cands {
		if len(out) >= opts.Limit || attempts <= 0 || ctx.Err() != nil {
			break
		}
		if !discoverInside(discoverFilePath(c.ref), home) {
			continue
		}
		if c.ref.Harness == reader.HarnessCodex && session.CodexRolloutIsChildThread(c.ref.Path) {
			continue
		}
		attempts--
		r, ok := discoverRead(ctx, c)
		if !ok || tracked[r.NativeID] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// discoverSink keeps what discover needs from a reader's stream: the
// session's id, cwd and title, and the first real user prompt as the
// fallback title.
type discoverSink struct {
	native, cwd, title, prompt string
	sessions                   int
}

func (s *discoverSink) Session(x reader.Session) {
	s.sessions++
	if s.native == "" {
		s.native = x.NativeID
	}
	if s.cwd == "" {
		s.cwd = x.CWD
	}
	if x.Title != "" {
		s.title = x.Title // a later title (a rename) wins
	}
}

func (s *discoverSink) Msg(m reader.Msg) error {
	if s.prompt != "" || m.Role != recall.RoleUser || m.IsMeta || m.IsToolResult || m.IsInterrupt || m.IsCompact {
		return nil
	}
	if t := strings.TrimSpace(m.Text); t != "" && !strings.HasPrefix(t, "<") {
		s.prompt = t
	}
	return nil
}

func (s *discoverSink) ToolCall(reader.ToolCall) error { return nil }
func (s *discoverSink) Usage(reader.Usage) error       { return nil }
func (s *discoverSink) Count(reader.Counter, int64)    {}

// discoverRead reads the head of one transcript (at most discoverFileBytes
// and discoverFileTime) through its recall reader. ok is false when the
// transcript holds no conversation yet.
func discoverRead(ctx context.Context, c discoverCandidate) (discoverRecent, bool) {
	sink := &discoverSink{}
	_, err := c.rd.Ingest(ctx, c.ref, 0, sink, reader.NewBudget(discoverFileTime, discoverFileBytes))
	if err != nil && !errors.Is(err, reader.ErrBudget) && sink.sessions == 0 {
		return discoverRecent{}, false
	}
	if sink.sessions == 0 && sink.prompt == "" {
		return discoverRecent{}, false
	}
	native := c.ref.NativeID
	if native == "" {
		native = sink.native
	}
	title := sink.title
	if strings.TrimSpace(title) == "" {
		title = sink.prompt
	}
	r := discoverRecent{
		Harness:    c.ref.Harness,
		NativeID:   native,
		Title:      discoverCleanTitle(title),
		CWD:        sink.cwd,
		LastActive: time.Unix(0, c.ref.MtimeNS).UTC().Format(time.RFC3339),
		Transcript: c.ref.Path,
	}
	r.ResumeHint = discoverResumeHint(c, r)
	return r, true
}

// discoverCleanTitle makes a title safe and short: escape sequences and
// control characters go, whitespace runs collapse, and it is cut to
// discoverTitleMax columns.
func discoverCleanTitle(s string) string {
	s = strings.Join(strings.Fields(termtext.CleanText(s)), " ")
	return truncateWidth(termtext.CleanField(s), discoverTitleMax)
}

// discoverResumeHint is the command that resumes the conversation in its
// own directory and, when it is not the harness default, its config home.
func discoverResumeHint(c discoverCandidate, r discoverRecent) string {
	q := shellescape.Quote
	id := r.NativeID
	var cmd, env string
	switch r.Harness {
	case reader.HarnessClaude:
		cmd = "claude --resume " + q(id)
		env = discoverHomeEnv("CLAUDE_CONFIG_DIR", c.root.Dir, ".claude")
	case reader.HarnessCodex:
		cmd = "codex resume " + q(id)
		env = discoverHomeEnv("CODEX_HOME", c.root.Dir, ".codex")
	case reader.HarnessOpenCode:
		cmd = "opencode --session " + q(id)
	case reader.HarnessHermes:
		cmd = "hermes --resume " + q(id)
	case reader.HarnessPi:
		cmd = "pi --session " + q(c.ref.Path)
	default:
		// Gemini's file name is not an id `gemini --resume` accepts.
		return ""
	}
	if env != "" {
		cmd = env + " " + cmd
	}
	if r.CWD != "" {
		cmd = "cd " + q(r.CWD) + " && " + cmd
	}
	return cmd
}

// discoverHomeEnv returns NAME=dir when dir is not ~/<base>, the harness's
// own default home.
func discoverHomeEnv(name, dir, base string) string {
	home, err := os.UserHomeDir()
	if err != nil || dir == "" {
		return ""
	}
	if filepath.Clean(dir) == filepath.Join(home, base) {
		return ""
	}
	return name + "=" + shellescape.Quote(dir)
}

func discoverFileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// discoverHomeDir is $HOME with symlinks resolved ("" when unknown).
func discoverHomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		return real
	}
	return filepath.Clean(home)
}

// discoverFilePath is the file a source lives in: Hermes sources are
// rows of one database (<state.db>#<id>).
func discoverFilePath(ref reader.SourceRef) string {
	if ref.Harness == reader.HarnessHermes {
		if ref.Aux != "" {
			return ref.Aux
		}
		p, _, _ := strings.Cut(ref.Path, "#")
		return p
	}
	return ref.Path
}

// discoverInside reports whether path, after resolving symlinks, is home
// or under it. A path that cannot be resolved is not.
func discoverInside(path, home string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	return real == home || strings.HasPrefix(real, home+string(os.PathSeparator))
}

// renderDiscover prints the human view: live tmux sessions, then recent
// conversations, newest first.
func renderDiscover(w io.Writer, rep discoverReport, opts discoverOptions) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "Untracked tmux sessions (%d)\n", len(rep.Tmux))
	if len(rep.Tmux) == 0 {
		fmt.Fprintln(tw, "  none")
	} else {
		fmt.Fprintln(tw, "  NAME\tCWD\tCOMMAND")
		for _, s := range rep.Tmux {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", termtext.CleanField(s.Name), termtext.CleanField(s.CWD), termtext.CleanField(s.Command))
		}
	}
	fmt.Fprintln(tw)
	fmt.Fprintf(tw, "Recent conversations, last %d days (%d)\n", opts.Days, len(rep.Recent))
	if len(rep.Recent) == 0 {
		fmt.Fprintln(tw, "  none")
	} else {
		fmt.Fprintln(tw, "  HARNESS\tLAST ACTIVE\tCWD\tTITLE")
		for _, r := range rep.Recent {
			when := r.LastActive
			if t, err := time.Parse(time.RFC3339, r.LastActive); err == nil {
				when = t.Local().Format("2006-01-02 15:04")
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", r.Harness, when, termtext.CleanField(r.CWD), r.Title)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(rep.Recent) > 0 {
		fmt.Fprintln(w, "\nResume commands:")
		for _, r := range rep.Recent {
			if r.ResumeHint != "" {
				fmt.Fprintf(w, "  %s\n", termtext.CleanField(r.ResumeHint))
			}
		}
	}
	fmt.Fprintln(w, "\nNothing was imported. Use --json for machine-readable output.")
	return nil
}
