package session

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// Issue #3326: Claude Code's built-in EnterWorktree tool moves a running
// conversation into <dir>/.claude/worktrees/<name> and from then on files the
// transcript under projects/encode(<dir>/.claude/worktrees/<name>)/<id>.jsonl.
// The session keeps its declared path <dir>, so the resume lookup (keyed on
// encode(<dir>)) finds nothing and the restart used to launch
// `claude --session-id <id>`: a blank conversation over the old id.
//
// `claude --resume` only reads the project dir of its own cwd, so the fix runs
// the resume from the worktree dir that holds the exact transcript. The
// session's ProjectPath is not rewritten (it is the user's declared path;
// #1729 keeps it immutable to hook-reported cwd); every launch re-resolves.

// claudeWorktreesSubdir is where EnterWorktree creates its worktrees, relative
// to the session's working directory.
var claudeWorktreesSubdir = filepath.Join(".claude", "worktrees")

// movedClaudeConversation is the answer of locateMovedClaudeConversation.
type movedClaudeConversation struct {
	// Dir is the worktree directory to run `claude --resume` from. Empty when
	// no single worktree holds the conversation.
	Dir string
	// Notice is set when copies of the exact conversation exist under a
	// worktree key but none can be resumed safely (ambiguous, or the worktree
	// directory is gone). The caller must not start fresh silently then.
	Notice string
}

// locateMovedClaudeConversation looks for inst's exact conversation id under
// the project keys of the worktrees EnterWorktree creates below inst's working
// directory. It only reads: nothing is copied, moved or deleted.
//
// Exactly one existing worktree directory holding the id with conversation
// data is a match. Copies of the id in two different worktrees, a copy under
// the key of a worktree whose directory no longer exists, or a copy that
// cannot be inspected safely are never guessed between: they produce a
// Notice instead.
func (i *Instance) locateMovedClaudeConversation(sessionID string) movedClaudeConversation {
	if i == nil || !i.TranscriptIsResolvableLocally() || i.IsSandboxed() {
		return movedClaudeConversation{}
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || sessionID != strings.TrimSpace(i.ClaudeSessionID) {
		return movedClaudeConversation{}
	}
	// The id becomes a file name below: only a strict Claude conversation id
	// (a bare lowercase UUID) may touch a path. Anything else is not looked
	// up, and the fresh start says why instead of starting silently.
	if !IsBareClaudeSessionUUID(sessionID) || validateExactSessionID(sessionID) != nil {
		return movedClaudeConversation{Notice: "the recorded conversation id is not a valid Claude conversation id, so the Claude worktree folders were not checked"}
	}
	base := strings.TrimSpace(i.EffectiveWorkingDir())
	if base == "" {
		return movedClaudeConversation{}
	}

	var hits, unreadable []string
	covered := map[string]bool{}
	var scanErrs []string
	worktreesRoot, ok := containedPath(base, claudeWorktreesSubdir)
	if !ok {
		return movedClaudeConversation{Notice: "the session folder is not a clean absolute path, so the Claude worktree folders were not checked"}
	}
	entries, err := readClaudeWorktrees(filepath.Clean(base))
	if errors.Is(err, errWorktreesOutside) {
		return movedClaudeConversation{Notice: "the Claude worktrees folder resolves outside the session folder, so it was not checked"}
	}
	if err != nil && !os.IsNotExist(err) {
		// Not being able to list the worktrees is not "no worktrees".
		scanErrs = append(scanErrs, err.Error())
	}
	if err == nil {
		for _, entry := range entries {
			// DirEntry.IsDir does not follow symlinks: a symlinked entry is not
			// a worktree EnterWorktree made, and is not followed.
			if !entry.IsDir() {
				continue
			}
			wtDir, ok := containedPath(worktreesRoot, entry.Name())
			if !ok {
				unreadable = append(unreadable, filepath.Join(worktreesRoot, entry.Name()))
				continue
			}
			for _, key := range claudeProjectKeyCandidates(wtDir) {
				covered[key] = true
			}
			copies, err := claudeExactTranscriptCopiesIn(i, wtDir)
			if err != nil {
				// A copy that cannot be inspected safely (a symlink, not a
				// regular file, unreadable) is still evidence the
				// conversation may be there: never let it read as "nothing".
				sessionLog.Warn("resume_worktree_transcript_lookup_failed",
					slog.String("instance_id", logValue(i.ID)),
					slog.String("worktree", logValue(wtDir)),
					slog.String("error", logValue(err.Error())))
				unreadable = append(unreadable, wtDir)
				continue
			}
			hit, readFailed := false, false
			for _, c := range copies {
				has, err := transcriptFileHasConversationData(c.Path)
				if err != nil {
					readFailed = true
					continue
				}
				if has {
					hit = true
				}
			}
			switch {
			case readFailed:
				unreadable = append(unreadable, wtDir)
			case hit:
				hits = append(hits, wtDir)
			}
		}
	}

	orphans, orphanUnreadable, orphanErr := i.orphanedWorktreeTranscriptKeys(base, sessionID, covered)
	unreadable = append(unreadable, orphanUnreadable...)
	if orphanErr != nil {
		scanErrs = append(scanErrs, orphanErr.Error())
	}
	if len(scanErrs) > 0 {
		sessionLog.Warn("resume_worktree_scan_failed",
			slog.String("instance_id", logValue(i.ID)),
			slog.String("error", logValue(strings.Join(scanErrs, "; "))))
	}

	switch {
	case len(scanErrs) > 0 && len(hits) == 0:
		return movedClaudeConversation{Notice: fmt.Sprintf(
			"could not check the Claude worktree folders for conversation %s (%s)",
			sessionID, strings.Join(scanErrs, "; "))}
	case len(unreadable) > 0:
		sort.Strings(unreadable)
		return movedClaudeConversation{Notice: fmt.Sprintf(
			"conversation %s may be in Claude worktree folder(s) %s, but the transcript there could not be read safely",
			sessionID, strings.Join(unreadable, ", "))}
	case len(hits) == 1 && len(orphans) == 0 && len(scanErrs) == 0:
		return movedClaudeConversation{Dir: hits[0]}
	case len(scanErrs) > 0:
		return movedClaudeConversation{Notice: fmt.Sprintf(
			"conversation %s is in Claude worktree folder %s, but the other worktree folders could not be checked (%s)",
			sessionID, hits[0], strings.Join(scanErrs, "; "))}
	case len(hits)+len(orphans) > 1:
		where := append(append([]string{}, hits...), orphans...)
		sort.Strings(where)
		return movedClaudeConversation{Notice: fmt.Sprintf(
			"conversation %s has copies in %d Claude worktree folders (%s); not guessing which one to resume",
			sessionID, len(where), strings.Join(where, ", "))}
	case len(orphans) == 1:
		return movedClaudeConversation{Notice: fmt.Sprintf(
			"conversation %s was moved into a Claude worktree whose folder no longer exists (transcript kept under projects/%s)",
			sessionID, orphans[0])}
	}
	return movedClaudeConversation{}
}

// orphanedWorktreeTranscriptKeys lists the project keys under inst's own
// Claude config dir that look like a worktree of base (encode(base) followed
// by the encoded "/.claude/worktrees/") and hold <sessionID>.jsonl, minus the
// keys of worktree directories that still exist (covered).
//
// A symlinked transcript there is followed only to a regular file inside the
// projects folder; any other entry for the id that cannot be inspected safely
// (dangling or outside link, symlinked key, not a regular file, stat error)
// is returned in unreadable, never skipped silently.
// A missing projects folder is "none"; any other failure to list it is an
// error, so the caller does not mistake it for "no copies".
func (i *Instance) orphanedWorktreeTranscriptKeys(base, sessionID string, covered map[string]bool) (orphans, unreadable []string, err error) {
	configDir, err := switchSourceClaudeDir(nil, i)
	if err != nil {
		return nil, nil, err
	}
	projectsRoot := filepath.Join(configDir, "projects")
	entries, err := os.ReadDir(projectsRoot)
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list Claude projects folder: %w", err)
	}
	var prefixes []string
	for _, key := range claudeProjectKeyCandidates(base) {
		prefixes = append(prefixes, key+ConvertToClaudeDirName(string(filepath.Separator)+claudeWorktreesSubdir+string(filepath.Separator)))
	}
	for _, entry := range entries {
		name := entry.Name()
		if covered[name] {
			continue
		}
		matched := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(name, prefix) && len(name) > len(prefix) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		path, ok := containedPath(projectsRoot, name, sessionID+".jsonl")
		if !ok {
			unreadable = append(unreadable, filepath.Join(projectsRoot, name))
			continue
		}
		if !entry.IsDir() {
			// Only a symlinked key can still hold the id; a plain file
			// cannot. Not followed, but reported when the id is behind it.
			if entry.Type()&os.ModeSymlink != 0 {
				if _, statErr := os.Stat(path); statErr == nil || !os.IsNotExist(statErr) {
					unreadable = append(unreadable, filepath.Dir(path))
				}
			}
			continue
		}
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			unreadable = append(unreadable, path)
			continue
		}
		readPath := path
		if info.Mode()&os.ModeSymlink != 0 {
			target, ok := regularFileInside(path, projectsRoot)
			if !ok {
				unreadable = append(unreadable, path)
				continue
			}
			readPath = target
		} else if !info.Mode().IsRegular() {
			unreadable = append(unreadable, path)
			continue
		}
		has, err := transcriptFileHasConversationData(readPath)
		if err != nil {
			// Could not look is not "no conversation" (#3326 review round 4).
			unreadable = append(unreadable, path)
			continue
		}
		if has {
			orphans = append(orphans, name)
		}
	}
	return orphans, unreadable, nil
}

// regularFileInside resolves the symlink at path and reports the target when
// it is a regular file inside root (both sides symlink-resolved).
func regularFileInside(path, root string) (string, bool) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	if _, ok := containedPath(realRoot, mustRel(realRoot, target)...); !ok {
		return "", false
	}
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return target, true
}

// containedPath joins elem below root and returns the cleaned result only
// when root is absolute and the result stays strictly inside it. Every path
// this file reads is built through it (#3326 review: CodeQL go/path-injection).
func containedPath(root string, elem ...string) (string, bool) {
	if !filepath.IsAbs(root) {
		return "", false
	}
	cleanRoot := filepath.Clean(root)
	for _, e := range elem {
		if e == "" || e == "." || e == ".." || strings.ContainsRune(e, 0) {
			return "", false
		}
	}
	p := filepath.Clean(filepath.Join(append([]string{cleanRoot}, elem...)...))
	rel, err := filepath.Rel(cleanRoot, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return p, true
}

var errWorktreesOutside = errors.New("Claude worktrees resolve outside the session folder")

// Resolve in-tree absolute symlinks to local names (Root rejects absolute
// links), then perform the listing through the pinned session root.
func readClaudeWorktrees(base string) ([]os.DirEntry, error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	rel := "."
	leaf := filepath.Base(claudeWorktreesSubdir)
	for i, part := range []string{filepath.Dir(claudeWorktreesSubdir), leaf} {
		rel = filepath.Join(rel, part)
		info, err := root.Lstat(rel)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		realRoot, err := filepath.EvalSymlinks(base)
		if err != nil {
			return nil, err
		}
		realDir, err := filepath.EvalSymlinks(filepath.Join(base, rel))
		if i == 0 && os.IsNotExist(err) {
			return nil, fs.ErrNotExist // dangling .claude, continue the orphan scan
		}
		if err != nil {
			return nil, errWorktreesOutside
		}
		rel, err = filepath.Rel(realRoot, realDir)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			// A shared .claude alone is normal. Check only for the entry,
			// without following the leaf or listing the shared directory.
			if i == 0 {
				shared, err := os.OpenRoot(realDir)
				if err != nil {
					return nil, err
				}
				defer shared.Close()
				if _, err := shared.Lstat(leaf); os.IsNotExist(err) {
					return nil, fs.ErrNotExist
				}
			}
			return nil, errWorktreesOutside
		}
	}
	return fs.ReadDir(root.FS(), filepath.ToSlash(rel))
}

// mustRel splits path relative to root into elements for containedPath; an
// unrelated path yields "..", which containedPath rejects.
func mustRel(root, path string) []string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return []string{".."}
	}
	return []string{rel}
}

// logValue makes a session- or disk-supplied value safe for a log attribute:
// SanitizeValue escapes control characters, and newlines and carriage
// returns are then removed outright so no value can start a forged record.
func logValue(s string) string {
	s = logging.SanitizeValue(s)
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return s
}
