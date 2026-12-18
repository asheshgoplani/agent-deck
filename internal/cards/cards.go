// Package cards keeps owner decisions in the trusted web process. Requesters
// get only their own results. No file or terminal can supply an answer.
package cards

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"golang.org/x/time/rate"
)

type Request struct {
	Action  string            `json:"action"`
	ID      string            `json:"id,omitempty"`
	Type    string            `json:"type,omitempty"`
	Title   string            `json:"title,omitempty"`
	Detail  string            `json:"detail,omitempty"`
	Options []string          `json:"options,omitempty"`
	Sink    string            `json:"sink,omitempty"`
	Fields  map[string]string `json:"fields,omitempty"`
	Timeout time.Duration     `json:"timeout,omitempty"`
}

type Card struct {
	ID        string    `json:"id"`
	Nonce     string    `json:"nonce"`
	SessionID string    `json:"session_id"`
	Kind      string    `json:"kind"`
	Template  string    `json:"template,omitempty"`
	Title     string    `json:"title"`
	Detail    string    `json:"detail"`
	Options   []string  `json:"options,omitempty"`
	Sink      string    `json:"sink,omitempty"`
	Name      string    `json:"name,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

type answer struct {
	ID     string `json:"id"`
	Nonce  string `json:"nonce"`
	State  string `json:"state"`
	Choice string `json:"choice,omitempty"`
	Reason string `json:"reason,omitempty"`
	Secret []byte `json:"secret,omitempty"`
}

type Result struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Choice    string `json:"choice,omitempty"`
	Reason    string `json:"reason,omitempty"`
	SecretRef string `json:"secret_ref,omitempty"`
	Error     string `json:"error,omitempty"`
}

type entry struct {
	card     Card
	result   Result
	writing  bool
	wireSize int
}

type template struct {
	ID      string
	Kind    string
	Title   string
	Fields  []string
	Options []string
	Sink    string
	Allowed []string `toml:"allowed_sessions"`
}

type Desk struct {
	owner     *ecdsa.PublicKey
	sessions  map[string]string
	templates map[string]template
	// builtin maps a session to the built-in kinds it may ask for. A session
	// that is not listed may ask for every built-in kind.
	builtin     map[string][]string
	store       func(ctx context.Context, sink, account, label string, value []byte) (string, error)
	probe       func() (bool, string)
	peerUID     func(remote, local string) (int, error) // nil: LookupPeerUID
	allowShared bool
	sessionFile string
	helpers     helpers
	badCaps     *rate.Limiter
	mu          sync.Mutex
	entries     map[string]*entry
	limits      map[string]*rate.Limiter
}

// Per-session caps keep one session from filling the shared store or inbox.
const (
	maxEntries            = 1024
	maxSessionEntries     = 64
	maxPendingWire        = 1 << 20
	maxSessionPendingWire = 256 << 10
)

var (
	errConfig  = errors.New("invalid cards.toml or phone public key")
	ErrDenied  = errors.New("card access denied")
	errRequest = errors.New("invalid card request")
	errAnswer  = errors.New("answer rejected")
	errRate    = errors.New("too many cards")
	// ErrThrottled answers wrong capabilities once their global budget is spent.
	ErrThrottled = errors.New("too many wrong card capabilities")
	identifier   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	placeholder  = regexp.MustCompile(`\{([a-zA-Z0-9_-]+)\}`)
)

func Load(path, key string) (*Desk, error) {
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		return nil, errConfig
	}
	pub, err := x509.ParsePKIXPublicKey(raw)
	owner, ok := pub.(*ecdsa.PublicKey)
	if err != nil || !ok || owner.Curve != elliptic.P256() {
		return nil, errConfig
	}
	var cfg struct {
		Sessions     map[string]string
		Templates    []template
		BuiltinKinds map[string][]string `toml:"builtin_kinds"`
		SessionFile  string              `toml:"bitwarden_session_file"`
		AllowShared  bool                `toml:"i_understand_agents_can_read_secrets_on_this_desk"`
	}
	md, err := toml.DecodeFile(path, &cfg)
	if err != nil || len(md.Undecoded()) > 0 || len(cfg.Sessions) == 0 {
		return nil, errConfig
	}
	if cfg.SessionFile != "" && !filepath.IsAbs(cfg.SessionFile) {
		return nil, errConfig
	}
	// The TOML decoder matches keys without regard to case; the opt-out
	// must be spelled exactly.
	for _, k := range md.Keys() {
		if len(k) == 1 && strings.EqualFold(k[0], OptOutKey) && k[0] != OptOutKey {
			return nil, errConfig
		}
	}
	d := &Desk{owner: owner, sessions: map[string]string{}, templates: map[string]template{}, builtin: map[string][]string{},
		probe: DetectSharedUID, allowShared: cfg.AllowShared, sessionFile: cfg.SessionFile, helpers: resolveHelpers(),
		badCaps: rate.NewLimiter(rate.Every(time.Second), 10), entries: map[string]*entry{}, limits: map[string]*rate.Limiter{}}
	d.store = d.storeSecret
	for session, kinds := range cfg.BuiltinKinds {
		if cfg.Sessions[session] == "" {
			return nil, errConfig
		}
		for i, k := range kinds {
			if !builtin(k) || slices.Contains(kinds[:i], k) {
				return nil, errConfig
			}
		}
		d.builtin[session] = slices.Clone(kinds)
	}
	for id, digest := range cfg.Sessions {
		b, err := hex.DecodeString(digest)
		if err != nil || len(b) != sha256.Size || !identifier.MatchString(id) || d.sessions[string(b)] != "" {
			return nil, errConfig
		}
		d.sessions[string(b)] = id
		d.limits[id] = rate.NewLimiter(rate.Every(10*time.Second), 6)
	}
	for _, t := range cfg.Templates {
		if !identifier.MatchString(t.ID) || builtin(t.ID) || d.templates[t.ID].ID != "" || !builtin(t.Kind) || len(t.Allowed) == 0 || len(t.Fields) > 16 || !valid(t.Title, 200, false) {
			return nil, errConfig
		}
		for _, session := range t.Allowed {
			if cfg.Sessions[session] == "" {
				return nil, errConfig
			}
		}
		for i, f := range t.Fields {
			if !identifier.MatchString(f) || slices.Contains(t.Fields[:i], f) || !strings.Contains(t.Title, "{"+f+"}") {
				return nil, errConfig
			}
		}
		for _, m := range placeholder.FindAllStringSubmatch(t.Title, -1) {
			if !slices.Contains(t.Fields, m[1]) {
				return nil, errConfig
			}
		}
		if !validKind(t.Kind, t.Sink, t.Options) {
			return nil, errConfig
		}
		d.templates[t.ID] = t
	}
	return d, nil
}

func builtin(kind string) bool { return kind == "approve" || kind == "pick-one" || kind == "secret" }

func valid(s string, max int, multiline bool) bool {
	if strings.TrimSpace(s) == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, r := range s {
		if multiline && (r == '\n' || r == '\t') {
			continue
		}
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

func validKind(kind, sink string, options []string) bool {
	if kind == "secret" {
		return ValidSink(sink) && len(options) == 0
	}
	if sink != "" {
		return false
	}
	if kind == "approve" {
		return len(options) == 0
	}
	if kind != "pick-one" || len(options) < 2 || len(options) > 20 {
		return false
	}
	for i, s := range options {
		if !valid(s, 200, false) || strings.TrimSpace(s) != s || slices.Contains(options[:i], s) {
			return false
		}
	}
	return true
}

// kindOf names the card kind a request asks for, resolving templates.
// Templates are immutable after Load, so this needs no lock.
func (d *Desk) kindOf(r Request) string {
	if t, ok := d.templates[r.Type]; ok {
		return t.Kind
	}
	return r.Type
}

// room makes space for one more entry of session, dropping that session's
// oldest finished result if it is at its cap. Runs under mu.
func (d *Desk) room(session string) bool {
	var oldest *entry
	var oldestID string
	n := 0
	for id, e := range d.entries {
		if e.card.SessionID != session {
			continue
		}
		n++
		if !e.writing && e.result.State != "pending" && (oldest == nil || e.card.ExpiresAt.Before(oldest.card.ExpiresAt)) {
			oldest, oldestID = e, id
		}
	}
	if n < maxSessionEntries {
		return len(d.entries) < maxEntries
	}
	if oldest == nil {
		return false
	}
	delete(d.entries, oldestID)
	return len(d.entries) < maxEntries
}

func (d *Desk) open(session string, r Request, now time.Time) (Result, error) {
	if !d.room(session) {
		return Result{}, errRate
	}
	var templateID string
	if t, ok := d.templates[r.Type]; ok {
		templateID = t.ID
		if !slices.Contains(t.Allowed, session) {
			return Result{}, ErrDenied
		}
		if len(r.Fields) != len(t.Fields) || r.Title != "" || r.Sink != "" || len(r.Options) != 0 {
			return Result{}, errRequest
		}
		for _, f := range t.Fields {
			if !valid(r.Fields[f], 200, false) {
				return Result{}, errRequest
			}
		}
		r.Title = placeholder.ReplaceAllStringFunc(t.Title, func(m string) string { return r.Fields[m[1:len(m)-1]] })
		r.Type, r.Sink, r.Options = t.Kind, t.Sink, t.Options
	} else if len(r.Fields) != 0 {
		return Result{}, errRequest
	} else if allowed, limited := d.builtin[session]; limited && builtin(r.Type) && !slices.Contains(allowed, r.Type) {
		return Result{}, ErrDenied
	}
	if !validKind(r.Type, r.Sink, r.Options) || !valid(r.Title, 200, false) || (r.Detail != "" && !valid(r.Detail, 4096, true)) || r.Timeout < time.Second || r.Timeout > time.Hour {
		return Result{}, errRequest
	}
	c := Card{ID: rand.Text(), Nonce: rand.Text(), SessionID: session, Kind: r.Type, Template: templateID, Title: r.Title, Detail: r.Detail, Options: slices.Clone(r.Options), Sink: r.Sink, ExpiresAt: now.Add(r.Timeout).UTC()}
	if c.Kind == "secret" {
		c.Name = itemLabel(c)
	}
	res := Result{ID: c.ID, State: "pending"}
	// Keep the entire encoded inbox below the phone's 1 MiB response limit.
	wire, err := json.Marshal(c)
	if err != nil {
		return Result{}, errRequest
	}
	size := len(wire) + 1
	total, mine := size+3, size
	for _, e := range d.entries {
		if e.result.State == "pending" {
			total += e.wireSize
			if e.card.SessionID == session {
				mine += e.wireSize
			}
		}
	}
	if total > maxPendingWire || mine > maxSessionPendingWire {
		return Result{}, errRate
	}
	d.entries[c.ID] = &entry{card: c, result: res, wireSize: size}
	return res, nil
}

// account is the public lookup key of a stored secret; secret_ref uses it.
func account(c Card) string { return "card-" + c.ID }

// itemLabel is the readable Bitwarden item name and keychain label.
func itemLabel(c Card) string {
	title := c.Title
	if utf8.RuneCountInString(title) > 100 {
		title = string([]rune(title)[:100])
	}
	return "agent-deck " + account(c) + ": " + title
}

// sweep runs under mu. A claimed write owns the decision until the helper
// finishes, even if its deadline passes while the helper is running.
func (d *Desk) sweep(now time.Time) {
	for id, e := range d.entries {
		if e.writing || now.Before(e.card.ExpiresAt) {
			continue
		}
		if e.result.State == "pending" {
			e.result.State = "expired"
		}
		if now.Sub(e.card.ExpiresAt) > time.Hour {
			delete(d.entries, id)
		}
	}
}

// Do serves a request from a caller whose connection is unknown, so it never
// opens a secret card unless the owner opted out. The web service uses DoFrom.
func (d *Desk) Do(token string, r Request) (any, error) { return d.DoFrom(Caller{}, token, r) }

// DoFrom resolves the session exclusively from the provisioned capability.
// caller is the loopback connection the request came on.
func (d *Desk) DoFrom(caller Caller, token string, r Request) (any, error) {
	hash := sha256.Sum256([]byte(token))
	session := d.sessions[string(hash[:])]
	if token == "" || session == "" {
		if !d.badCaps.Allow() {
			return nil, ErrThrottled
		}
		return nil, ErrDenied
	}
	if r.Action == "open" {
		// Rate-limit before probing the host, then probe outside the lock.
		if !d.limits[session].Allow() {
			return nil, errRate
		}
		if d.kindOf(r) == "secret" {
			if err := d.peerGuard(caller); err != nil {
				return nil, err
			}
			if err := d.secretGuard(); err != nil {
				return nil, err
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	d.sweep(now)
	switch r.Action {
	case "open":
		return d.open(session, r, now)
	case "list":
		out := []Result{}
		for _, e := range d.entries {
			if e.card.SessionID == session {
				out = append(out, e.result)
			}
		}
		return out, nil
	case "status", "cancel":
		e := d.entries[r.ID]
		if e == nil || e.card.SessionID != session {
			return nil, ErrDenied
		}
		if r.Action == "cancel" {
			if e.writing || e.result.State != "pending" {
				return nil, errAnswer
			}
			e.result.State = "cancelled"
		}
		return e.result, nil
	}
	return nil, errRequest
}

func (d *Desk) Inbox() []Card {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweep(time.Now())
	out := []Card{}
	for _, e := range d.entries {
		if e.result.State == "pending" && !e.writing {
			out = append(out, e.card)
		}
	}
	slices.SortFunc(out, func(a, b Card) int { return a.ExpiresAt.Compare(b.ExpiresAt) })
	return out
}

func (a answer) matches(c Card) bool {
	if c.Nonce != a.Nonce || (a.State != "approved" && a.State != "denied") {
		return false
	}
	if a.Reason != "" && (c.Kind != "approve" || !valid(a.Reason, 256, false)) {
		return false
	}
	if a.State == "denied" || c.Kind == "approve" {
		return a.Choice == "" && len(a.Secret) == 0
	}
	if c.Kind == "pick-one" {
		return slices.Contains(c.Options, a.Choice) && len(a.Secret) == 0
	}
	return a.Choice == "" && len(a.Secret) > 0 && len(a.Secret) <= 2048
}

// Answer verifies the exact wire bytes before decoding any secret. The signed
// request, its nonce and the secret never become part of a Result.
func (d *Desk) Answer(ctx context.Context, body []byte, signature string) error {
	sig, err := base64.StdEncoding.DecodeString(signature)
	h := sha256.Sum256(body)
	if err != nil || !ecdsa.VerifyASN1(d.owner, h[:], sig) {
		return ErrDenied
	}
	var a answer
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	err = dec.Decode(&a)
	defer clear(a.Secret)
	if err != nil || dec.Decode(new(struct{})) != io.EOF {
		return errAnswer
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweep(time.Now())
	e := d.entries[a.ID]
	if e == nil || e.writing || e.result.State != "pending" || !a.matches(e.card) {
		return errAnswer
	}
	if len(a.Secret) > 0 {
		e.writing = true
		d.mu.Unlock()
		ref, err := d.write(ctx, e.card, a.Secret)
		d.mu.Lock()
		e.writing = false
		if err != nil {
			e.result.State = "cancelled"
			e.result.Error = "sink failed"
			var shared *SharedUIDError
			if errors.As(err, &shared) {
				e.result.Error = "secret cards refused: shared-uid desk (docs/cards.md#separate-account)"
			}
			return ErrSink
		}
		e.result.SecretRef = ref
	}
	e.result.State, e.result.Choice, e.result.Reason = a.State, a.Choice, a.Reason
	return nil
}

// write keeps helper panics and their arguments out of the web recovery
// logger. The write is detached from the request: a phone that gives up
// must not kill bw mid-write. It has its own 30 second limit instead.
func (d *Desk) write(ctx context.Context, c Card, secret []byte) (ref string, err error) {
	defer func() {
		if recover() != nil {
			ref, err = "", ErrSink
		}
	}()
	// Re-check at sink time: the desk may have become shared since open.
	if err := d.secretGuard(); err != nil {
		clear(secret)
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return d.store(ctx, c.Sink, account(c), c.Name, secret)
}
