// Package security collects host security signals for agent-deck's
// observability layer: SSH logins, authorized_keys fingerprints, listening
// TCP ports and secret-file permissions. It records metadata only (classes,
// counts, fingerprints, modes), never file contents, key material, full
// paths outside HOME or raw source addresses.
//
// Every probe reads through an Env (procRoot, home, command runner) so tests
// run against fixtures. The store half (EnsureSchema, Upsert, Prune, List)
// writes obs_security_signal into a caller-provided *sql.DB, the per-profile
// trace.db; Upsert reports which signals are new since the last run so only
// changes alert.
package security

import (
	"context"
	"encoding/json"
	"runtime"
	"time"
)

// Severity of a signal when it is first seen.
type Severity string

const (
	SeverityInfo Severity = "info"
	SeverityWarn Severity = "warn"
	SeverityHigh Severity = "high"
)

// Kind names one signal family; it is the first half of the table key.
type Kind string

const (
	// KindLogin is one successful remote login (user, source class, time).
	KindLogin Kind = "login"
	// KindLoginFailures is the failed SSH login count for one UTC hour.
	KindLoginFailures Kind = "login_failures"
	// KindAuthorizedKey is one ~/.ssh/authorized_keys entry, keyed by its
	// SHA256 fingerprint.
	KindAuthorizedKey Kind = "authorized_key"
	// KindListenPort is one listening TCP port, keyed by family, bind class
	// and port.
	KindListenPort Kind = "listen_port"
	// KindSecretFileMode is a secret file whose mode is wider than 0600.
	KindSecretFileMode Kind = "secret_file_mode"
	// KindAuthorizedKeysLink is an authorized_keys file that is a symlink
	// resolving out of home: it is not read, so the keys behind it are
	// unknown and may grant access; always high.
	KindAuthorizedKeysLink Kind = "authorized_keys_link"
	// KindAuthorizedKeysOversize is an authorized_keys file larger than the
	// 1 MiB read limit: keys past the limit are not listed; always high.
	KindAuthorizedKeysOversize Kind = "authorized_keys_oversize"
	// KindSecretFileLink is a secret file that is a symlink resolving out of
	// home and the agent-deck dirs: it is not followed, so its mode is not
	// checked; the signal says so instead of staying silent.
	KindSecretFileLink Kind = "secret_file_link"
	// KindSecretDirOversize is a secret-file directory with more entries
	// than the listing cap: entries past it are not checked; warn.
	KindSecretDirOversize Kind = "secret_dir_oversize"
)

// Address classes used for login sources and listen binds.
const (
	ClassLoopback  = "loopback"
	ClassTailscale = "tailscale"
	ClassPrivate   = "private"
	ClassPublic    = "public"
	ClassAny       = "any"
	ClassUnknown   = "unknown"
)

// Meta is the allow-listed metadata of a signal. It is a closed struct (no
// map) so a new field is a reviewed code change; nothing here may hold file
// contents, key material, env values or a raw IP address.
type Meta struct {
	// login
	User        string `json:"user,omitempty"`
	SourceClass string `json:"source_class,omitempty"`
	At          int64  `json:"at,omitempty"` // unix seconds
	// login_failures
	Hour  string `json:"hour,omitempty"` // UTC, "2006-01-02T15"
	Count int    `json:"count,omitempty"`
	// authorized_key
	Fingerprint   string `json:"fingerprint,omitempty"` // "SHA256:..."
	KeyType       string `json:"key_type,omitempty"`
	Comment       string `json:"comment,omitempty"` // "[redacted]" when the key has a comment; the text is never kept
	ForcedCommand *bool  `json:"forced_command,omitempty"`
	// KeyOptions is the key's options class, a sorted comma list of
	// cert-authority, expiry, forced, from, no-port-forwarding, or "none"
	// (never option values). A change that widens it alerts again.
	KeyOptions string `json:"key_options,omitempty"`
	// KeyLines are the key's distinct per-line option tokens, each list
	// sorted: "r:<restriction>" or "g:<grant>", an option value only as
	// "=<keyed digest>" (never the value). Upsert compares them with the
	// stored ones to tell a widening from a narrowing.
	KeyLines [][]string `json:"key_lines,omitempty"`
	// listen_port
	Port      int    `json:"port,omitempty"`
	Family    string `json:"family,omitempty"` // tcp4 | tcp6
	BindClass string `json:"bind_class,omitempty"`
	Process   string `json:"process,omitempty"` // process name only, "" if unknown
	// secret_file_mode (and the file an authorized_key came from)
	PathClass string `json:"path_class,omitempty"` // e.g. "~/.ssh/id_*"
	Path      string `json:"path,omitempty"`       // "~/..." or "<agent-deck>/..."
	Mode      string `json:"mode,omitempty"`       // octal, e.g. "0644"
	// Note is a fixed phrase chosen by this package (secret_file_link,
	// authorized_keys_link: NoteSymlinkOutsideHome), never a path or file
	// text.
	Note string `json:"note,omitempty"`
}

// NoteSymlinkOutsideHome is the Note of a secret_file_link and an
// authorized_keys_link signal.
const NoteSymlinkOutsideHome = "symlink outside home"

// NoteOversize is the Note of an authorized_keys_oversize signal.
const NoteOversize = "larger than 1 MiB, keys past it not checked"

// NoteDirOversize is the note of a secret_dir_oversize signal.
const NoteDirOversize = "more than 4096 entries, entries past it not checked"

// Signal is one security observation.
type Signal struct {
	Kind     Kind     `json:"kind"`
	Key      string   `json:"key"`
	Severity Severity `json:"severity"`
	Meta     Meta     `json:"meta"`
	// Change is set on Upsert's result only: why the signal is returned
	// (ChangeNew, ChangeRaised, ChangeWidened, ChangeNarrowed).
	Change string `json:"change,omitempty"`
	// FirstSeen/LastSeen are set by the store (List, Upsert's result).
	FirstSeen time.Time `json:"first_seen,omitzero"`
	LastSeen  time.Time `json:"last_seen,omitzero"`
}

// Change values on Upsert's result.
const (
	// ChangeNew: not in the table before.
	ChangeNew = "new"
	// ChangeRaised: seen before at a lower severity.
	ChangeRaised = "raised"
	// ChangeWidened: an authorized_key whose options class lost a
	// restriction or gained cert-authority; always high.
	ChangeWidened = "widened"
	// ChangeNarrowed: an authorized_key whose options changed without
	// widening; info.
	ChangeNarrowed = "narrowed"
	// ChangeReappeared: an authorized key, authorized_keys link, secret
	// file mode or secret file link that was missing from an earlier run
	// and is back; at its own severity.
	ChangeReappeared = "reappeared"
	// ChangeUnverified: an authorized key with option values collected
	// without a digest key, so a value change cannot be seen; high every
	// run until a key is configured.
	ChangeUnverified = "unverified"
	// ChangeUnchecked: an authorized_keys file still past the read limit
	// or still linked out of home; high every run while it lasts.
	ChangeUnchecked = "unchecked"
)

// Count is a number that may be unknown (the source was not readable). It
// marshals as the number, or the string "unknown".
type Count struct {
	N     int
	Known bool
}

// MarshalJSON writes N, or "unknown" when the count could not be read.
func (c Count) MarshalJSON() ([]byte, error) {
	if !c.Known {
		return []byte(`"unknown"`), nil
	}
	return json.Marshal(c.N)
}

// Probe status values.
const (
	ProbeOK          = "ok"
	ProbeUnavailable = "unavailable"
	ProbeSkipped     = "skipped"
)

// ProbeStatus says whether one probe ran. Reason is a fixed phrase chosen by
// this package (never command output or an error string that could carry
// file contents).
type ProbeStatus struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// Report is one collection run.
type Report struct {
	Signals      []Signal      `json:"signals"`
	FailedLogins Count         `json:"failed_logins"`
	Probes       []ProbeStatus `json:"probes"`
}

// Runner runs a read-only probe command and returns its stdout.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Env is where the probes read from. Zero values fall back to the real
// host: GOOS runtime.GOOS, ProcRoot "/proc", Runner ExecRunner, Now
// time.Now, Location UTC (probe commands run with TZ=UTC), JournalDirs /var/log/journal and
// /run/log/journal. Home empty skips the HOME probes.
type Env struct {
	GOOS     string
	ProcRoot string
	Home     string
	// ConfigDirs are agent-deck directories whose files (top level and
	// profiles/*/state.db, trace.db) are permission-checked. Paths outside
	// Home are shown as "<agent-deck>/...".
	ConfigDirs []string
	Runner     Runner
	Now        func() time.Time
	// JournalDirs are the systemd journal directories checked for a
	// readable system journal before journalctl's output is trusted (it
	// exits 0 with no entries when the user may not read it). Empty means
	// /var/log/journal and /run/log/journal.
	JournalDirs []string
	// Location is the zone `last` prints times in: UTC when empty, the zone
	// ExecRunner runs probes in. Set it only with a Runner that prints
	// another zone.
	Location *time.Location
	// DigestKey keys the digests of authorized_keys option values (a
	// secret kept outside the table, see LoadOrCreateDigestKey). Without
	// it option values are not compared and the authorized_keys probe
	// says so.
	DigestKey []byte
	// Since limits logins and failed logins to after this time (the last
	// run). Zero means everything the source still holds.
	Since time.Time
}

func (e Env) goos() string {
	if e.GOOS != "" {
		return e.GOOS
	}
	return runtime.GOOS
}

func (e Env) procRoot() string {
	if e.ProcRoot != "" {
		return e.ProcRoot
	}
	return "/proc"
}

func (e Env) journalDirs() []string {
	if len(e.JournalDirs) > 0 {
		return e.JournalDirs
	}
	return []string{"/var/log/journal", "/run/log/journal"}
}

func (e Env) runner() Runner {
	if e.Runner != nil {
		return e.Runner
	}
	return ExecRunner{}
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e Env) location() *time.Location {
	if e.Location != nil {
		return e.Location
	}
	return time.UTC
}
