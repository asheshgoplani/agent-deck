package security

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// errNotSupported marks a probe that has no source on this OS.
var errNotSupported = errors.New("not supported on this OS")

// lastLongTime is a `last -F` login time ("Sat Dec  5 10:11:12 2026");
// lastShortTime is plain BSD/macOS `last` ("Sat Dec  5 10:11", no year).
var (
	lastLongTime  = regexp.MustCompile(`(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun) (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) [ \d]\d \d{2}:\d{2}:\d{2} \d{4}`)
	lastShortTime = regexp.MustCompile(`(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun) (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) [ \d]\d \d{2}:\d{2}`)
)

// lastPseudoUsers are the user column of wtmp records that are not logins.
// Such a record is skipped only in its own shape (isPseudoRecord): a real
// account named "shutdown" or "reboot" that logs in from a tty still counts.
var lastPseudoUsers = map[string]bool{"reboot": true, "shutdown": true, "runlevel": true, "wtmp": true}

// isPseudoRecord reports a `last` system record: "reboot system boot",
// "shutdown system down", "runlevel (to lvl 5)", "wtmp begins", and macOS
// "reboot ~" / "shutdown ~".
func isPseudoRecord(fields []string) bool {
	if !lastPseudoUsers[fields[0]] {
		return false
	}
	switch tty := fields[1]; {
	case tty == "system", tty == "~", tty == "begins", strings.HasPrefix(tty, "(to"):
		return true
	}
	return false
}

// multiplexerHost matches the exact pseudo-host tmux writes for a window,
// "tmux(<pid>).%<pane>". GNU screen writes "<origin>:S.<window>": from a
// local tty or display the origin starts with ':' (":pts/1:S.0") and
// isRemoteHost already treats it as local; from a remote session the origin
// is that remote host, a remote source. Only the exact tmux shape is
// matched: a prefix or suffix match would let a remote host whose reverse
// DNS starts with "screen" or "tmux(" (or ends in ":S.<n>") hide its login.
var multiplexerHost = regexp.MustCompile(`^tmux\([0-9]+\)\.%[0-9]+$`)

// Logins returns the remote logins recorded since env.Since, one signal per
// login: user, source class (never the address itself) and time. Linux runs
// `last -F -w`; macOS runs `last`. Local console and multiplexer logins are
// skipped.
func Logins(ctx context.Context, env Env) ([]Signal, error) {
	args := []string{"-F", "-w"}
	if env.goos() == "darwin" {
		args = nil
	} else if env.goos() != "linux" {
		return nil, errNotSupported
	}
	out, err := env.runner().Run(ctx, "last", args...)
	if err != nil {
		return nil, fmt.Errorf("reading login history: %w", err)
	}
	return parseLast(out, env.location(), env.now(), env.Since)
}

// errOutputLineTooLong reports command output with a line past the scanner
// buffer: the rest was not read, so the result would be incomplete.
var errOutputLineTooLong = errors.New("command output line too long, the rest was not read")

// parseLast turns `last` output into login signals, oldest-first order is
// not guaranteed (it keeps the source order). A line past the scanner
// buffer is an error: the logins after it were not read.
func parseLast(out []byte, loc *time.Location, now, since time.Time) ([]Signal, error) {
	var signals []Signal
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		at, idx, minuteOnly, ok := lastLineTime(line, loc, now)
		if !ok {
			continue
		}
		fields := strings.Fields(line[:idx])
		if len(fields) < 2 || isPseudoRecord(fields) {
			continue
		}
		host := ""
		if len(fields) >= 3 {
			host = fields[2]
		}
		if !isRemoteHost(host) {
			continue
		}
		// A minute-only time (macOS `last`) reads as hh:mm:00: compare it
		// with the start of since's minute, or a login later in that minute
		// than the previous run falls between two runs. The key dedupes a
		// login both runs list.
		// Second-precision times likewise compare with the start of since's
		// second.
		cutoff := since.Truncate(time.Second)
		if minuteOnly {
			cutoff = since.Truncate(time.Minute)
		}
		if !since.IsZero() && at.Before(cutoff) {
			continue
		}
		class := classifyHost(host)
		user := label(fields[0])
		signals = append(signals, Signal{
			Kind:     KindLogin,
			Key:      user + "|" + class + "|" + strconv.FormatInt(at.Unix(), 10),
			Severity: loginSeverity(class),
			Meta:     Meta{User: user, SourceClass: class, At: at.Unix()},
		})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading login history: %w", errOutputLineTooLong)
	}
	return signals, nil
}

// lastLineTime finds and parses the login time on a `last` line and
// returns where it starts and whether it has minute precision only.
func lastLineTime(line string, loc *time.Location, now time.Time) (at time.Time, idx int, minuteOnly, ok bool) {
	if m := lastLongTime.FindStringIndex(line); m != nil {
		t, err := time.ParseInLocation("Mon Jan _2 15:04:05 2006", line[m[0]:m[1]], loc)
		return t, m[0], false, err == nil
	}
	m := lastShortTime.FindStringIndex(line)
	if m == nil {
		return time.Time{}, 0, false, false
	}
	t, err := time.ParseInLocation("Mon Jan _2 15:04", line[m[0]:m[1]], loc)
	if err != nil {
		return time.Time{}, 0, false, false
	}
	// No year: this year, unless that lands in the future (then last year).
	nowIn := now.In(loc)
	t = time.Date(nowIn.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc)
	if t.After(nowIn.Add(24 * time.Hour)) {
		t = t.AddDate(-1, 0, 0)
	}
	return t, m[0], true, true
}

// isRemoteHost reports whether a `last` host column is a remote source:
// not empty (local tty), not an X display (":0") and not a multiplexer
// pseudo-host in its exact shape (multiplexerHost). An IP address is always
// remote: IPv6 sources ("::1", "::ffff:203.0.113.7") also start with ':'.
func isRemoteHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	if host == "" || strings.HasPrefix(host, ":") {
		return false
	}
	return !multiplexerHost.MatchString(host)
}

// failedAuthLine matches an sshd log line for one failed authentication in
// `journalctl -o short-iso` output: "<time> <host> sshd[pid]: " (or
// sshd-session) followed directly by the message, so the phrase inside
// another message or program does not count. "Invalid user" and the
// "Failed password for invalid user" that may follow it are both counted:
// the number is failed-auth log lines, an upper bound on attempts.
var failedAuthLine = regexp.MustCompile(`^\S+ \S+ sshd(?:-session)?\[[0-9]+\]: (?:Failed [a-z][a-z0-9/-]* for |Invalid user )`)

// failureWarnPerHour is the hourly failed-login count that raises the
// hour's severity to warn.
const failureWarnPerHour = 20

// errJournalNotReadable reports that no system journal file could be
// opened: journalctl would then exit 0 with no entries, which is not "no
// failed logins".
var errJournalNotReadable = errors.New("system journal not readable")

// maxJournalLine bounds one journal output line.
const maxJournalLine = 1 << 20

// FailedLogins counts failed SSH logins since env.Since (last 24 h when
// zero) from the systemd journal, one signal per UTC hour. The count is
// unknown when no system journal file is readable (journalctl -q exits 0
// with no entries for a user outside adm/systemd-journal), when journalctl
// fails, and on macOS (no `log show` scan, by design).
func FailedLogins(ctx context.Context, env Env) ([]Signal, Count, error) {
	if env.goos() != "linux" {
		return nil, Count{}, errNotSupported
	}
	if !systemJournalReadable(env.journalDirs()) {
		return nil, Count{}, errJournalNotReadable
	}
	since := env.Since
	if since.IsZero() {
		since = env.now().Add(-24 * time.Hour)
	}
	// From the start of that UTC hour: each hour's count is then the whole
	// hour, not the part since the last run, so an hour split over several
	// runs still reaches the warn threshold.
	since = since.UTC().Truncate(time.Hour)
	// Matches on the same field are ORed by journalctl, so this reads the
	// sshd and the sshd-session (OpenSSH 9.8+) lines.
	out, err := env.runner().Run(ctx, "journalctl", "_COMM=sshd", "_COMM=sshd-session",
		"--since", "@"+strconv.FormatInt(since.Unix(), 10), "-o", "short-iso", "--no-pager", "-q")
	if err != nil {
		return nil, Count{}, fmt.Errorf("reading the sshd journal: %w", err)
	}
	signals, total, err := parseJournal(out)
	if err != nil {
		return nil, Count{}, err
	}
	return signals, Count{N: total, Known: true}, nil
}

// systemJournalReadable reports whether at least one system journal file
// (<dir>/<machine-id>/system*.journal) can be opened. The file is opened
// without following a final symlink and without blocking (a FIFO named
// like a journal cannot stall the probe), checked to be a regular file on
// the open descriptor, and closed, never read.
func systemJournalReadable(dirs []string) bool {
	for _, dir := range dirs {
		matches, _ := filepath.Glob(filepath.Join(dir, "*", "system*.journal"))
		for _, m := range matches {
			f, err := openNoFollow(m)
			if err != nil {
				continue
			}
			fi, err := f.Stat()
			_ = f.Close()
			if err == nil && fi.Mode().IsRegular() {
				return true
			}
		}
	}
	return false
}

// parseJournal counts failed-auth lines per UTC hour in `journalctl -o
// short-iso` output. A line past maxJournalLine is an error.
func parseJournal(out []byte) ([]Signal, int, error) {
	perHour := map[string]int{}
	var order []string
	total := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), maxJournalLine)
	for sc.Scan() {
		line := sc.Text()
		if !failedAuthLine.MatchString(line) {
			continue
		}
		ts, _, _ := strings.Cut(line, " ")
		at, ok := parseJournalTime(ts)
		if !ok {
			continue
		}
		hour := at.UTC().Format("2006-01-02T15")
		if _, seen := perHour[hour]; !seen {
			order = append(order, hour)
		}
		perHour[hour]++
		total++
	}
	if err := sc.Err(); err != nil {
		return nil, 0, fmt.Errorf("reading the sshd journal: %w", errOutputLineTooLong)
	}
	signals := make([]Signal, 0, len(order))
	for _, h := range order {
		sev := SeverityInfo
		if perHour[h] >= failureWarnPerHour {
			sev = SeverityWarn
		}
		signals = append(signals, Signal{
			Kind:     KindLoginFailures,
			Key:      h,
			Severity: sev,
			Meta:     Meta{Hour: h, Count: perHour[h]},
		})
	}
	return signals, total, nil
}

// parseJournalTime parses a short-iso journal timestamp. Times whose UTC
// year is outside 1970-9999 are rejected so an hour key is always
// "2006-01-02T15" shaped.
func parseJournalTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04:05-0700", "2006-01-02T15:04:05Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			if y := t.UTC().Year(); y < 1970 || y > 9999 {
				return time.Time{}, false
			}
			return t, true
		}
	}
	return time.Time{}, false
}
