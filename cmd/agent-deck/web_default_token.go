package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/web"
)

// OLD-W-1: `agent-deck web` on a loopback address with no --token or
// --token-file used to run with no owner auth at all, so any local user or
// process could drive every session. It now generates a random owner token,
// keeps it in a 0600 file in the agent-deck data dir so a restart reuses it
// (bookmarks and the 30-day auth cookie keep working), and prints the
// /?token= link once on stdout. --no-auth keeps the old behaviour, loudly.

// defaultWebTokenFileName is the owner token file in the agent-deck data dir
// (session.GetAgentDeckDir: ~/.local/share/agent-deck, or ~/.agent-deck on
// the legacy layout). One file for every profile and port: the auth cookie is
// per host, not per port, so two loopback servers with different tokens
// would keep signing each other's browser out. Not "web-token": on the
// legacy layout the guides suggest ~/.agent-deck/web-token for a
// hand-made --token-file, and a start without that flag must never
// overwrite it.
const defaultWebTokenFileName = "web-default-token"

// defaultWebTokenBytes is the random part of a generated token: 32 bytes,
// 64 hex characters.
const defaultWebTokenBytes = 32

// webStartup is what `agent-deck web` says at startup about owner auth.
type webStartup struct {
	// generatedToken is the default owner token ("" when the operator gave
	// --token or --token-file, or chose --no-auth).
	generatedToken string
	// tokenPath is the file that holds generatedToken.
	tokenPath string
	// noAuth is --no-auth: a loopback server with no owner token.
	noAuth bool
}

// noAuthWarning is printed to stderr on every start with --no-auth.
const noAuthWarning = `WARNING: agent-deck web is running with --no-auth.
WARNING: There is NO owner token: any local user or process on this machine
WARNING: can read your sessions, type into them and start new ones.
WARNING: Drop --no-auth to use the generated token and its /?token= link.`

// noAuthTUINotice is the --no-auth warning for the TUI footer (one line).
const noAuthTUINotice = "WARNING: web --no-auth: no owner token, any local user or process can drive your sessions"

// webOpenLink is the address to open the web UI: with the generated token
// as ?token= when there is one.
func webOpenLink(addr string, startup webStartup) string {
	link := "http://" + addr + "/"
	if startup.generatedToken != "" {
		link += "?token=" + url.QueryEscape(startup.generatedToken)
	}
	return link
}

// printWebStartup prints the startup lines of a web server listening on
// addr: the link on stdout (the only place the token is printed), and the
// --no-auth warning on stderr.
func printWebStartup(stdout, stderr io.Writer, addr string, startup webStartup) {
	if startup.generatedToken != "" {
		_, _ = fmt.Fprintf(stdout, "Web server: %s\n", webOpenLink(addr, startup))
		_, _ = fmt.Fprintf(stdout, "Web owner token: kept in %s (reused on restart; delete the file to make a new one)\n", startup.tokenPath)
	} else {
		_, _ = fmt.Fprintf(stdout, "Web server: %s\n", strings.TrimSuffix(webOpenLink(addr, startup), "/"))
	}
	if startup.noAuth {
		_, _ = fmt.Fprintln(stderr, noAuthWarning)
	}
}

// webStartupNotice is one TUI footer notice and the secret it carries.
type webStartupNotice struct {
	text   string
	secret string
}

// webStartupTUINotices are the startup lines for the TUI footer, which hides
// what was printed before it took the screen.
func webStartupTUINotices(addr string, startup webStartup) []webStartupNotice {
	var notices []webStartupNotice
	if startup.generatedToken != "" {
		notices = append(notices, webStartupNotice{
			text:   "Web: open " + webOpenLink(addr, startup),
			secret: startup.generatedToken,
		})
	}
	if startup.noAuth {
		notices = append(notices, webStartupNotice{text: noAuthTUINotice})
	}
	return notices
}

// checkNoAuthOptions rejects --no-auth combinations: with a token it is a
// contradiction, and on a non-loopback bind it would add a second way to
// expose an unauthenticated server. That case keeps the #3337 rule: a
// non-loopback bind without a token needs --insecure-bind, and --no-auth is
// refused there with or without it.
func checkNoAuthOptions(options webCommandOptions) error {
	if !options.noAuth {
		return nil
	}
	if options.token != "" || options.tokenFile != "" {
		return fmt.Errorf("--no-auth cannot be combined with --token or --token-file")
	}
	if loopback, err := web.IsLoopbackBind(options.listenAddr); err == nil && !loopback {
		return fmt.Errorf("--no-auth only applies to a loopback --listen address, not %q; a non-loopback bind needs --token-file (or, unsafe, --insecure-bind)", options.listenAddr)
	}
	return nil
}

// defaultWebTokenPath is where the generated owner token lives.
func defaultWebTokenPath() (string, error) {
	dir, err := session.GetAgentDeckDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, defaultWebTokenFileName), nil
}

// loadOrCreateDefaultWebToken returns the generated owner token, creating
// the token file when it is missing.
func loadOrCreateDefaultWebToken() (token, path string, err error) {
	path, err = defaultWebTokenPath()
	if err != nil {
		return "", "", fmt.Errorf("locating the web token file: %w", err)
	}
	token, err = loadOrCreateWebTokenAt(path)
	return token, path, err
}

// loadOrCreateWebTokenAt reuses the token in path, or writes a new one when
// the file is missing or does not hold a valid token. It refuses a symlink,
// anything but a regular file, and a file group or other users can access:
// such a token may already be known to someone else.
func loadOrCreateWebTokenAt(path string) (string, error) {
	for attempt := 0; attempt < 3; attempt++ {
		token, found, err := readDefaultWebToken(path)
		if err != nil {
			return "", err
		}
		if found && validDefaultWebToken(token) {
			return token, nil
		}
		token, err = newDefaultWebToken()
		if err != nil {
			return "", err
		}
		written, err := writeDefaultWebToken(path, token, found)
		if err != nil {
			return "", err
		}
		if written {
			return token, nil
		}
		// Another agent-deck created the file first: read theirs.
	}
	return "", fmt.Errorf("web token file %s keeps changing; pass --token-file or try again", path)
}

// readDefaultWebToken reads the token file. found is false when it does not
// exist; an unsafe file is an error.
func readDefaultWebToken(path string) (token string, found bool, err error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("web token file: %w", err)
	}
	if err := checkDefaultWebTokenFile(path, info); err != nil {
		return "", false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false, fmt.Errorf("web token file: %w", err)
	}
	defer func() { _ = f.Close() }()
	// The file must still be the one checked above, not a symlink or
	// another file swapped in since.
	opened, err := f.Stat()
	if err != nil {
		return "", false, fmt.Errorf("web token file: %w", err)
	}
	if !os.SameFile(info, opened) {
		return "", false, fmt.Errorf("web token file %s changed while it was read; try again", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxWebTokenFileSize+1))
	if err != nil {
		return "", false, fmt.Errorf("web token file: %w", err)
	}
	if len(data) > maxWebTokenFileSize {
		return "", true, nil // not a token: replaced by a new one
	}
	return strings.TrimSpace(string(data)), true, nil
}

// checkDefaultWebTokenFile refuses a token file that is not a private,
// regular file.
func checkDefaultWebTokenFile(path string, info fs.FileInfo) error {
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("refusing web token file %s: it is a symlink; remove it so agent-deck writes a new token, or pass --token-file", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing web token file %s: not a regular file", path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("refusing web token file %s: it is group- or world-accessible (mode %#o), so others may know the token; remove it so agent-deck writes a new one, or restrict it with: chmod 600 %s", path, perm, path)
	}
	return nil
}

// validDefaultWebToken is the check a reused token must pass: one value
// with no whitespace or control characters, strong enough for a network
// bind (ExposedTokenStrong).
func validDefaultWebToken(token string) bool {
	if strings.ContainsFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	return web.ExposedTokenStrong(token)
}

func newDefaultWebToken() (string, error) {
	b := make([]byte, defaultWebTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating the web token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// writeDefaultWebToken writes token to path through a private temp file.
// A new file is linked into place, so it never replaces a file another
// agent-deck created meanwhile (written is then false); replace swaps an
// invalid existing file.
func writeDefaultWebToken(path, token string, replace bool) (written bool, err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("creating %s for the web token: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".web-default-token-*") // mode 0600
	if err != nil {
		return false, fmt.Errorf("writing the web token: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("writing the web token: %w", err)
	}
	if _, err := tmp.WriteString(token + "\n"); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("writing the web token: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("writing the web token: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return false, fmt.Errorf("writing the web token: %w", err)
	}
	if replace {
		if err := os.Rename(tmpPath, path); err != nil {
			return false, fmt.Errorf("writing the web token: %w", err)
		}
		return true, nil
	}
	if err := os.Link(tmpPath, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, fmt.Errorf("writing the web token: %w", err)
	}
	return true, nil
}
