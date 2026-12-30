package assistant

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// GrokPolicy is selected locally, never by a connector. Changing the policy
// invalidates old grants even when the new policy is more permissive.
type GrokPolicy struct {
	Issuer      string
	Profile     string
	Scopes      []Scope
	Agents      []string
	Projects    []string
	AllProjects bool
	Routine     bool
}

var tailnetIssuer = regexp.MustCompile(`^https://[a-z0-9][a-z0-9-]{0,62}\.[a-z0-9][a-z0-9-]{0,62}\.ts\.net$`)

func (p GrokPolicy) validate() error {
	if p.Profile == "" || !tailnetIssuer.MatchString(p.Issuer) {
		return errors.New("use a resolved profile and --url https://machine.tailnet.ts.net (no path)")
	}
	if !HasScope(p.Scopes, ScopeRead) {
		return errors.New("read scope is required")
	}
	for _, s := range p.Scopes {
		if s != ScopeRead && s != ScopeLaunch && s != ScopeSend {
			return fmt.Errorf("Grok Bot cannot have scope %q", s)
		}
	}
	if p.AllProjects && len(p.Projects) != 0 {
		return errors.New("cannot combine --all-projects and --project")
	}
	if (HasScope(p.Scopes, ScopeSend) || HasScope(p.Scopes, ScopeLaunch)) && (len(p.Agents) == 0 || (!p.AllProjects && len(p.Projects) == 0)) {
		return errors.New("writes require --agents and either --project or --all-projects")
	}
	for _, agent := range p.Agents {
		if !slices.Contains(LaunchTools, agent) {
			return fmt.Errorf("unsupported agent %q", agent)
		}
	}
	for _, path := range p.Projects {
		if !canonicalProject(path) {
			return fmt.Errorf("use the absolute, canonical path of an existing project directory: %q", path)
		}
	}
	return nil
}

func canonicalProject(path string) bool {
	if !filepath.IsAbs(path) || filepath.Dir(path) == path {
		return false
	}
	actual, err := filepath.EvalSymlinks(path)
	if err != nil || actual != path {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// One pairing per profile. Keep rotating credentials out of assistants.json:
// they must never authorize the JSON API or ordinary web/stdio transports.
type GrokState struct {
	path string
	now  func() time.Time
}

func NewGrokState(store *Store, profile string) GrokState {
	return GrokState{filepath.Join(store.Dir(), "grok-bot", HashToken(profile)+".json"), time.Now}
}

type grokDisk struct {
	Policy        GrokPolicy
	Clients       map[string][]string
	Approval      string
	ApprovalUntil time.Time
	Code          grokCode
	Grant         grokGrant
}

type grokCode struct {
	Hash, Client, Redirect, Challenge string
	Scopes                            []Scope
	Until                             time.Time
}

type grokGrant struct {
	Client, Access, Refresh string
	Scopes                  []Scope
	Used                    []string
	AccessUntil, Until      time.Time
	Started                 time.Time
	// First successful management call per session, in event-bus milliseconds.
	// Token refresh preserves it; replacing or revoking the grant clears it.
	ManagedSince map[string]int64 `json:",omitempty"`
}

func secret() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func matchesSecret(hash, raw string) bool {
	return raw != "" && subtle.ConstantTimeCompare([]byte(hash), []byte(HashToken(raw))) == 1
}

func (s GrokState) read() (grokDisk, error) {
	var state grokDisk
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	err = json.Unmarshal(data, &state)
	return state, err
}

func (s GrokState) update(change func(*grokDisk) error) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	lock, err := session.AcquireConfigFileLockTimeout(s.path, storeLockWait)
	if err != nil {
		return err
	}
	defer lock.Release()
	d, err := s.read()
	if err != nil {
		return err
	}
	if err = change(&d); err != nil {
		return err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(s.path, data, 0o600)
}

// LockServer prevents competing policies and duplicate event consumers.
func (s GrokState) LockServer() (*session.ConfigFileLock, error) {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return nil, err
	}
	return session.AcquireConfigFileLockTimeout(s.path+".serve", time.Second)
}

type GrokPairing struct {
	Code, Prompt, Link string
	Policy             GrokPolicy
}

func (s GrokState) Pair() (GrokPairing, error) {
	var pairing GrokPairing
	err := s.update(func(d *grokDisk) error {
		if d.Policy.Issuer == "" {
			return errors.New("start connect grok-bot serve first")
		}
		pairing.Policy = d.Policy
		pairing.Code = secret()
		pairing.Prompt = "Add the MCP server " + d.Policy.Issuer + MCPPath + " and connect it."
		pairing.Link = "grokbot://app/v1/prompt?text=" + strings.ReplaceAll(url.QueryEscape(pairing.Prompt), "+", "%20")
		d.Approval = HashToken(pairing.Code)
		d.ApprovalUntil = s.now().Add(10 * time.Minute)
		d.Code = grokCode{}
		// Bound registrations to the active pairing window. Preserve the
		// current client's ID for a reconnect.
		active := d.Grant.Client
		if active != "" {
			d.Clients = map[string][]string{active: d.Clients[active]}
		} else {
			d.Clients = nil
		}
		return nil
	})
	return pairing, err
}

func (s GrokState) Status() (string, error) {
	d, err := s.read()
	if err != nil {
		return "", err
	}
	if d.Policy.Issuer == "" {
		return "not configured", nil
	}
	status := "unpaired"
	if s.now().Before(d.Grant.Until) {
		status = "paired (" + ScopeList(d.Grant.Scopes) + ") until " + d.Grant.Until.UTC().Format(time.RFC3339)
	}
	if d.Approval != "" && s.now().Before(d.ApprovalUntil) {
		status += "; approval pending"
	}
	return fmt.Sprintf("%s%s profile=%s: %s", d.Policy.Issuer, MCPPath, d.Policy.Profile, status), nil
}

func (s GrokState) Revoke() error {
	return s.update(func(d *grokDisk) error {
		*d = grokDisk{Policy: d.Policy}
		return nil
	})
}
