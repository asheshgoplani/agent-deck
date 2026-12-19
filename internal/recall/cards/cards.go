// Package cards is remote card sync (design 10, mode 2): the derived,
// body-free view of an index that one machine exports and another pulls.
// Export writes NDJSON of session, card, artifact and edge rows and never
// a message body, a byte offset, a span or a filesystem path; Import
// writes them under an explicit host and refuses anything that could fail
// open toward local disk: a stream without a host uid, an alias whose
// recorded uid disagrees, a uid already known under another alias, or
// this machine's own cards.
package cards

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/recall"
	"github.com/asheshgoplani/agent-deck/internal/recall/classify"
	"github.com/asheshgoplani/agent-deck/internal/recall/store"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// FormatVersion is the export format; an import refuses a newer one.
const FormatVersion = 1

// PreviewChars is the card preview clip on export.
const PreviewChars = 200

// Sync previews: the card preview is scrubbed on both export and import.
// Local search keeps the raw stored preview.
//
// Ingest stores the first prompt clipped to PreviewChars bytes before any
// scrub, so a secret that crosses the limit is stored cut short, below the
// length the scrub rules recognise. Export therefore derives the preview
// from the full first prompt when it still has it (exportPreview): scrub,
// then clip, so every secret the scrubber knows is seen whole. Text that
// cannot be recovered (a card with no first prompt in the store, or a
// stored preview that no longer matches it) goes through syncPreview,
// which drops a trailing fragment that may be the start of a cut secret.
//
// Export marks every card preview it writes as safe (Card.PreviewSafe):
// it ends in no cut secret. Import keeps a marked preview as it is, after
// its own scrub. An unmarked preview comes from an older sender, which
// sent the raw ingest clip or its scrub: the scrub of earlier secrets and
// import's terminal cleaning (termtext.CleanText) can shrink that clip
// well under PreviewChars, so its length cannot tell a complete preview
// from a clip, and legacyImportPreview always drops its trailing fragment.
// Older importers ignore the marker field, so new streams still import.

// fragmentMin is the shortest trailing run syncPreview drops: a shorter
// piece is below every length gate of the scrubber (the shortest, a
// Bearer/Basic value, is 6) and too short to identify a secret.
const fragmentMin = 6

// redactedMarker is trace.Scrub's replacement text.
const redactedMarker = "[redacted]"

// exportPreview is the sync preview of a local card. full is the session's
// first prompt as stored in msg (empty when there is none) and stored is
// the card's preview. When stored is the ingest clip of full, the preview
// is built from full: scrub, then clip, and only when the clip cut inside
// a token-like run, drop that run. A complete prompt of up to PreviewChars
// bytes is therefore exported exactly as scrubbed. Otherwise it falls back
// to syncPreview(stored).
//
// The msg body is itself clipped to recall.TextClipBytes, so when the
// scrub shrinks a body that may have been clipped below the limit, its end
// is a cut too and gets syncPreview's trailing-fragment drop.
func exportPreview(full, stored string) string {
	bodyClipped := len(full) > recall.TextClipBytes-utf8.UTFMax
	full = strings.TrimSpace(full)
	if full == "" || recall.ClipBytes(full, PreviewChars) != stored {
		return syncPreview(stored)
	}
	scrubbed, strict, ok := cleanScrub(full)
	if !ok {
		return legacyPlaceholder
	}
	out := recall.ClipBytes(scrubbed, PreviewChars)
	if len(out) == len(scrubbed) {
		if bodyClipped {
			return dropFragment(out, strict)
		}
		return out
	}
	if len(out) > 0 && isFragmentByte(out[len(out)-1]) && isFragmentByte(scrubbed[len(out)]) {
		out = out[:len(out)-fragmentRun(out, strict)]
	}
	// A clip inside a marker leaves a piece such as "[redac": drop it.
	return trimMarker(out)
}

// syncPreview is the export preview of a stored preview whose full form
// is unknown: no first prompt in the store, or one it no longer matches.
// The stored preview is the raw ingest clip, so text shorter than PreviewChars
// less one UTF-8 rune cannot be a clip and is only scrubbed. Longer text may
// end in the start of a cut secret, so after the scrub and the clip its
// trailing fragment run is dropped when that run is fragmentMin bytes or
// longer. The run is measured per secret alphabet (fragmentRun), so a path
// or a dotted name keeps everything before its last word-like piece.
func syncPreview(text string) string {
	scrubbed, strict, ok := cleanScrub(text)
	if !ok {
		return legacyPlaceholder
	}
	if len(text) <= PreviewChars-utf8.UTFMax {
		return recall.ClipBytes(scrubbed, PreviewChars)
	}
	return dropFragment(recall.ClipBytes(scrubbed, PreviewChars), strict)
}

// importPreview is the stored preview of an imported card, after
// termtext.CleanText. A preview marked safe by its sender is only scrubbed
// again (and, should that scrub lengthen it past the limit, clipped as
// exportPreview clips); an unmarked one is legacyImportPreview's.
func importPreview(text string, safe bool) string {
	if !safe {
		return legacyImportPreview(text)
	}
	scrubbed, strict, ok := cleanScrub(text)
	if !ok {
		return legacyPlaceholder
	}
	out := recall.ClipBytes(scrubbed, PreviewChars)
	if len(out) == len(scrubbed) {
		return out
	}
	return trimMarker(dropFragment(out, strict))
}

// legacyPlaceholder replaces the preview of a card from an older sender
// whose text may be a clip of a longer prompt.
const legacyPlaceholder = "[preview unavailable]"

// legacyImportPreview is the stored preview of a card from an older
// sender. Its text was clipped before the sender scrubbed it (and a scrub
// can shrink a clip below the limit, so even a short text may end in a cut
// secret), so a secret may be cut or split and no scrub can recognise a
// fragment: fail closed and store legacyPlaceholder, whatever the text.
func legacyImportPreview(string) string { return legacyPlaceholder }

// cleanScrub is the one canonical text step of every preview path. It runs
// both orders of the two text steps:
//
//	A  = Scrub(CleanText(s))      normalise, then scrub
//	B  = CleanText(Scrub(s))      scrub the raw text, then normalise
//	B2 = Scrub(B)
//
// and returns A only when A == B2. Neither order is safe alone: scrubbing
// the raw text lets an escape or invisible byte hide a token from the
// scrub's word-boundary rules or glue a tail onto "[redacted]" once the
// byte is removed; normalising first lets an escape eat the first letter of
// a complete token (ESC[ AKIA...) or glue it to the word before it (BEL,
// ZWSP, LRI, ESC=), so the scrub misses a token the raw scrub redacted.
// The two orders disagree only when control or invisible bytes interact
// with a secret-shaped run, so failing closed then (ok=false: the caller
// stores legacyPlaceholder instead of a preview) is never weaker than
// either order. Text without such bytes always gives A == B2.
//
// strict reports that normalising changed the text, so a CSI sequence may
// have eaten bytes; a cut run is then dropped by the wider strict fragment
// rule (see fragmentRun).
func cleanScrub(s string) (out string, strict, ok bool) {
	clean := termtext.CleanText(s)
	a := trace.Scrub(clean)
	b2 := trace.Scrub(termtext.CleanText(trace.Scrub(s)))
	return a, clean != s, a == b2
}

// dropFragment drops the trailing fragment run of s when it is fragmentMin
// bytes or longer; strict widens the run (fragmentRun).
func dropFragment(s string, strict bool) string {
	if n := fragmentRun(s, strict); n >= fragmentMin {
		return s[:len(s)-n]
	}
	return s
}

// trimMarker drops a "[redacted]" marker cut at the end of s, such as
// "[redac".
func trimMarker(s string) string {
	for i := len(redactedMarker) - 1; i > 0; i-- {
		if strings.HasSuffix(s, redactedMarker[:i]) {
			return s[:len(s)-i]
		}
	}
	return s
}

// fragmentRun is the length of the longest suffix of s that can be the
// start of a secret a length-gated scrub rule matches, measured in that
// rule's alphabet:
//   - a base64 blob: [A-Za-z0-9+/_=]
//   - a provider token (sk-, gh*_, github_pat_, xox*-, AIza, glpat-), a
//     hex blob or an AWS key id: [A-Za-z0-9_-]
//   - a JWT: [A-Za-z0-9_.-] from an "eyJ" at a word start
//   - a URL password: everything after the ":" of a trailing
//     scheme://user: up to the end, punctuation included, since a cut
//     password never reaches the "@" the scrub rule needs
//
// So a dotted name or a path such as docs/guide.md only yields its last
// word-like piece. A Bearer/Basic value and a name=value pair need no drop:
// their rules match a cut value of 6 bytes or more (or of any length).
func fragmentRun(s string, strict bool) int {
	n := max(suffixRun(s, isBase64Byte), suffixRun(s, isTokenByte))
	if strict {
		// Cleaning may have removed the head of a dotted token: the whole
		// trailing dotted run goes, an unrecognisable JWT piece included.
		n = max(n, suffixRun(s, isJWTByte))
	}
	if m := urlPasswordTail.FindStringSubmatchIndex(s); m != nil {
		n = max(n, len(s)-m[2])
	}
	dotted := s[len(s)-suffixRun(s, isJWTByte):]
	for i := 0; i+3 <= len(dotted); i++ {
		if dotted[i:i+3] == "eyJ" && (i == 0 || !isWordByte(dotted[i-1])) {
			return max(n, len(dotted)-i)
		}
	}
	return n
}

// urlPasswordTail matches a URL whose userinfo password runs to the end
// of the text; group 1 is the password. The scheme is not matched: an
// earlier scrub rule may already have replaced it, glued to the text
// before it, with "[redacted]".
var urlPasswordTail = regexp.MustCompile(`://[^\s:/?#@\[\]]*:([^\s/?#]*)$`)

func suffixRun(s string, in func(byte) bool) int {
	n := 0
	for n < len(s) && in(s[len(s)-1-n]) {
		n++
	}
	return n
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func isBase64Byte(c byte) bool { return isWordByte(c) || c == '+' || c == '/' || c == '=' }

func isTokenByte(c byte) bool { return isWordByte(c) || c == '-' }

func isJWTByte(c byte) bool { return isTokenByte(c) || c == '.' }

func isFragmentByte(c byte) bool { return isBase64Byte(c) || isJWTByte(c) }

// Line kinds.
const (
	KindHeader   = "header"
	KindSession  = "session"
	KindCard     = "card"
	KindArtifact = "artifact"
	KindEdge     = "edge"
	KindTrailer  = "trailer"
)

// ForbiddenKeys never appear in an export line: the boundary the
// TestExport_NeverEmitsOffsetsSpansBodiesOrPaths test asserts.
var ForbiddenKeys = []string{"path", "cwd", "project_key", "rec_off", "rec_len", "spanv", "body_zstd", "msg_id", "src_id"}

// Header opens a stream.
type Header struct {
	Kind       string `json:"kind"`
	Version    int    `json:"version"`
	HostUID    string `json:"host_uid"`
	ExportedAt int64  `json:"exported_at"`
	Since      int64  `json:"since,omitempty"`
}

// Session is one session row without paths or counters that need bodies.
type Session struct {
	Kind       string `json:"kind"`
	Harness    string `json:"harness"`
	Profile    string `json:"profile,omitempty"`
	NativeID   string `json:"native_id"`
	DeckID     string `json:"deck_id,omitempty"`
	Repo       string `json:"repo,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Title      string `json:"title,omitempty"`
	TitleSrc   string `json:"title_src,omitempty"`
	StartedAt  int64  `json:"started_at,omitempty"`
	EndedAt    int64  `json:"ended_at,omitempty"`
	Turns      int    `json:"turns"`
	ToolCalls  int    `json:"tool_calls"`
	Errors     int    `json:"errors"`
	Interrupts int    `json:"interrupts"`
	Compacts   int    `json:"compacts"`
	Model      string `json:"model,omitempty"`
	Sidechain  bool   `json:"sidechain,omitempty"`
	DerivedRev int64  `json:"derived_rev"`
}

// Card is the ranked surface of one session.
type Card struct {
	Kind     string `json:"kind"`
	NativeID string `json:"native_id"`
	Harness  string `json:"harness"`
	Profile  string `json:"profile,omitempty"`
	Title    string `json:"title,omitempty"`
	Hints    string `json:"hints,omitempty"`
	Tags     string `json:"tags,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Preview  string `json:"preview,omitempty"`
	// PreviewSafe marks a preview whose sender ends it in no cut secret
	// (this version's Export always does). An older sender leaves it unset,
	// and an older importer ignores it.
	PreviewSafe bool `json:"preview_safe,omitempty"`
}

// Artifact is one derived row.
type Artifact struct {
	Kind        string  `json:"kind"`
	NativeID    string  `json:"native_id"`
	Harness     string  `json:"harness"`
	Profile     string  `json:"profile,omitempty"`
	ArtKind     string  `json:"art_kind"`
	Body        string  `json:"body"`
	BodyJSON    string  `json:"body_json,omitempty"`
	Producer    string  `json:"producer"`
	ProducerVer string  `json:"producer_ver"`
	Confidence  float64 `json:"confidence"`
	InputRev    int64   `json:"input_rev"`
	CreatedAt   int64   `json:"created_at"`
}

// Edge links two sessions by native id.
type Edge struct {
	Kind       string  `json:"kind"`
	FromNative string  `json:"from_native"`
	ToNative   string  `json:"to_native"`
	Harness    string  `json:"harness"`
	Profile    string  `json:"profile,omitempty"`
	EdgeKind   string  `json:"edge_kind"`
	Weight     float64 `json:"weight"`
}

// Trailer closes a stream with its counts.
type Trailer struct {
	Kind      string `json:"kind"`
	Sessions  int    `json:"sessions"`
	Cards     int    `json:"cards"`
	Artifacts int    `json:"artifacts"`
	Edges     int    `json:"edges"`
}

// Export writes this machine's local sessions (never re-exported remote
// cards) as NDJSON: every session active at or after since, and every
// session whose derived artifacts were (re)written since, so a hint
// change on an old session (its re-drain rewrites the artifacts) or a
// re-classification reaches the next incremental pull without --full.
func Export(w io.Writer, st *store.Store, since time.Time, now time.Time) (Trailer, error) {
	uid, err := st.HostUID()
	if err != nil {
		return Trailer{}, err
	}
	enc := json.NewEncoder(w)
	var sinceTS int64
	if !since.IsZero() {
		sinceTS = since.Unix()
	}
	if err := enc.Encode(Header{Kind: KindHeader, Version: FormatVersion, HostUID: uid, ExportedAt: now.Unix(), Since: sinceTS}); err != nil {
		return Trailer{}, err
	}
	tr := Trailer{Kind: KindTrailer}
	rows, err := st.R.Query(`SELECT s.sess_id, s.harness, s.profile, s.native_id, s.deck_id, COALESCE(s.repo,''), COALESCE(s.branch,''), COALESCE(s.title,''), COALESCE(s.title_src,''),
		COALESCE(s.started_at,0), COALESCE(s.ended_at,0), s.turns, s.tool_calls, s.errors, s.interrupts, s.compacts, COALESCE(s.model,''), s.is_sidechain, s.derived_rev,
		c.title, c.hints, c.tags, c.summary, c.preview,
		(SELECT m.body FROM msg m WHERE m.sess_id=s.sess_id AND m.class=? ORDER BY m.seq LIMIT 1)
		FROM session s LEFT JOIN card c ON c.sess_id=s.sess_id
		WHERE s.host_uid=? AND s.digest_only=0 AND (COALESCE(s.ended_at, s.started_at, 0) >= ?
			OR EXISTS (SELECT 1 FROM artifact a WHERE a.sess_id=s.sess_id AND a.created_at >= ?))
		ORDER BY s.sess_id`, int(classify.Prompt), store.LocalHostUID, sinceTS, sinceTS)
	if err != nil {
		return tr, err
	}
	defer rows.Close()
	var refs []sessRef
	for rows.Next() {
		var s Session
		var id int64
		var sidechain int
		var cTitle, cHints, cTags, cSummary, cPreview *string
		var firstPrompt []byte
		if err := rows.Scan(&id, &s.Harness, &s.Profile, &s.NativeID, &s.DeckID, &s.Repo, &s.Branch, &s.Title, &s.TitleSrc,
			&s.StartedAt, &s.EndedAt, &s.Turns, &s.ToolCalls, &s.Errors, &s.Interrupts, &s.Compacts, &s.Model, &sidechain, &s.DerivedRev,
			&cTitle, &cHints, &cTags, &cSummary, &cPreview, &firstPrompt); err != nil {
			return tr, err
		}
		s.Kind, s.Sidechain = KindSession, sidechain == 1
		if err := enc.Encode(s); err != nil {
			return tr, err
		}
		tr.Sessions++
		if cTitle != nil || cHints != nil || cTags != nil || cSummary != nil || cPreview != nil {
			c := Card{Kind: KindCard, NativeID: s.NativeID, Harness: s.Harness, Profile: s.Profile,
				Title: deref(cTitle), Hints: deref(cHints), Tags: deref(cTags), Summary: deref(cSummary), Preview: exportPreview(firstPromptText(firstPrompt), deref(cPreview)), PreviewSafe: true}
			if err := enc.Encode(c); err != nil {
				return tr, err
			}
			tr.Cards++
		}
		refs = append(refs, sessRef{id, s.Harness, s.Profile, s.NativeID})
	}
	if err := rows.Err(); err != nil {
		return tr, err
	}
	for _, r := range refs {
		n, err := exportArtifacts(enc, st, r)
		tr.Artifacts += n
		if err != nil {
			return tr, err
		}
		n, err = exportEdges(enc, st, r)
		tr.Edges += n
		if err != nil {
			return tr, err
		}
	}
	return tr, enc.Encode(tr)
}

// sessRef is what the artifact and edge rows of one exported session need.
type sessRef struct {
	id                       int64
	harness, profile, native string
}

// exportArtifacts writes the artifact rows of r and returns how many.
func exportArtifacts(enc *json.Encoder, st *store.Store, r sessRef) (int, error) {
	rows, err := st.R.Query(`SELECT kind, body, body_json, producer, producer_ver, confidence, input_rev, created_at FROM artifact WHERE sess_id=? ORDER BY kind`, r.id)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		a := Artifact{Kind: KindArtifact, NativeID: r.native, Harness: r.harness, Profile: r.profile}
		if err := rows.Scan(&a.ArtKind, &a.Body, &a.BodyJSON, &a.Producer, &a.ProducerVer, &a.Confidence, &a.InputRev, &a.CreatedAt); err != nil {
			return n, err
		}
		if err := enc.Encode(a); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// exportEdges writes the outgoing edge rows of r and returns how many.
func exportEdges(enc *json.Encoder, st *store.Store, r sessRef) (int, error) {
	rows, err := st.R.Query(`SELECT t.native_id, e.kind, e.weight FROM conv_edge e JOIN session t ON t.sess_id=e.to_sess WHERE e.from_sess=?`, r.id)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		e := Edge{Kind: KindEdge, FromNative: r.native, Harness: r.harness, Profile: r.profile}
		if err := rows.Scan(&e.ToNative, &e.EdgeKind, &e.Weight); err != nil {
			return n, err
		}
		if err := enc.Encode(e); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// firstPromptText decompresses a first-prompt body; a body that does not
// decode yields "" so the export falls back to the stored preview.
func firstPromptText(body []byte) string {
	text, err := recall.DecompressBody(body)
	if err != nil {
		return ""
	}
	return string(text)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Import errors, each a refusal that keeps the boundary closed.
var (
	ErrNoHost         = errors.New("recall import: an explicit --host alias is required; cards are never imported under an empty host")
	ErrNoHeader       = errors.New("recall import: the stream carries no header with a host_uid; refused")
	ErrOwnCards       = errors.New("recall import: the stream was exported by this machine; refused")
	ErrVersion        = errors.New("recall import: the stream is a newer format than this agent-deck reads")
	ErrHostUIDChanged = errors.New("recall import: host_uid mismatch")
	ErrUnsafeHostUID  = errors.New("recall import: the stream's host_uid has control characters; refused")
	ErrAliasTaken     = errors.New("recall import: host_uid already known under another alias")
)

// ImportResult reports what Import wrote.
type ImportResult struct {
	HostUID   string `json:"host_uid"`
	Alias     string `json:"alias"`
	Sessions  int    `json:"sessions"`
	Cards     int    `json:"cards"`
	Artifacts int    `json:"artifacts"`
	Edges     int    `json:"edges"`
	Skipped   int    `json:"skipped"`
}

// maxLine bounds one NDJSON line.
const maxLine = 4 << 20

// Import reads an Export stream and writes it under alias. Rows land with
// digest_only=1 and the stream's host_uid; local rows are never touched.
func Import(r io.Reader, st *store.Store, alias string, now time.Time) (ImportResult, error) {
	alias = strings.TrimSpace(alias)
	res := ImportResult{Alias: alias}
	if alias == "" {
		return res, ErrNoHost
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return res, err
		}
		return res, ErrNoHeader
	}
	var h Header
	if err := json.Unmarshal(sc.Bytes(), &h); err != nil || h.Kind != KindHeader || strings.TrimSpace(h.HostUID) == "" {
		return res, ErrNoHeader
	}
	if h.Version > FormatVersion {
		return res, ErrVersion
	}
	// The stream comes from another machine, possibly compromised. Keys
	// (host_uid, harness, profile, native ids, kinds) are refused when they
	// carry controls; display text is cleaned before it is stored, since
	// recall pull, search, show and list print it (termtext).
	if !termtext.Safe(h.HostUID) {
		return res, ErrUnsafeHostUID
	}
	own, err := st.HostUID()
	if err != nil {
		return res, err
	}
	if h.HostUID == own || h.HostUID == store.LocalHostUID {
		return res, ErrOwnCards
	}
	res.HostUID = h.HostUID
	if err := checkAlias(st, alias, h.HostUID); err != nil {
		return res, err
	}
	tx, err := st.W.Begin()
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO host(host_uid, alias, is_local, last_seen) VALUES (?, ?, 0, ?)
		ON CONFLICT(host_uid) DO UPDATE SET alias=excluded.alias, last_seen=excluded.last_seen`, h.HostUID, alias, now.Unix()); err != nil {
		return res, err
	}
	sessID := func(harness, profile, native string) (int64, error) {
		var id int64
		err := tx.QueryRow(`SELECT sess_id FROM session WHERE host_uid=? AND harness=? AND profile=? AND native_id=?`, h.HostUID, harness, profile, native).Scan(&id)
		return id, err
	}
	for sc.Scan() {
		line := sc.Bytes()
		var probe struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			res.Skipped++
			continue
		}
		switch probe.Kind {
		case KindSession:
			var s Session
			if err := json.Unmarshal(line, &s); err != nil || s.NativeID == "" || s.Harness == "" || !safeKeys(s.Harness, s.Profile, s.NativeID, s.DeckID) {
				res.Skipped++
				continue
			}
			cleanFields(&s.Repo, &s.Branch, &s.Title, &s.TitleSrc, &s.Model)
			if _, err := tx.Exec(`INSERT INTO session(host_uid, harness, profile, native_id, deck_id, repo, branch, title, title_src, started_at, ended_at,
				turns, tool_calls, errors, interrupts, compacts, model, is_sidechain, text_tier, digest_only, derived_rev)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'none', 1, ?)
				ON CONFLICT(host_uid, harness, profile, native_id) DO UPDATE SET deck_id=excluded.deck_id, repo=excluded.repo, branch=excluded.branch,
				title=excluded.title, title_src=excluded.title_src, started_at=excluded.started_at, ended_at=excluded.ended_at, turns=excluded.turns,
				tool_calls=excluded.tool_calls, errors=excluded.errors, interrupts=excluded.interrupts, compacts=excluded.compacts, model=excluded.model,
				is_sidechain=excluded.is_sidechain, digest_only=1, derived_rev=excluded.derived_rev`,
				h.HostUID, s.Harness, s.Profile, s.NativeID, s.DeckID, s.Repo, s.Branch, s.Title, s.TitleSrc, s.StartedAt, s.EndedAt,
				s.Turns, s.ToolCalls, s.Errors, s.Interrupts, s.Compacts, s.Model, boolInt(s.Sidechain), s.DerivedRev); err != nil {
				return res, fmt.Errorf("recall import: session %s: %w", s.NativeID, err)
			}
			res.Sessions++
		case KindCard:
			var c Card
			if err := json.Unmarshal(line, &c); err != nil || !safeKeys(c.Harness, c.Profile, c.NativeID) {
				res.Skipped++
				continue
			}
			cleanFields(&c.Title, &c.Hints, &c.Tags)
			// Scrub the wire text before terminal cleaning: a stray ESC [
			// would otherwise eat the first letter of a credential. An
			// unmarked preview also loses its trailing fragment run while
			// its prefixes are still intact.
			c.Summary, c.Preview = termtext.CleanText(c.Summary), importPreview(c.Preview, c.PreviewSafe)
			id, err := sessID(c.Harness, c.Profile, c.NativeID)
			if err != nil {
				res.Skipped++
				continue
			}
			if _, err := tx.Exec(`INSERT INTO card(sess_id, title, hints, tags, summary, preview) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(sess_id) DO UPDATE SET title=excluded.title, hints=excluded.hints, tags=excluded.tags, summary=excluded.summary, preview=excluded.preview`,
				id, c.Title, c.Hints, c.Tags, c.Summary, c.Preview); err != nil {
				return res, err
			}
			res.Cards++
		case KindArtifact:
			var a Artifact
			if err := json.Unmarshal(line, &a); err != nil || a.ArtKind == "" || a.Producer == "" ||
				!safeKeys(a.Harness, a.Profile, a.NativeID, a.ArtKind, a.Producer, a.ProducerVer) {
				res.Skipped++
				continue
			}
			a.Body = termtext.CleanText(a.Body)
			a.BodyJSON = cleanJSONText(a.BodyJSON)
			id, err := sessID(a.Harness, a.Profile, a.NativeID)
			if err != nil {
				res.Skipped++
				continue
			}
			if _, err := tx.Exec(`INSERT INTO artifact(sess_id, kind, body, body_json, producer, producer_ver, confidence, input_rev, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(sess_id, kind, producer, producer_ver) DO UPDATE SET body=excluded.body, body_json=excluded.body_json,
				confidence=excluded.confidence, input_rev=excluded.input_rev, created_at=excluded.created_at`,
				id, a.ArtKind, a.Body, a.BodyJSON, a.Producer, a.ProducerVer, a.Confidence, a.InputRev, a.CreatedAt); err != nil {
				return res, err
			}
			res.Artifacts++
		case KindEdge:
			var e Edge
			if err := json.Unmarshal(line, &e); err != nil || !safeKeys(e.Harness, e.Profile, e.FromNative, e.ToNative, e.EdgeKind) {
				res.Skipped++
				continue
			}
			from, err1 := sessID(e.Harness, e.Profile, e.FromNative)
			to, err2 := sessID(e.Harness, e.Profile, e.ToNative)
			if err1 != nil || err2 != nil {
				res.Skipped++
				continue
			}
			if _, err := tx.Exec(`INSERT INTO conv_edge(from_sess, to_sess, kind, weight, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
				from, to, e.EdgeKind, e.Weight, now.Unix()); err != nil {
				return res, err
			}
			res.Edges++
		case KindTrailer, KindHeader:
		default:
			res.Skipped++
		}
	}
	if err := sc.Err(); err != nil {
		return res, err
	}
	if _, err := tx.Exec(`INSERT INTO remote_sync(host_uid, alias, last_pull, cursor, sessions, status, err) VALUES (?, ?, ?, ?, ?, 'ok', '')
		ON CONFLICT(host_uid) DO UPDATE SET alias=excluded.alias, last_pull=excluded.last_pull, cursor=excluded.cursor, sessions=excluded.sessions, status='ok', err=''`,
		h.HostUID, alias, now.Unix(), fmt.Sprint(h.ExportedAt), res.Sessions); err != nil {
		return res, err
	}
	return res, tx.Commit()
}

// checkAlias refuses an alias recorded under another uid and a uid
// recorded under another alias.
func checkAlias(st *store.Store, alias, uid string) error {
	var recorded string
	err := st.W.QueryRow(`SELECT host_uid FROM remote_sync WHERE alias=?`, alias).Scan(&recorded)
	if err == nil && recorded != uid {
		return fmt.Errorf("%w: alias %q is recorded as host %s but the stream was exported by host %s (a renamed or repointed remote; remove the old sync row or use another alias)", ErrHostUIDChanged, alias, recorded, uid)
	}
	var other string
	err = st.W.QueryRow(`SELECT alias FROM remote_sync WHERE host_uid=? AND alias<>?`, uid, alias).Scan(&other)
	if err == nil && other != "" {
		return fmt.Errorf("%w: host %s is already imported as %q; importing it again as %q would double every card", ErrAliasTaken, uid, other, alias)
	}
	return nil
}

// Cursor returns the exported_at of the last pull from alias (0: none).
func Cursor(st *store.Store, alias string) (int64, error) {
	var cursor string
	err := st.R.QueryRow(`SELECT COALESCE(cursor,'') FROM remote_sync WHERE alias=?`, alias).Scan(&cursor)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	var ts int64
	_, _ = fmt.Sscan(cursor, &ts)
	return ts, nil
}

// cleanJSONText returns doc with every string in it cleaned (CleanText),
// re-encoded; "" when doc is not JSON. recall show and context print it.
func cleanJSONText(doc string) string {
	if strings.TrimSpace(doc) == "" {
		return doc
	}
	var v any
	if json.Unmarshal([]byte(doc), &v) != nil {
		return ""
	}
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(cleanJSONValue(v)) != nil {
		return ""
	}
	return strings.TrimSuffix(out.String(), "\n")
}

func cleanJSONValue(v any) any {
	switch t := v.(type) {
	case string:
		return termtext.CleanText(t)
	case []any:
		for i := range t {
			t[i] = cleanJSONValue(t[i])
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[termtext.CleanField(k)] = cleanJSONValue(val)
		}
		return out
	}
	return v
}

// safeKeys reports whether every key of an imported line needs no cleaning.
func safeKeys(keys ...string) bool {
	for _, k := range keys {
		if !termtext.Safe(k) {
			return false
		}
	}
	return true
}

// cleanFields cleans imported one-line display fields in place.
func cleanFields(fields ...*string) {
	for _, f := range fields {
		*f = termtext.CleanField(*f)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
