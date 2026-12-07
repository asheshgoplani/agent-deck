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
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/ui"
	"github.com/asheshgoplani/agent-deck/internal/web"
)

// OLD-W-1: `agent-deck web` on a loopback address with no --token or
// --token-file used to run with no owner auth at all, so any local user or
// process could drive every session. It now generates a random owner token,
// keeps it in a 0600 file in the agent-deck data dir so a restart reuses it
// (bookmarks and the 30-day auth cookie keep working), and prints the
// /?token= link once on stdout. --no-auth keeps the old behaviour, loudly.

// defaultWebAuthFileName is the owner token file in the agent-deck data dir
// (session.GetAgentDeckDir: ~/.local/share/agent-deck, or ~/.agent-deck on
// the legacy layout). One file for every profile and port: the auth cookie is
// per host, not per port, so two loopback servers with different tokens
// would keep signing each other's browser out. Not "web-token": on the
// legacy layout the guides suggest ~/.agent-deck/web-token for a
// hand-made --token-file, and a start without that flag must never
// overwrite it. The name avoids "Token" so gosec G101 does not read this
// file name as a hardcoded credential.
const defaultWebAuthFileName = "web-default-token"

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

// webStartupTUINotice is the TUI footer line about owner auth (the TUI
// hides what was printed before it took the screen): the /?token= link, or
// the --no-auth warning. ok is false when there is nothing to say (an
// operator-given token). The two never come together: --no-auth has no
// generated token.
func webStartupTUINotice(addr string, startup webStartup) (notice ui.WebAccessNotice, ok bool) {
	switch {
	case startup.generatedToken != "":
		return ui.WebAccessNotice{
			Text:   "Web: open " + webOpenLink(addr, startup),
			Secret: startup.generatedToken,
			// For a row too narrow for the link: where the token is, and
			// that the link is on the screen the TUI covers.
			Short: "Web token: " + homeRelativePath(startup.tokenPath) + " (quit to see the /?token= link agent-deck web printed)",
		}, true
	case startup.noAuth:
		return ui.WebAccessNotice{Text: noAuthTUINotice, Warning: true}, true
	}
	return ui.WebAccessNotice{}, false
}

// homeRelativePath shortens a path under $HOME to ~/... for display.
func homeRelativePath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if rel, err := filepath.Rel(home, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
		return "~/" + filepath.ToSlash(rel)
	}
	return path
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
	loopback, err := web.IsLoopbackBind(options.listenAddr)
	if err != nil {
		// Fail closed: an address that cannot be classified is not
		// known to be loopback.
		return fmt.Errorf("--no-auth only applies to a loopback --listen address; cannot tell whether %q is one: %w", options.listenAddr, err)
	}
	if !loopback {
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
	return filepath.Join(dir, defaultWebAuthFileName), nil
}

// loadOrCreateDefaultWebToken returns the generated owner token, creating
// the token file when it is missing.
func loadOrCreateDefaultWebToken() (token, path string, err error) {
	path, err = defaultWebTokenPath()
	if err != nil {
		return "", "", fmt.Errorf("locating the web token file: %w", err)
	}
	token, err = loadOrCreateWebTokenAt(path)
	if err == nil {
		// The token is printed once, in the link on stdout; no log
		// record may carry it (debug.log, the crash-dump ring buffer).
		logging.RedactSecret(token)
	}
	return token, path, err
}

// loadOrCreateWebTokenAt reuses the token in path, or writes a new one when
// the file is missing or does not hold a valid token. It refuses a symlink,
// anything but a regular file, a file group or other users can access and a
// file another user owns: such a token may already be known to someone else.
//
// Concurrent starts agree on one token. A missing file is created by linking
// a private temp file into place, which never replaces a file another start
// created meanwhile. An invalid file is replaced only under an exclusive
// lock on the data dir and only while it is still the same invalid file;
// the replacement is then created the same no-clobber way. Every start
// returns what the file holds after that, never a token it wrote but lost.
func loadOrCreateWebTokenAt(path string) (string, error) {
	for attempt := 0; attempt < 20; attempt++ {
		cur, err := readDefaultWebToken(path)
		if errors.Is(err, errWebTokenFileChanged) {
			continue // another start swapped the file while it was read
		}
		if err != nil {
			return "", err
		}
		if cur.found && validDefaultWebToken(cur.token) {
			return cur.token, nil
		}
		if cur.found {
			if err := removeInvalidWebToken(path, cur); err != nil {
				return "", err
			}
		}
		token, err := newDefaultWebToken()
		if err != nil {
			return "", err
		}
		if err := linkNewWebToken(path, token); err != nil {
			return "", err
		}
		// Whether this start's file or another one's is in place now,
		// use what the file holds: read it again.
	}
	return "", fmt.Errorf("web token file %s keeps changing; pass --token-file or try again", path)
}

// errWebTokenFileChanged is a token file swapped between its check and its
// read: read it again.
var errWebTokenFileChanged = errors.New("web token file changed while it was read")

// webTokenFile is what readDefaultWebToken found at the token path.
type webTokenFile struct {
	found bool
	token string // trimmed content; "" for an oversized file
	raw   []byte // content as read, to recognise the same invalid file
	info  fs.FileInfo
}

// readDefaultWebToken reads the token file. found is false when it does not
// exist; an unsafe file is an error.
func readDefaultWebToken(path string) (webTokenFile, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return webTokenFile{}, nil
	}
	if err != nil {
		return webTokenFile{}, fmt.Errorf("web token file: %w", err)
	}
	if err := checkDefaultWebTokenFile(path, info); err != nil {
		return webTokenFile{}, err
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return webTokenFile{}, errWebTokenFileChanged
	}
	if err != nil {
		return webTokenFile{}, fmt.Errorf("web token file: %w", err)
	}
	defer func() { _ = f.Close() }()
	// The file must still be the one checked above, not a symlink or
	// another file swapped in since.
	opened, err := f.Stat()
	if err != nil {
		return webTokenFile{}, fmt.Errorf("web token file: %w", err)
	}
	if !os.SameFile(info, opened) {
		return webTokenFile{}, errWebTokenFileChanged
	}
	data, err := io.ReadAll(io.LimitReader(f, maxWebTokenFileSize+1))
	if err != nil {
		return webTokenFile{}, fmt.Errorf("web token file: %w", err)
	}
	cur := webTokenFile{found: true, raw: data, info: info}
	if len(data) <= maxWebTokenFileSize {
		cur.token = strings.TrimSpace(string(data))
	} // else: not a token, replaced by a new one
	return cur, nil
}

// webTokenOwnerUID is the uid a token file must belong to (a variable so a
// test can act as another user without root).
var webTokenOwnerUID = os.Geteuid

// checkDefaultWebTokenFile refuses a token file that is not a private,
// regular file of the current user.
func checkDefaultWebTokenFile(path string, info fs.FileInfo) error {
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("refusing web token file %s: it is a symlink; remove it so agent-deck writes a new token, or pass --token-file", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing web token file %s: not a regular file", path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != webTokenOwnerUID() {
		return fmt.Errorf("refusing web token file %s: it is owned by another user (uid %d), who may know the token; remove it so agent-deck writes a new one, or pass --token-file", path, st.Uid)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("refusing web token file %s: it is group- or world-accessible (mode %#o), so others may know the token; remove it so agent-deck writes a new one, or restrict it with: chmod 600 %s", path, perm, path)
	}
	return nil
}

// validDefaultWebToken is the check a reused token must pass: exactly what
// newDefaultWebToken makes, 64 lower-case hex characters. Anything else,
// such as a hand-written token, is replaced by a new one: the /?token= link
// escapes URL-reserved characters, and that escaped form would reach the log
// past the redaction of the token itself. A hand-made token belongs in
// --token-file, which this file never touches. The value must also be
// strong enough for a network bind (ExposedTokenStrong).
func validDefaultWebToken(token string) bool {
	if len(token) != 2*defaultWebTokenBytes {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	// Also strong enough for a network bind (a hand-written run of one
	// character is not a token).
	return web.ExposedTokenStrong(token)
}

func newDefaultWebToken() (string, error) {
	b := make([]byte, defaultWebTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating the web token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// removeInvalidWebToken removes the invalid token file cur, under an
// exclusive lock on its dir, only if the path still holds that same file
// with the same content. Another start that replaced it first has made a
// valid file, which is left alone. Only this function removes a token file
// and it holds the lock, so the file it checked is the file it removes.
func removeInvalidWebToken(path string, cur webTokenFile) error {
	unlock, err := lockWebTokenDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer unlock()
	now, err := readDefaultWebToken(path)
	if errors.Is(err, errWebTokenFileChanged) {
		return nil // read it again outside the lock
	}
	if err != nil {
		return err
	}
	if !now.found || !os.SameFile(now.info, cur.info) || string(now.raw) != string(cur.raw) {
		return nil // already replaced: the caller reads the new file
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("replacing the invalid web token file: %w", err)
	}
	return nil
}

// webTokenLockWait bounds the wait for another start that is replacing an
// invalid token file.
const webTokenLockWait = 10 * time.Second

// lockWebTokenDir takes an exclusive flock on the data dir itself (no lock
// file to leave behind). The lock goes with the process if it dies.
func lockWebTokenDir(dir string) (unlock func(), err error) {
	d, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("locking %s for the web token: %w", dir, err)
	}
	deadline := time.Now().Add(webTokenLockWait)
	for {
		err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(d.Fd()), syscall.LOCK_UN)
				_ = d.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = d.Close()
			return nil, fmt.Errorf("locking %s for the web token: %w", dir, err)
		}
		if time.Now().After(deadline) {
			_ = d.Close()
			return nil, fmt.Errorf("locking %s for the web token: another agent-deck holds it; try again", dir)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// linkNewWebToken writes token to a private temp file and links it into
// place at path. It never replaces a file: when another start created path
// meanwhile, its file stays and the caller reads it.
func linkNewWebToken(path, token string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s for the web token: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".web-default-token-*") // mode 0600
	if err != nil {
		return fmt.Errorf("writing the web token: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing the web token: %w", err)
	}
	if _, err := tmp.WriteString(token + "\n"); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing the web token: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing the web token: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing the web token: %w", err)
	}
	if err := os.Link(tmpPath, path); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("writing the web token: %w", err)
	}
	return nil
}
