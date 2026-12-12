package session

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// LinkScanSource is the native record the observability link scanner
// (internal/obs/links) reads for one session: the harness and the file.
type LinkScanSource struct {
	Tool string
	Path string
}

// LinkScanSourceFor is LinkScanResolver.Source for one session. A pass
// over many sessions should use one NewLinkScanResolver.
func LinkScanSourceFor(inst *Instance) (LinkScanSource, bool) {
	return NewLinkScanResolver().Source(inst)
}

// LinkScanResolver finds the native records of one link scan pass. It
// lists the Gemini chat dirs once per pass, not once per session.
type LinkScanResolver struct {
	gemini *geminiChatIndex
}

// NewLinkScanResolver returns a resolver for one pass.
func NewLinkScanResolver() *LinkScanResolver { return &LinkScanResolver{} }

// Source resolves the native record of a local Gemini, Pi or OpenCode
// session from its stored identity, without pane access. Claude
// and Codex sessions go through ListedTranscriptPaths. It returns false
// for any other tool (custom tools included: compatible_with knows only
// claude and codex, and agent-deck stores no native identity for a custom
// tool), a remote or containerised session, a session with no stored
// identity, or a record that is missing or not uniquely this session's.
// The link scanner checks the path is inside the harness's transcript
// root before reading it.
func (r *LinkScanResolver) Source(inst *Instance) (LinkScanSource, bool) {
	if inst == nil || !inst.TranscriptIsResolvableLocally() {
		return LinkScanSource{}, false
	}
	switch inst.Tool {
	case "pi":
		// The exact session document (persisted identity, or the single
		// validated file in this instance's own Pi directory).
		doc, err := piSessionDocument(inst)
		if err != nil {
			return LinkScanSource{}, false
		}
		return LinkScanSource{Tool: "pi", Path: doc.Path}, true
	}
	// The other harnesses keep their records in the user's home, which a
	// containerised session does not write to.
	if inst.IsSandboxed() {
		return LinkScanSource{}, false
	}
	switch inst.Tool {
	case "gemini":
		if r.gemini == nil {
			r.gemini = newGeminiChatIndex(filepath.Join(GetGeminiConfigDir(), "tmp"))
		}
		if path := r.gemini.chatFor(inst.GeminiSessionID, inst.EffectiveWorkingDir()); path != "" {
			return LinkScanSource{Tool: "gemini", Path: path}, true
		}
	case "opencode":
		if path := openCodeSessionFile(inst.OpenCodeSessionID); path != "" {
			return LinkScanSource{Tool: "opencode", Path: path}, true
		}
	}
	return LinkScanSource{}, false
}

// geminiChat is one Gemini chat document: its project dir (the hash) and
// path.
type geminiChat struct {
	project, path string
	mtimeNS       int64
}

// geminiChatIndex lists every chat document under the Gemini tmp dir
// once, keyed by the 8 id characters Gemini puts in the file name
// (session-<time>-<first 8 characters of the id>.json). Only real
// directories (tmp/<hash>, tmp/<hash>/chats) and regular files are
// listed: a symlink anywhere below tmp is skipped, never followed.
type geminiChatIndex struct {
	realTmp string
	byShort map[string][]geminiChat
}

func newGeminiChatIndex(tmp string) *geminiChatIndex {
	idx := &geminiChatIndex{byShort: map[string][]geminiChat{}}
	real, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		return idx
	}
	idx.realTmp = real
	projects, err := os.ReadDir(real)
	if err != nil {
		return idx
	}
	for _, p := range projects {
		if !p.IsDir() || p.Type()&os.ModeSymlink != 0 {
			continue
		}
		chats := filepath.Join(real, p.Name(), "chats")
		if info, err := os.Lstat(chats); err != nil || !info.IsDir() {
			continue // missing, or a symlink
		}
		files, err := os.ReadDir(chats)
		if err != nil {
			continue
		}
		for _, f := range files {
			name := f.Name()
			if !f.Type().IsRegular() || !strings.HasPrefix(name, "session-") || !strings.HasSuffix(name, ".json") {
				continue
			}
			stem := strings.TrimSuffix(name, ".json")
			if len(stem) < len("session-")+9 || stem[len(stem)-9] != '-' {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			short := stem[len(stem)-8:]
			idx.byShort[short] = append(idx.byShort[short], geminiChat{project: p.Name(), path: filepath.Join(chats, name), mtimeNS: info.ModTime().UnixNano()})
		}
	}
	return idx
}

// chatFor returns the chat document whose sessionId is exactly id: the
// newest such file in the project's own chats dir (Gemini can write
// several files for one id; only the newest is scanned), else the newest
// in the one other project dir that holds the id (agent-deck may hash a
// different path than Gemini did, e.g. through a symlinked working dir).
// When several other project dirs hold the id, none is chosen: the
// session's own record cannot be told apart. "" when there is none.
func (idx *geminiChatIndex) chatFor(id, project string) string {
	id = strings.TrimSpace(id)
	if len(id) < 8 || validateExactSessionID(id) != nil {
		return ""
	}
	own := ""
	if project != "" {
		own = HashProjectPath(project)
	}
	best := map[string]geminiChat{} // newest confirmed chat per project dir
	for _, c := range idx.byShort[id[:8]] {
		if geminiChatSessionID(idx.realTmp, c.path) != id {
			continue
		}
		if b, ok := best[c.project]; !ok || c.mtimeNS > b.mtimeNS {
			best[c.project] = c
		}
	}
	if c, ok := best[own]; ok {
		return c.path
	}
	if len(best) == 1 {
		for _, c := range best {
			return c.path
		}
	}
	return ""
}

// geminiChatHeadBytes bounds how much of a chat document is read to find
// its sessionId (Gemini writes it first, before the messages).
const geminiChatHeadBytes = 64 << 10

// geminiChatSessionID returns the top-level sessionId of the Gemini chat
// document at path, read from its head only; "" when the head has none
// before the messages array. The file's directory must resolve inside
// realTmp, and the file is opened with O_NOFOLLOW and O_NONBLOCK (a
// symlink or FIFO swapped in is never followed or waited on) and must be
// a regular file.
func geminiChatSessionID(realTmp, path string) string {
	if realTmp == "" {
		return ""
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return ""
	}
	if rel, err := filepath.Rel(realTmp, dir); err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return ""
	}
	fd, err := unix.Open(filepath.Join(dir, filepath.Base(path)), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return ""
	}
	f := os.NewFile(uintptr(fd), "gemini chat")
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	dec := json.NewDecoder(io.LimitReader(f, geminiChatHeadBytes))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return ""
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return ""
		}
		switch key {
		case "sessionId":
			var id string
			if dec.Decode(&id) != nil {
				return ""
			}
			return id
		case "messages":
			return ""
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return ""
		}
	}
	return ""
}

// openCodeSessionFile returns OpenCode's session file for id,
// <storage>/session/<projectID>/<id>.json, when exactly one exists.
func openCodeSessionFile(id string) string {
	id = strings.TrimSpace(id)
	if validateExactSessionID(id) != nil {
		return ""
	}
	home, _ := os.UserHomeDir()
	storage := openCodeStorageDir(strings.TrimSpace(home))
	if storage == "" {
		return ""
	}
	matches, _ := filepath.Glob(filepath.Join(storage, "session", "*", id+".json"))
	var found []string
	for _, m := range matches {
		if info, err := os.Lstat(m); err == nil && info.Mode().IsRegular() {
			found = append(found, m)
		}
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}
