package session

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	_ "modernc.org/sqlite"
)

func validateHandoffArtifactFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink artifact: %s", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("artifact is not a regular file: %s", path)
	}
	return nil
}

// openHandoffSQLite opens a session store below root for a short read. It must
// not disturb a harness that has the store open, so it never writes and never
// takes a lock that a writer waits for: a WAL store nobody has open is read as
// immutable, because an ordinary read-only open would create side files next
// to it (and fail in a read-only directory), and a rollback-journal store,
// whose readers block its writer, is read from a copy in memory.
func openHandoffSQLite(root, path string) (*sql.DB, error) {
	if err := validateHandoffArtifactFile(path); err != nil {
		return nil, err
	}
	confined, err := confinedHandoffPath(root, path)
	if err != nil {
		return nil, err
	}
	query := "?mode=ro&_pragma=busy_timeout(2000)&_pragma=query_only(1)"
	wal, idle, err := walStore(confined)
	if err != nil {
		return nil, fmt.Errorf("inspect SQLite session store %s: %w", path, err)
	}
	if !wal {
		data, err := readRollbackStore(confined)
		if err != nil {
			return nil, fmt.Errorf("read SQLite session store %s: %w", path, err)
		}
		return openHandoffSQLiteCopy(data)
	}
	if idle {
		query += "&immutable=1"
	}
	uri := url.URL{Scheme: "file", Path: confined}
	db, err := sql.Open("sqlite", uri.String()+query)
	if err != nil {
		return nil, fmt.Errorf("open SQLite session store %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// walStore reports whether path is a WAL-mode store, and whether it has no
// side files. An open connection keeps them, so without them the main file is
// complete.
func walStore(path string) (wal, idle bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, false, err
	}
	defer f.Close()
	header := make([]byte, 20)
	if _, err := io.ReadFull(f, header); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, false, nil // empty or not SQLite: the first query reports it
		}
		return false, false, err
	}
	if header[18] != 2 && header[19] != 2 { // file format versions: 2 is WAL
		return false, false, nil
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(path + suffix); err == nil {
			return true, false, nil
		} else if !os.IsNotExist(err) {
			return true, false, err
		}
	}
	return true, true, nil
}

// maxHandoffStoreCopyBytes bounds the copy of a rollback-journal store.
const maxHandoffStoreCopyBytes int64 = 512 << 20

// readRollbackStore copies a rollback-journal store without locking it. The
// copy counts only when no transaction was open or finished meanwhile: a
// writer keeps a journal file while it changes the store, and every change
// moves the file's modification time or its header's change counter.
func readRollbackStore(path string) ([]byte, error) {
	for attempt := 0; attempt < 20; attempt++ {
		if attempt > 0 {
			time.Sleep(100 * time.Millisecond)
		}
		if busy, err := rollbackJournalActive(path); err != nil {
			return nil, err
		} else if busy {
			continue
		}
		before, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		data, err := readHandoffArtifactBounded(path, maxHandoffStoreCopyBytes)
		if err != nil {
			return nil, err
		}
		header, err := readFileHead(path, 100)
		if err != nil {
			return nil, err
		}
		after, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		busy, err := rollbackJournalActive(path)
		if err != nil {
			return nil, err
		}
		if !busy && after.ModTime().Equal(before.ModTime()) && after.Size() == int64(len(data)) && bytes.HasPrefix(data, header) {
			return data, nil
		}
	}
	return nil, fmt.Errorf("the store is being written; try again when the session is idle")
}

// rollbackJournalActive reports a journal that belongs to an open or crashed
// transaction. Finished ones are deleted, emptied, or have a zeroed header.
func rollbackJournalActive(path string) (bool, error) {
	head, err := readFileHead(path+"-journal", 8)
	if os.IsNotExist(err) {
		return false, nil
	}
	return len(bytes.Trim(head, "\x00")) > 0, err
}

func readFileHead(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}

// openHandoffSQLiteCopy opens a store's bytes as an in-memory database.
func openHandoffSQLiteCopy(data []byte) (*sql.DB, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, fmt.Errorf("open SQLite session store copy: %w", err)
	}
	db.SetMaxOpenConns(1) // the copy lives in one connection
	if len(data) == 0 {
		return db, nil
	}
	conn, err := db.Conn(context.Background())
	if err == nil {
		err = conn.Raw(func(driver any) error {
			store, ok := driver.(interface{ Deserialize([]byte) error })
			if !ok {
				return fmt.Errorf("SQLite driver cannot load a store from memory")
			}
			return store.Deserialize(data)
		})
		err = errors.Join(err, conn.Close())
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("load SQLite session store copy: %w", err), db.Close())
	}
	return db, nil
}

const maxHandoffStoreRows = 200_000

// checkHandoffStoreSize refuses a conversation above the transcript size limit
// before any of it is loaded. sizes selects one byte count per row.
func checkHandoffStoreSize(db *sql.DB, sizes string, args ...any) error {
	var rows, size int64
	// #nosec G202 -- sizes is a constant query at every call site.
	if err := db.QueryRow("SELECT COUNT(*), COALESCE(SUM(n), 0) FROM ("+sizes+")", args...).Scan(&rows, &size); err != nil {
		return fmt.Errorf("measure stored conversation: %w", err)
	}
	if size > maxReadableContextArtifactBytes || rows > maxHandoffStoreRows {
		return fmt.Errorf("stored conversation has %d rows and %d bytes, exceeding the readable projection safety limit of %d rows and %d bytes",
			rows, size, maxHandoffStoreRows, maxReadableContextArtifactBytes)
	}
	return nil
}

func exportParsedPortable(inst *Instance, sessionID, path, format string, sourceData []byte, items []handoffItem, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("source %s has no exact session ID", inst.Tool)
	}
	payloadText, summary, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{
		MaxBytes: maxBytes, CurrentPrompt: currentPrompt, IncludeToolOutput: includeToolOutput,
	})
	if err != nil {
		return nil, err
	}
	source := ContextSourceIdentity{
		InstanceID: inst.ID, Tool: canonicalPortableSourceHarness(inst.Tool), SessionID: sessionID,
		Account: inst.Account, ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(),
		Title: inst.Title, GroupPath: inst.GroupPath,
	}
	return newStructuredPortableExport(sourceData, []byte(payloadText), source, path, format, &summary)
}

// discloseWorkspaceIdentity marks an export whose tool records no conversation
// ID per Agent Deck session: the workspace's newest conversation was used, and
// a second session in the same directory could own it.
func discloseWorkspaceIdentity(export *ContextExport, err error) (*ContextExport, error) {
	if err != nil {
		return nil, err
	}
	export.Manifest.Cautions = append(export.Manifest.Cautions, fmt.Sprintf(
		"%s records no conversation ID per session; the newest conversation in the working directory (%s) was used, so check it when several sessions share the directory",
		export.Manifest.Source.Tool, export.Manifest.Source.SessionID))
	return export, nil
}

// readConfinedHandoffArtifact reads an artifact below root within the size limit.
func readConfinedHandoffArtifact(root, path string) ([]byte, error) {
	if _, err := os.Lstat(path); err != nil {
		return nil, err
	}
	confined, err := confinedHandoffPath(root, path)
	if err != nil {
		return nil, err
	}
	return readHandoffArtifactBounded(confined, maxReadableContextArtifactBytes)
}

// --- OMP (Oh My Pi) ---------------------------------------------------------

func exactOMPSessionFile(inst *Instance) (path, id string, data []byte, err error) {
	if inst == nil || inst.Tool != "omp" {
		return "", "", nil, fmt.Errorf("omp context export requires an omp session")
	}
	if !inst.TranscriptIsResolvableLocally() {
		return "", "", nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", "", nil, fmt.Errorf("resolve omp home: %w", err)
	}
	if err := validateExactSessionID(inst.ID); err != nil {
		return "", "", nil, fmt.Errorf("invalid omp instance ID: %w", err)
	}
	dir := filepath.Join(home, ".omp", "agent-deck", inst.ID)
	info, statErr := os.Lstat(dir)
	if statErr != nil {
		return "", "", nil, fmt.Errorf("%w for omp session in %s", errNoExactContextArtifact, dir)
	}
	if _, err := confinedHandoffPath(filepath.Join(home, ".omp"), dir); err != nil {
		return "", "", nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", "", nil, fmt.Errorf("omp session directory is not a real directory: %s", dir)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		return "", "", nil, fmt.Errorf("read omp session directory: %w", readErr)
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".jsonl") {
			continue
		}
		candidate := filepath.Join(dir, entry.Name())
		if validateHandoffArtifactFile(candidate) != nil {
			return "", "", nil, fmt.Errorf("omp session artifact is not a regular non-symlink file: %s", candidate)
		}
		files = append(files, candidate)
	}
	if len(files) == 0 {
		return "", "", nil, fmt.Errorf("%w for omp session %s", errNoExactContextArtifact, inst.ID)
	}
	if len(files) > 1 {
		return "", "", nil, fmt.Errorf("ambiguous exact context artifact for omp session %s (%d matches)", inst.ID, len(files))
	}
	path = files[0]
	data, err = readHandoffArtifactBounded(path, maxReadableContextArtifactBytes)
	if err != nil {
		return "", "", nil, err
	}
	var header struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Cwd  string `json:"cwd"`
	}
	for _, line := range handoffLines(data) {
		if json.Unmarshal(line, &header) != nil {
			continue
		}
		break
	}
	if header.Type != "session" {
		return "", "", nil, fmt.Errorf("omp session artifact has no session header: %s", path)
	}
	if err := validateExactSessionID(header.ID); err != nil {
		return "", "", nil, fmt.Errorf("invalid omp session identity: %w", err)
	}
	return path, header.ID, data, nil
}

func exactOMPSessionID(inst *Instance) (string, error) {
	_, id, _, err := exactOMPSessionFile(inst)
	return id, err
}

func exportOMPContext(inst *Instance, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	path, id, data, err := exactOMPSessionFile(inst)
	if err != nil {
		return nil, err
	}
	items := extractPiHandoffItems(data)
	return exportParsedPortable(inst, id, path, "omp-session-jsonl", data, items, maxBytes, currentPrompt, includeToolOutput)
}

// --- Antigravity CLI --------------------------------------------------------

func exportAntigravityContext(inst *Instance, expectedID string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || !IsAntigravityCompatible(inst.Tool) {
		return nil, fmt.Errorf("Antigravity context export requires an Antigravity session")
	}
	id := strings.TrimSpace(expectedID)
	if id == "" {
		id = strings.TrimSpace(inst.AntigravitySessionID)
	}
	if id == "" {
		id = strings.TrimSpace(inst.effectiveAntigravitySessionID())
	}
	if err := validateExactSessionID(id); err != nil {
		return nil, fmt.Errorf("invalid Antigravity session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	path := filepath.Join(inst.antigravityDataDir(), "conversations", id+".db")
	db, err := openHandoffSQLite(inst.antigravityDataDir(), path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w for Antigravity session %s", errNoExactContextArtifact, id)
		}
		return nil, fmt.Errorf("open Antigravity conversation: %w", err)
	}
	defer db.Close()
	if err := checkHandoffStoreSize(db, `SELECT octet_length(step_payload) AS n FROM steps WHERE step_type IN (14, 15)`); err != nil {
		return nil, fmt.Errorf("read Antigravity conversation: %w", err)
	}
	rows, err := db.Query(`SELECT idx, step_type, step_payload FROM steps WHERE step_type IN (14, 15) ORDER BY idx`)
	if err != nil {
		return nil, fmt.Errorf("read Antigravity conversation: %w", err)
	}
	defer rows.Close()
	parser := newHandoffStreamParser()
	var sourceData bytes.Buffer
	for rows.Next() {
		var idx int64
		var stepType int
		var payload []byte
		if err := rows.Scan(&idx, &stepType, &payload); err != nil {
			return nil, fmt.Errorf("scan Antigravity step: %w", err)
		}
		switch stepType {
		case 14:
			// User payload: step field 19 -> user message field 2.
			if outer := protoFirstBytes(payload, 19); outer != nil {
				if text := strings.TrimSpace(string(protoFirstBytes(outer, 2))); text != "" {
					parser.addTurn(fmt.Sprintf("step-%d", idx), "user", text)
					fmt.Fprintf(&sourceData, "%d:14:%s\n", idx, text)
				}
			}
		case 15:
			// Assistant payload: step field 20 -> assistant text field 1 (or
			// field 8 when the primary text field is empty).
			if outer := protoFirstBytes(payload, 20); outer != nil {
				text := strings.TrimSpace(string(protoFirstBytes(outer, 1)))
				if text == "" {
					text = strings.TrimSpace(string(protoFirstBytes(outer, 8)))
				}
				if text != "" {
					parser.addTurn(fmt.Sprintf("step-%d", idx), "assistant", text)
					fmt.Fprintf(&sourceData, "%d:15:%s\n", idx, text)
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read Antigravity steps: %w", err)
	}
	return exportParsedPortable(inst, id, path, "antigravity-conversations-sqlite", sourceData.Bytes(), parser.items, maxBytes, currentPrompt, includeToolOutput)
}

// protoFirstBytes returns the first length-delimited field `want` from a
// protobuf wire message, rejecting malformed lengths instead of panicking.
func protoFirstBytes(data []byte, want uint64) []byte {
	i := 0
	for i < len(data) {
		key, n, ok := protoVarint(data[i:])
		if !ok {
			return nil
		}
		i += n
		field, wire := key>>3, key&7
		switch wire {
		case 0:
			_, n, ok := protoVarint(data[i:])
			if !ok {
				return nil
			}
			i += n
		case 1:
			if i+8 > len(data) {
				return nil
			}
			i += 8
		case 2:
			length, n, ok := protoVarint(data[i:])
			if !ok {
				return nil
			}
			remaining := len(data) - i - n
			if remaining < 0 || length > uint64(remaining) {
				return nil
			}
			size := int(length) // #nosec G115 -- length is bounded by remaining (an int) above
			i += n
			value := data[i : i+size]
			if field == want {
				return value
			}
			i += size
		case 5:
			if i+4 > len(data) {
				return nil
			}
			i += 4
		default:
			return nil
		}
	}
	return nil
}

func protoVarint(data []byte) (uint64, int, bool) {
	var value uint64
	for i := 0; i < len(data) && i < 10; i++ {
		c := data[i]
		value |= uint64(c&0x7f) << (7 * i)
		if c&0x80 == 0 {
			return value, i + 1, true
		}
	}
	return 0, 0, false
}

// --- Hermes -----------------------------------------------------------------

func exportHermesContext(inst *Instance, expectedID string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || inst.Tool != "hermes" {
		return nil, fmt.Errorf("Hermes context export requires a Hermes session")
	}
	id := strings.TrimSpace(expectedID)
	if id == "" {
		id = strings.TrimSpace(inst.HermesSessionID)
	}
	if err := validateExactSessionID(id); err != nil {
		return nil, fmt.Errorf("invalid Hermes session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	dir := GetHermesConfigDir()
	dbPath := filepath.Join(dir, "state.db")
	if _, statErr := os.Stat(dbPath); statErr == nil {
		db, err := openHandoffSQLite(dir, dbPath)
		if err != nil {
			return nil, fmt.Errorf("open Hermes state store: %w", err)
		}
		defer db.Close()
		var exists int
		err = db.QueryRow(`SELECT 1 FROM sessions WHERE id = ?`, id).Scan(&exists)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("read Hermes session: %w", err)
		}
		if err == nil {
			parser := newHandoffStreamParser()
			if err := checkHandoffStoreSize(db, `SELECT octet_length(COALESCE(content,'')) + octet_length(COALESCE(tool_calls,'')) AS n
				FROM messages WHERE session_id = ?`, id); err != nil {
				return nil, fmt.Errorf("read Hermes messages: %w", err)
			}
			rows, err := db.Query(`SELECT role, COALESCE(content,''), COALESCE(tool_calls,''), COALESCE(tool_call_id,''), COALESCE(tool_name,'')
				FROM messages WHERE session_id = ? ORDER BY id`, id)
			if err != nil {
				return nil, fmt.Errorf("read Hermes messages: %w", err)
			}
			defer rows.Close()
			var sourceData bytes.Buffer
			index := 0
			for rows.Next() {
				index++
				var role, content, toolCalls, toolCallID, toolName string
				if err := rows.Scan(&role, &content, &toolCalls, &toolCallID, &toolName); err != nil {
					return nil, fmt.Errorf("scan Hermes message: %w", err)
				}
				fmt.Fprintf(&sourceData, "%s\x00%s\x00%s\x00%s\x00%s\n", role, content, toolCalls, toolCallID, toolName)
				switch strings.ToLower(strings.TrimSpace(role)) {
				case "user", "assistant":
					parser.addTurn(fmt.Sprintf("hermes-%d", index), role, content)
					if strings.EqualFold(role, "assistant") && strings.TrimSpace(toolCalls) != "" {
						for _, call := range parseOpenAIToolCalls(json.RawMessage(toolCalls)) {
							if call.Name == "" {
								call.Name = toolName
							}
							parser.addToolCall(call.Name, call.Input, call.ID)
						}
					}
				case "tool":
					parser.attachToolResult(toolCallID, content, handoffOutputLooksError(content))
				}
			}
			if err := rows.Err(); err != nil {
				return nil, fmt.Errorf("read Hermes messages: %w", err)
			}
			return exportParsedPortable(inst, id, dbPath, "hermes-state-sqlite", sourceData.Bytes(), parser.items, maxBytes, currentPrompt, includeToolOutput)
		}
	}
	// Legacy per-session JSON (older Hermes releases).
	legacyPath := filepath.Join(dir, "sessions", "session_"+id+".json")
	data, err := readConfinedHandoffArtifact(dir, legacyPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w for Hermes session %s", errNoExactContextArtifact, id)
		}
		return nil, fmt.Errorf("read Hermes session artifact: %w", err)
	}
	var doc struct {
		SessionID string            `json:"session_id"`
		Messages  []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse Hermes session artifact: %w", err)
	}
	if strings.TrimSpace(doc.SessionID) != "" && doc.SessionID != id {
		return nil, fmt.Errorf("Hermes session identity mismatch: requested %q, file contains %q", id, doc.SessionID)
	}
	parser := newHandoffStreamParser()
	for i, raw := range doc.Messages {
		obj, ok := decodeHandoffObject(raw)
		if !ok {
			continue
		}
		if !parseGenericMessageRecord(parser, obj, fmt.Sprintf("hermes-%d", i+1)) {
			// Messages may be wrapped in a nested "message" object.
			if nested, ok := decodeHandoffObject(obj["message"]); ok {
				parseGenericMessageRecord(parser, nested, fmt.Sprintf("hermes-%d", i+1))
			}
		}
	}
	return exportParsedPortable(inst, id, legacyPath, "hermes-session-json", data, parser.items, maxBytes, currentPrompt, includeToolOutput)
}

// --- Devin ------------------------------------------------------------------

func exportDevinContext(inst *Instance, expectedID string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || !IsDevinCompatible(inst.Tool) {
		return nil, fmt.Errorf("Devin context export requires a Devin session")
	}
	id := strings.TrimSpace(expectedID)
	if id == "" {
		id = strings.TrimSpace(inst.DevinSessionID)
	}
	if err := validateExactSessionID(id); err != nil {
		return nil, fmt.Errorf("invalid Devin session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() || inst.IsSandboxed() {
		return nil, fmt.Errorf("the Devin session is not on this machine")
	}
	path := GetDevinSessionsDBPath()
	if path == "" {
		return nil, fmt.Errorf("%w for Devin session %s", errNoExactContextArtifact, id)
	}
	db, err := openHandoffSQLite(filepath.Dir(path), path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w for Devin session %s", errNoExactContextArtifact, id)
		}
		return nil, err
	}
	defer db.Close()
	var head sql.NullInt64
	if err := db.QueryRow(`SELECT main_chain_id FROM sessions WHERE id = ?`, id).Scan(&head); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w for Devin session %s", errNoExactContextArtifact, id)
		}
		return nil, fmt.Errorf("read Devin session: %w", err)
	}
	parser := newHandoffStreamParser()
	var sourceData bytes.Buffer
	if head.Valid {
		if err := checkHandoffStoreSize(db, `SELECT octet_length(chat_message) AS n FROM message_nodes WHERE session_id = ?`, id); err != nil {
			return nil, fmt.Errorf("walk Devin conversation: %w", err)
		}
		rows, err := db.Query(`WITH RECURSIVE chain(node_id, parent_node_id) AS (
			SELECT node_id, parent_node_id FROM message_nodes WHERE session_id = ?1 AND node_id = ?2
			UNION
			SELECT m.node_id, m.parent_node_id FROM message_nodes m
			  JOIN chain c ON m.session_id = ?1 AND m.node_id = c.parent_node_id
		)
		SELECT c.node_id, c.parent_node_id, m.chat_message
		  FROM chain c JOIN message_nodes m ON m.session_id = ?1 AND m.node_id = c.node_id
		 LIMIT ?3`, id, head.Int64, maxHandoffStoreRows)
		if err != nil {
			return nil, fmt.Errorf("walk Devin conversation: %w", err)
		}
		type node struct {
			parent sql.NullInt64
			raw    []byte
		}
		nodes := map[int64]node{}
		for rows.Next() {
			var idNode int64
			var parent sql.NullInt64
			var raw []byte
			if err := rows.Scan(&idNode, &parent, &raw); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan Devin conversation node: %w", err)
			}
			nodes[idNode] = node{parent: parent, raw: raw}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("walk Devin conversation: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		var order []int64
		seen := map[int64]bool{}
		for at, ok := head.Int64, true; ok && !seen[at]; {
			n, found := nodes[at]
			if !found {
				break
			}
			seen[at] = true
			order = append(order, at)
			at, ok = n.parent.Int64, n.parent.Valid
		}
		// The parent walk above yields newest first; reverse into root-first.
		for left, right := 0, len(order)-1; left < right; left, right = left+1, right-1 {
			order[left], order[right] = order[right], order[left]
		}
		for _, pos := range order {
			raw := nodes[pos].raw
			sourceData.Write(raw)
			sourceData.WriteByte('\n')
			var msg struct {
				MessageID string          `json:"message_id"`
				Role      string          `json:"role"`
				Content   json.RawMessage `json:"content"`
				Thinking  struct {
					Thinking string `json:"thinking"`
				} `json:"thinking"`
				ToolCalls  []json.RawMessage `json:"tool_calls"`
				ToolCallID string            `json:"tool_call_id"`
				Metadata   struct {
					IsUserInput *bool `json:"is_user_input"`
				} `json:"metadata"`
			}
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			text := handoffTurnText(msg.Content)
			switch strings.ToLower(strings.TrimSpace(msg.Role)) {
			case "user":
				if msg.Metadata.IsUserInput != nil && !*msg.Metadata.IsUserInput {
					continue
				}
				parser.addTurn(msg.MessageID, "user", text)
			case "assistant":
				parser.addTurn(msg.MessageID, "assistant", text)
				for _, callRaw := range msg.ToolCalls {
					callObj, ok := decodeHandoffObject(callRaw)
					if !ok {
						continue
					}
					name := handoffJSONString(callObj["name"])
					input := firstNonEmptyRaw(callObj["arguments"], callObj["input"], callObj["args"])
					if fn := handoffDecodeInput(callObj["function"]); fn != nil {
						if name == "" {
							name = handoffJSONString(fn["name"])
						}
						input = fn["arguments"]
					}
					parser.addToolCall(name, input, handoffJSONString(callObj["id"]))
				}
			case "tool":
				output := handoffRawText(msg.Content)
				isErr := false
				if code, ok := parseHandoffExitCode(output); ok && code != 0 {
					isErr = true
				}
				parser.attachToolResult(msg.ToolCallID, output, isErr)
			}
		}
	}
	return exportParsedPortable(inst, id, path, "devin-sessions-sqlite", sourceData.Bytes(), parser.items, maxBytes, currentPrompt, includeToolOutput)
}

// --- GitHub Copilot CLI -----------------------------------------------------

func exportCopilotContext(inst *Instance, expectedID string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || inst.Tool != "copilot" {
		return nil, fmt.Errorf("Copilot context export requires a Copilot session")
	}
	id := strings.TrimSpace(expectedID)
	if id == "" {
		id = strings.TrimSpace(inst.CopilotSessionID)
	}
	if err := validateExactSessionID(id); err != nil {
		return nil, fmt.Errorf("invalid Copilot session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	root := getCopilotSessionStateDir()
	path := filepath.Join(root, id, "events.jsonl")
	data, err := readConfinedHandoffArtifact(root, path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w for Copilot session %s", errNoExactContextArtifact, id)
		}
		return nil, fmt.Errorf("read Copilot session events: %w", err)
	}
	parser := newHandoffStreamParser()
	seenCalls := map[string]bool{}
	for index, line := range handoffLines(data) {
		var event map[string]json.RawMessage
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		typ := strings.ToLower(strings.TrimSpace(handoffJSONString(event["type"])))
		dataObj, _ := decodeHandoffObject(event["data"])
		if dataObj == nil {
			dataObj = event
		}
		fallbackID := fmt.Sprintf("copilot-%d", index+1)
		switch typ {
		case "session.start":
			if got := strings.TrimSpace(handoffJSONString(dataObj["sessionId"])); got != "" && got != id {
				return nil, fmt.Errorf("Copilot session identity mismatch: requested %q, event contains %q", id, got)
			}
		case "user.message":
			text := handoffTurnText(dataObj["content"])
			if text == "" {
				text = handoffTurnText(dataObj["message"])
			}
			parser.addTurn(firstNonEmptyString(handoffJSONString(dataObj["messageId"]), fallbackID), "user", text)
		case "assistant.message":
			id := firstNonEmptyString(handoffJSONString(dataObj["messageId"]), fallbackID)
			parser.addTurn(id, "assistant", handoffTurnText(dataObj["content"]))
			rawCalls := firstNonEmptyRaw(dataObj["toolRequests"], dataObj["toolCalls"], dataObj["tool_calls"])
			for _, call := range parseOpenAIToolCalls(rawCalls) {
				if call.ID != "" {
					if seenCalls[call.ID] {
						continue
					}
					seenCalls[call.ID] = true
				}
				parser.addToolCall(call.Name, call.Input, call.ID)
			}
		case "tool.execution_start", "tool.call", "tool.execution":
			callID := firstNonEmptyString(handoffJSONString(dataObj["toolCallId"]), handoffJSONString(dataObj["callId"]), handoffJSONString(dataObj["id"]))
			name := firstNonEmptyString(handoffJSONString(dataObj["toolName"]), handoffJSONString(dataObj["name"]))
			if callID != "" && seenCalls[callID] {
				continue
			}
			if callID != "" {
				seenCalls[callID] = true
			}
			parser.addToolCall(name, firstNonEmptyRaw(dataObj["arguments"], dataObj["input"], dataObj["args"]), callID)
		case "tool.execution_complete", "tool.result", "tool.execution_result":
			callID := firstNonEmptyString(handoffJSONString(dataObj["toolCallId"]), handoffJSONString(dataObj["callId"]), handoffJSONString(dataObj["id"]))
			raw := firstNonEmptyRaw(dataObj["result"], dataObj["output"], dataObj["content"])
			if len(raw) == 0 {
				raw = firstNonEmptyRaw(dataObj["error"])
			}
			failed := string(bytes.TrimSpace(dataObj["success"])) == "false"
			isErr := failed || handoffJSONBool(dataObj["isError"]) || handoffJSONBool(dataObj["error"]) || strings.EqualFold(handoffJSONString(dataObj["status"]), "error")
			parser.attachGenericResult(callID, raw, isErr)
		default:
			if parseGenericMessageRecord(parser, dataObj, fallbackID) {
				continue
			}
		}
	}
	return exportParsedPortable(inst, id, path, "copilot-session-events-jsonl", data, parser.items, maxBytes, currentPrompt, includeToolOutput)
}

// --- Kimi Code --------------------------------------------------------------

func candidateKimiRoots() []string {
	var roots []string
	add := func(root string) {
		root = strings.TrimSpace(root)
		if !filepath.IsAbs(root) {
			return // unset, or relative to a directory only the harness knows
		}
		for _, existing := range roots {
			if filepath.Clean(existing) == filepath.Clean(root) {
				return
			}
		}
		roots = append(roots, root)
	}
	add(GetKimiConfigDir())
	if v := strings.TrimSpace(os.Getenv("KIMI_SHARE_DIR")); v != "" {
		add(ExpandPath(v))
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, ".kimi"))
	}
	return roots
}

func findExactSessionDir(root, id string, markers []string) (string, error) {
	matches, err := globHandoffArtifacts(root, "sessions/*/"+id)
	if err != nil {
		return "", err
	}
	var found []string
	for _, candidate := range matches {
		info, statErr := os.Lstat(candidate)
		if statErr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("refusing non-directory or symlinked session directory: %s", candidate)
		}
		if _, err := confinedHandoffPath(root, candidate); err != nil {
			return "", err
		}
		for _, marker := range markers {
			if _, err := os.Stat(filepath.Join(candidate, marker)); err == nil {
				found = append(found, candidate)
				break
			}
		}
	}
	if len(found) == 0 {
		return "", fmt.Errorf("%w for session %s", errNoExactContextArtifact, id)
	}
	if len(found) > 1 {
		return "", fmt.Errorf("ambiguous exact context artifact for session %s (%d matches)", id, len(found))
	}
	return found[0], nil
}

func exportKimiContext(inst *Instance, expectedID string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || inst.Tool != "kimi" {
		return nil, fmt.Errorf("Kimi context export requires a Kimi session")
	}
	id := strings.TrimSpace(expectedID)
	if id == "" {
		id = strings.TrimSpace(inst.KimiSessionID)
	}
	if _, ok := normalizeKimiSessionID(id); !ok {
		return nil, fmt.Errorf("invalid Kimi session ID %q", id)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	var sessionDir string
	for _, root := range candidateKimiRoots() {
		dir, err := findExactSessionDir(root, id, []string{"context.jsonl", "agents/main/wire.jsonl"})
		if err == nil {
			sessionDir = dir
			break
		}
		if !errors.Is(err, errNoExactContextArtifact) {
			return nil, err
		}
	}
	if sessionDir == "" {
		return nil, fmt.Errorf("%w for Kimi session %s", errNoExactContextArtifact, id)
	}
	contextPath := filepath.Join(sessionDir, "context.jsonl")
	wirePath := filepath.Join(sessionDir, "agents", "main", "wire.jsonl")
	path := contextPath
	data, err := readConfinedHandoffArtifact(sessionDir, contextPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("read Kimi context artifact: %w", err)
		}
		path = wirePath
		data, err = readConfinedHandoffArtifact(sessionDir, wirePath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("%w for Kimi session %s", errNoExactContextArtifact, id)
			}
			return nil, fmt.Errorf("read Kimi wire artifact: %w", err)
		}
	}
	parser := newHandoffStreamParser()
	parser.dedupeUser = true
	if path == contextPath {
		parseGenericJSONL(data, parser)
	} else {
		parseKimiWireJSONL(data, parser)
	}
	return exportParsedPortable(inst, id, path, "kimi-session-jsonl", data, parser.items, maxBytes, currentPrompt, includeToolOutput)
}

func parseKimiWireJSONL(data []byte, parser *handoffStreamParser) {
	for index, line := range handoffLines(data) {
		var obj map[string]json.RawMessage
		if json.Unmarshal(line, &obj) != nil {
			continue
		}
		typ := strings.ToLower(strings.TrimSpace(handoffJSONString(obj["type"])))
		payload, _ := decodeHandoffObject(obj["payload"])
		fallbackID := firstNonEmptyString(handoffJSONString(obj["id"]), fmt.Sprintf("kimi-%d", index+1))
		switch typ {
		case "metadata":
			continue
		case "turn.prompt":
			originRaw := obj["origin"]
			if originRaw == nil && payload != nil {
				originRaw = payload["origin"]
			}
			if origin, ok := decodeHandoffObject(originRaw); ok {
				kind := strings.ToLower(handoffJSONString(origin["kind"]))
				if kind != "" && kind != "user" {
					continue
				}
			}
			text := firstNonEmptyString(handoffJSONString(obj["prompt"]), handoffJSONString(payload["prompt"]), handoffJSONString(payload["text"]))
			if text == "" {
				text = handoffTurnText(obj["prompt"])
			}
			parser.addTurn(fallbackID, "user", text)
		case "context.append_message":
			msg := obj["message"]
			if msg == nil && payload != nil {
				msg = payload["message"]
			}
			if objMsg, ok := decodeHandoffObject(msg); ok {
				parseGenericMessageRecord(parser, objMsg, fallbackID)
			} else if payload != nil {
				parseGenericMessageRecord(parser, payload, fallbackID)
			}
		default:
			if msg, ok := decodeHandoffObject(obj["message"]); ok {
				parseGenericMessageRecord(parser, msg, fallbackID)
				continue
			}
			if payload != nil {
				if msg, ok := decodeHandoffObject(payload["message"]); ok {
					parseGenericMessageRecord(parser, msg, fallbackID)
					continue
				}
				parseGenericMessageRecord(parser, payload, fallbackID)
			}
		}
	}
}

// --- DeepSeek Harness -------------------------------------------------------

func exportDeepSeekContext(inst *Instance, expectedID string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || inst.Tool != "deepseek" {
		return nil, fmt.Errorf("DeepSeek context export requires a DeepSeek session")
	}
	id := strings.TrimSpace(expectedID)
	if id == "" {
		id = strings.TrimSpace(inst.DeepSeekSessionID)
	}
	if id == "" {
		id = strings.TrimSpace(DiscoverDeepSeekSessionID(inst.DeepSeekHomeDirForInstance(), inst.EffectiveWorkingDir()))
	}
	if err := validateExactSessionID(id); err != nil {
		return nil, fmt.Errorf("invalid DeepSeek session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	sessionDir := ""
	home := inst.DeepSeekHomeDirForInstance()
	matches, err := globHandoffArtifacts(home, "sessions/*/"+id)
	if err != nil {
		return nil, fmt.Errorf("locate DeepSeek session: %w", err)
	}
	for _, candidate := range matches {
		info, statErr := os.Lstat(candidate)
		if statErr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Errorf("refusing non-directory or symlinked DeepSeek session directory: %s", candidate)
		}
		if _, err := confinedHandoffPath(home, candidate); err != nil {
			return nil, err
		}
		if sessionDir != "" {
			return nil, fmt.Errorf("ambiguous exact context artifact for DeepSeek session %s", id)
		}
		sessionDir = candidate
	}
	if sessionDir == "" {
		return nil, fmt.Errorf("%w for DeepSeek session %s", errNoExactContextArtifact, id)
	}
	path, version, compressed, err := bestDeepSeekSessionFile(sessionDir)
	if err != nil {
		return nil, err
	}
	_ = version
	raw, err := readHandoffArtifactBounded(path, maxReadableContextArtifactBytes)
	if err != nil {
		return nil, fmt.Errorf("read DeepSeek session artifact: %w", err)
	}
	data := raw
	format := "deepseek-session-jsonl"
	if compressed {
		decoder, err := zstd.NewReader(bytes.NewReader(raw), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, fmt.Errorf("open DeepSeek zstd session: %w", err)
		}
		decoded, readErr := io.ReadAll(io.LimitReader(decoder, maxReadableContextArtifactBytes+1))
		decoder.Close()
		if readErr != nil {
			return nil, fmt.Errorf("decompress DeepSeek session: %w", readErr)
		}
		if int64(len(decoded)) > maxReadableContextArtifactBytes {
			return nil, fmt.Errorf("DeepSeek session exceeds the %d-byte readable projection safety limit", maxReadableContextArtifactBytes)
		}
		data = decoded
		format = "deepseek-session-jsonl-zstd"
	}
	parser := newHandoffStreamParser()
	parseGenericJSONL(data, parser)
	return discloseWorkspaceIdentity(exportParsedPortable(inst, id, path, format, data, parser.items, maxBytes, currentPrompt, includeToolOutput))
}

func bestDeepSeekSessionFile(sessionDir string) (path string, version int, compressed bool, err error) {
	entries, err := os.ReadDir(sessionDir)
	if err != nil {
		return "", 0, false, err
	}
	type candidate struct {
		path       string
		version    int
		compressed bool
	}
	var candidates []candidate
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "session") || !strings.Contains(name, ".jsonl") {
			continue
		}
		comp := strings.HasSuffix(name, ".zstd")
		core := strings.TrimSuffix(name, ".zstd")
		core = strings.TrimSuffix(core, ".jsonl")
		ver := 0
		if strings.HasPrefix(core, "session.v") {
			if n, convErr := strconv.Atoi(strings.TrimPrefix(core, "session.v")); convErr == nil {
				ver = n
			}
		} else if core != "session" {
			continue
		}
		candidatePath := filepath.Join(sessionDir, name)
		if err := validateHandoffArtifactFile(candidatePath); err != nil {
			return "", 0, false, err
		}
		candidates = append(candidates, candidate{path: candidatePath, version: ver, compressed: comp})
	}
	if len(candidates) == 0 {
		return "", 0, false, fmt.Errorf("DeepSeek session directory has no session log: %s", sessionDir)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].version != candidates[j].version {
			return candidates[i].version > candidates[j].version
		}
		if candidates[i].compressed != candidates[j].compressed {
			return candidates[i].compressed
		}
		return candidates[i].path < candidates[j].path
	})
	return candidates[0].path, candidates[0].version, candidates[0].compressed, nil
}

// --- Muse Code --------------------------------------------------------------

func exportMuseContext(inst *Instance, expectedID string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || inst.Tool != "muse" {
		return nil, fmt.Errorf("Muse context export requires a Muse session")
	}
	id := strings.TrimSpace(expectedID)
	if id == "" {
		id = strings.TrimSpace(FindLatestMuseSession(inst.EffectiveWorkingDir(), inst.LastStartedAt))
	}
	if err := validateExactSessionID(id); err != nil {
		return nil, fmt.Errorf("invalid Muse session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	root := GetMuseSessionsRoot()
	matches, err := globHandoffArtifacts(root, "*/*/*/"+id+"/session.jsonl")
	if err != nil {
		return nil, fmt.Errorf("locate Muse session artifact: %w", err)
	}
	var path string
	for _, candidate := range matches {
		if validateHandoffArtifactFile(candidate) != nil {
			continue
		}
		if _, err := confinedHandoffPath(root, candidate); err != nil {
			return nil, err
		}
		if path != "" {
			return nil, fmt.Errorf("ambiguous exact context artifact for Muse session %s", id)
		}
		path = candidate
	}
	if path == "" {
		return nil, fmt.Errorf("%w for Muse session %s", errNoExactContextArtifact, id)
	}
	data, err := readHandoffArtifactBounded(path, maxReadableContextArtifactBytes)
	if err != nil {
		return nil, fmt.Errorf("read Muse session artifact: %w", err)
	}
	parser := newHandoffStreamParser()
	parser.dedupeUser = true
	parseMuseSessionJSONL(data, parser)
	return discloseWorkspaceIdentity(exportParsedPortable(inst, id, path, "muse-session-jsonl", data, parser.items, maxBytes, currentPrompt, includeToolOutput))
}

func parseMuseSessionJSONL(data []byte, parser *handoffStreamParser) {
	for index, line := range handoffLines(data) {
		var frame map[string]json.RawMessage
		if json.Unmarshal(line, &frame) != nil {
			continue
		}
		if _, ok := frame["retained_frame"]; ok {
			var children []struct {
				RecordJSON string `json:"record_json"`
			}
			if json.Unmarshal(frame["children"], &children) == nil {
				for childIndex, child := range children {
					var rec map[string]json.RawMessage
					if json.Unmarshal([]byte(child.RecordJSON), &rec) == nil {
						parseMuseRecord(parser, rec, fmt.Sprintf("muse-%d-%d", index+1, childIndex+1))
					}
				}
			}
			continue
		}
		if _, ok := frame["retained_marker"]; ok {
			continue
		}
		parseMuseRecord(parser, frame, fmt.Sprintf("muse-%d", index+1))
	}
}

func parseMuseRecord(parser *handoffStreamParser, rec map[string]json.RawMessage, fallbackID string) {
	payloadType := handoffJSONString(rec["payload_type"])
	payload, _ := decodeHandoffObject(rec["payload"])
	if payload == nil {
		return
	}
	id := firstNonEmptyString(handoffJSONString(rec["id"]), fallbackID)
	switch payloadType {
	case "runtime.user_intent.accepted":
		if msgs, ok := decodeHandoffArray(payload["model_messages"]); ok {
			for i, msg := range msgs {
				role := strings.ToLower(handoffJSONString(msg["role"]))
				if role == "" || role == "user" {
					text, _, _ := parseHandoffContentParts(msg["content"])
					parser.addTurn(fmt.Sprintf("%s-u%d", id, i), "user", text)
				}
			}
		}
		if blocks, ok := decodeHandoffArray(payload["refill_blocks"]); ok {
			var parts []string
			for _, block := range blocks {
				if kind := strings.ToLower(handoffJSONString(block["kind"])); kind == "text" {
					if text := strings.TrimSpace(handoffJSONString(block["text"])); text != "" {
						parts = append(parts, text)
					}
				}
			}
			if len(parts) > 0 {
				parser.addTurn(id, "user", strings.Join(parts, "\n"))
			}
		}
	case "runtime.session":
		event, _ := decodeHandoffObject(payload["event"])
		if event == nil {
			return
		}
		switch strings.ToLower(handoffJSONString(event["kind"])) {
		case "started":
			parser.addTurn(id, "user", handoffJSONString(event["prompt"]))
		case "assistant_message_committed":
			parser.addTurn(firstNonEmptyString(handoffJSONString(event["message_id"]), id), "assistant", handoffJSONString(event["text"]))
		case "assistant_tool_calls_committed":
			calls, _ := decodeHandoffArray(event["tool_calls"])
			for _, call := range calls {
				name := handoffJSONString(call["name"])
				args := call["args"]
				if len(bytes.TrimSpace(args)) == 0 {
					args = firstNonEmptyRaw(call["arguments"], call["input"])
				}
				// Muse stores args as a JSON string; handoffToolItemFromRaw
				// decodes string-held objects itself.
				parser.addToolCall(name, args, firstNonEmptyString(handoffJSONString(call["id"]), handoffJSONString(call["call_id"])))
			}
		case "tool_result_batch_committed":
			results, _ := decodeHandoffArray(event["results"])
			for _, result := range results {
				callID := firstNonEmptyString(handoffJSONString(result["tool_call_id"]), handoffJSONString(result["call_id"]))
				text := handoffRawText(result["text"])
				isErr := handoffOutputLooksError(text)
				parser.attachToolResult(callID, text, isErr)
			}
		}
	}
}

// soleCrushSessionID returns the one top-level Crush conversation active in the
// project since this session was created. Crush reports no ID to Agent Deck, so
// with several candidates the owner is unknown and none is returned.
func soleCrushSessionID(inst *Instance) string {
	if !inst.TranscriptIsResolvableLocally() || inst.CreatedAt.IsZero() {
		return ""
	}
	db, err := openHandoffSQLite(inst.EffectiveWorkingDir(), filepath.Join(inst.EffectiveWorkingDir(), ".crush", "crush.db"))
	if err != nil {
		return ""
	}
	defer db.Close()
	// Crush has stored both seconds and milliseconds in updated_at.
	rows, err := db.Query(`SELECT id FROM sessions WHERE COALESCE(parent_session_id, '') = ''
		AND (CASE WHEN updated_at > 100000000000 THEN updated_at / 1000 ELSE updated_at END) >= ? LIMIT 2`, inst.CreatedAt.Unix())
	if err != nil {
		return ""
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			return ""
		}
		ids = append(ids, strings.TrimSpace(id))
	}
	if rows.Err() != nil || len(ids) != 1 {
		return ""
	}
	return ids[0]
}

// --- Crush ------------------------------------------------------------------

func exportCrushContext(inst *Instance, expectedID string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || inst.Tool != "crush" {
		return nil, fmt.Errorf("Crush context export requires a Crush session")
	}
	id := strings.TrimSpace(expectedID)
	if id == "" {
		id = strings.TrimSpace(resolveSourceSessionID(inst))
	}
	if err := validateExactSessionID(id); err != nil {
		return nil, fmt.Errorf("invalid Crush session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	workDir := inst.EffectiveWorkingDir()
	path := filepath.Join(workDir, ".crush", "crush.db")
	db, err := openHandoffSQLite(workDir, path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w for Crush session %s", errNoExactContextArtifact, id)
		}
		return nil, fmt.Errorf("open Crush session store: %w", err)
	}
	defer db.Close()
	if err := checkHandoffStoreSize(db, `SELECT octet_length(parts) AS n FROM messages WHERE session_id = ?`, id); err != nil {
		return nil, fmt.Errorf("read Crush messages: %w", err)
	}
	rows, err := db.Query(`SELECT role, parts FROM messages WHERE session_id = ? ORDER BY rowid`, id)
	if err != nil {
		return nil, fmt.Errorf("read Crush messages: %w", err)
	}
	defer rows.Close()
	parser := newHandoffStreamParser()
	var sourceData bytes.Buffer
	index := 0
	for rows.Next() {
		index++
		var role, partsJSON string
		if err := rows.Scan(&role, &partsJSON); err != nil {
			return nil, fmt.Errorf("scan Crush message: %w", err)
		}
		fmt.Fprintf(&sourceData, "%s\x00%s\n", role, partsJSON)
		var parts []map[string]json.RawMessage
		if json.Unmarshal([]byte(partsJSON), &parts) != nil {
			continue
		}
		var textParts []string
		var calls []handoffContentCall
		var results []handoffContentResult
		for _, part := range parts {
			typ := strings.ToLower(strings.TrimSpace(handoffJSONString(part["type"])))
			data, _ := decodeHandoffObject(part["data"])
			if data == nil {
				data = part
			}
			switch typ {
			case "text":
				if text := strings.TrimSpace(handoffJSONString(data["text"])); text != "" {
					textParts = append(textParts, text)
				}
			case "tool_call":
				name := firstNonEmptyString(handoffJSONString(data["name"]), handoffJSONString(data["tool"]))
				calls = append(calls, handoffContentCall{
					ID:    firstNonEmptyString(handoffJSONString(data["id"]), handoffJSONString(data["tool_call_id"])),
					Name:  name,
					Input: firstNonEmptyRaw(data["input"], data["arguments"], data["args"]),
				})
			case "tool_result":
				results = append(results, handoffContentResult{
					CallID: firstNonEmptyString(handoffJSONString(data["tool_call_id"]), handoffJSONString(data["id"]), handoffJSONString(data["call_id"])),
					Output: firstNonEmptyRaw(data["content"], data["output"], data["result"]),
					Error:  handoffJSONBool(data["is_error"]) || handoffJSONBool(data["isError"]),
				})
			}
		}
		role = strings.ToLower(strings.TrimSpace(role))
		if role == "user" || role == "assistant" {
			parser.addTurn(fmt.Sprintf("crush-%d", index), role, strings.Join(textParts, "\n"))
			if role == "assistant" {
				for _, call := range calls {
					parser.addToolCall(call.Name, call.Input, call.ID)
				}
			}
		}
		for _, result := range results {
			parser.attachGenericResult(result.CallID, result.Output, result.Error)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read Crush messages: %w", err)
	}
	return exportParsedPortable(inst, id, path, "crush-sessions-sqlite", sourceData.Bytes(), parser.items, maxBytes, currentPrompt, includeToolOutput)
}

// --- Cursor Agent CLI -------------------------------------------------------

func cursorProjectDataRoots() []string {
	var roots []string
	add := func(root string) {
		root = strings.TrimSpace(root)
		if !filepath.IsAbs(root) {
			return // unset, or relative to a directory only the harness knows
		}
		for _, existing := range roots {
			if filepath.Clean(existing) == filepath.Clean(root) {
				return
			}
		}
		roots = append(roots, root)
	}
	if dataDir := strings.TrimSpace(os.Getenv("CURSOR_DATA_DIR")); dataDir != "" {
		expanded := ExpandPath(dataDir)
		add(filepath.Join(expanded, "projects"))
		add(expanded)
	}
	if dir := GetCursorConfigDir(); dir != "" {
		add(filepath.Join(dir, "projects"))
	}
	return roots
}

func cursorProjectSlug(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	var b strings.Builder
	lastDash := false
	for _, r := range path {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func exportCursorContext(inst *Instance, expectedID string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || inst.Tool != "cursor" {
		return nil, fmt.Errorf("Cursor context export requires a Cursor session")
	}
	id := strings.TrimSpace(expectedID)
	if id == "" {
		id = strings.TrimSpace(resolveSourceSessionID(inst))
	}
	if err := validateExactSessionID(id); err != nil {
		return nil, fmt.Errorf("invalid Cursor session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	var matches []string
	seen := map[string]bool{}
	add := func(root, candidate string) error {
		if seen[candidate] || validateHandoffArtifactFile(candidate) != nil {
			return nil
		}
		seen[candidate] = true
		if _, err := confinedHandoffPath(root, candidate); err != nil {
			return err
		}
		matches = append(matches, candidate)
		return nil
	}
	for _, root := range cursorProjectDataRoots() {
		if slug := cursorProjectSlug(inst.EffectiveWorkingDir()); slug != "" {
			if err := add(root, filepath.Join(root, slug, "agent-transcripts", id, id+".jsonl")); err != nil {
				return nil, err
			}
		}
		for _, pattern := range []string{
			"*/agent-transcripts/" + id + "/" + id + ".jsonl",
			"*/agent-transcripts/" + id + ".jsonl",
		} {
			found, err := globHandoffArtifacts(root, pattern)
			if err != nil {
				return nil, fmt.Errorf("locate Cursor transcript: %w", err)
			}
			for _, candidate := range found {
				if err := add(root, candidate); err != nil {
					return nil, err
				}
			}
		}
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("ambiguous exact context artifact for Cursor session %s", id)
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("%w for Cursor session %s", errNoExactContextArtifact, id)
	}
	path := matches[0]
	data, err := readHandoffArtifactBounded(path, maxReadableContextArtifactBytes)
	if err != nil {
		return nil, fmt.Errorf("read Cursor transcript: %w", err)
	}
	parser := newHandoffStreamParser()
	parseGenericJSONL(data, parser)
	return exportParsedPortable(inst, id, path, "cursor-agent-transcript-jsonl", data, parser.items, maxBytes, currentPrompt, includeToolOutput)
}

// openCodeSQLiteFiles returns the session ID and every OpenCode database in the
// data dir, last written first. Release channels keep their own file
// (opencode-stable.db), so the session may be in any of them.
func openCodeSQLiteFiles(inst *Instance) (paths []string, id string, err error) {
	if inst == nil || CanonicalToolName(inst.Tool) != "opencode" {
		return nil, "", fmt.Errorf("OpenCode context export requires an OpenCode session")
	}
	id = strings.TrimSpace(inst.OpenCodeSessionID)
	if err := validateOpenCodePathID("session ID", id); err != nil {
		return nil, "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, "", err
	}
	storage := openCodeStorageDir(strings.TrimSpace(home))
	if storage == "" {
		return nil, "", fmt.Errorf("OpenCode storage path is unavailable")
	}
	entries, err := os.ReadDir(filepath.Dir(storage))
	if err != nil && !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("list OpenCode session stores: %w", err)
	}
	written := make(map[string]time.Time)
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".db") || (name != "storage.db" && !strings.HasPrefix(name, "opencode")) {
			continue
		}
		path := filepath.Join(filepath.Dir(storage), name)
		// Recent writes may sit in the write-ahead log only.
		for _, file := range []string{path, path + "-wal"} {
			if info, statErr := os.Lstat(file); statErr == nil && info.ModTime().After(written[path]) {
				written[path] = info.ModTime()
			}
		}
		paths = append(paths, path)
	}
	sort.SliceStable(paths, func(a, b int) bool { return written[paths[a]].After(written[paths[b]]) })
	return paths, id, nil
}

func exportOpenCodeSQLiteContext(inst *Instance, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	paths, id, err := openCodeSQLiteFiles(inst)
	if err != nil {
		return nil, err
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	var firstErr error
	for _, path := range paths {
		export, err := exportOpenCodeSQLiteFile(inst, path, id, maxBytes, currentPrompt, includeToolOutput)
		if err == nil {
			return export, nil
		}
		if firstErr == nil && !errors.Is(err, errNoExactContextArtifact) {
			firstErr = err
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, fmt.Errorf("%w for OpenCode session %s", errNoExactContextArtifact, id)
}

func exportOpenCodeSQLiteFile(inst *Instance, path, id string, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	db, err := openHandoffSQLite(filepath.Dir(path), path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	parser := newHandoffStreamParser()
	var sourceData bytes.Buffer
	// v2 schema: session_v2 + session_message (complete JSON message body).
	var exists int
	if err := db.QueryRow(`SELECT 1 FROM session_v2 WHERE id = ?`, id).Scan(&exists); err == nil {
		if err := checkHandoffStoreSize(db, `SELECT octet_length(data) AS n FROM session_message WHERE session_id = ?`, id); err != nil {
			return nil, fmt.Errorf("read OpenCode v2 messages: %w", err)
		}
		rows, err := db.Query(`SELECT id, type, data FROM session_message WHERE session_id = ? ORDER BY seq, time_created, id`, id)
		if err != nil {
			return nil, fmt.Errorf("read OpenCode v2 messages: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var msgID, msgType, raw string
			if err := rows.Scan(&msgID, &msgType, &raw); err != nil {
				return nil, fmt.Errorf("scan OpenCode v2 message: %w", err)
			}
			fmt.Fprintf(&sourceData, "%s\x00%s\x00%s\n", msgID, msgType, raw)
			data, ok := decodeHandoffObject(json.RawMessage(raw))
			if !ok {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(msgType)) {
			case "user":
				text := firstNonEmptyString(handoffJSONString(data["text"]), handoffTurnText(data["content"]))
				if extra, _, _ := parseHandoffContentParts(data["content"]); extra != "" && text == "" {
					text = extra
				}
				parser.addTurn(msgID, "user", text)
			case "assistant":
				var textParts []string
				if content, ok := decodeHandoffArray(data["content"]); ok {
					for _, block := range content {
						typ := strings.ToLower(strings.TrimSpace(handoffJSONString(block["type"])))
						switch typ {
						case "text":
							if text := strings.TrimSpace(handoffJSONString(block["text"])); text != "" {
								textParts = append(textParts, text)
							}
						case "tool":
							name := handoffJSONString(block["name"])
							state, _ := decodeHandoffObject(block["state"])
							if state == nil {
								continue
							}
							item, callID := handoffToolItemFromRaw(name, state["input"], firstNonEmptyString(handoffJSONString(block["id"]), msgID))
							if item == nil {
								continue
							}
							if item.ID == "" {
								item.ID = firstNonEmptyString(handoffJSONString(block["id"]), msgID)
							}
							output := handoffOpenCodePartOutput(state["output"], state["error"])
							if len(state) > 0 {
								if content, ok := state["content"]; ok && handoffRawText(content) != "" {
									output = handoffRawText(content)
								}
							}
							status := strings.ToLower(strings.TrimSpace(handoffJSONString(state["status"])))
							if status == "completed" || status == "success" {
								status = "completed"
							}
							if status == "failed" {
								status = "error"
							}
							if status != "" {
								item.Status = status
							}
							if output != "" || status != "" {
								attachHandoffToolResult(item, output, status == "error")
							}
							parser.items = append(parser.items, *item)
							if callID != "" {
								parser.pending[callID] = len(parser.items) - 1
							} else if item.ID != "" {
								parser.pending[item.ID] = len(parser.items) - 1
							}
						}
					}
				}
				parser.addTurn(msgID, "assistant", strings.Join(textParts, "\n"))
			}
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read OpenCode v2 messages: %w", err)
		}
		return exportParsedPortable(inst, id, path, "opencode-sqlite", sourceData.Bytes(), parser.items, maxBytes, currentPrompt, includeToolOutput)
	}
	// Legacy v1 tables (session/message/part).
	if err := db.QueryRow(`SELECT 1 FROM session WHERE id = ?`, id).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) || strings.Contains(err.Error(), "no such table") {
			return nil, fmt.Errorf("%w for OpenCode session %s", errNoExactContextArtifact, id)
		}
		return nil, fmt.Errorf("read OpenCode session: %w", err)
	}
	if err := checkHandoffStoreSize(db, `SELECT octet_length(data) AS n FROM message WHERE session_id = ?1
		UNION ALL SELECT octet_length(p.data) FROM part p JOIN message m ON p.message_id = m.id WHERE m.session_id = ?1`, id); err != nil {
		return nil, fmt.Errorf("read OpenCode messages: %w", err)
	}
	messageRows, err := db.Query(`SELECT id, data FROM message WHERE session_id = ? ORDER BY time_created, id`, id)
	if err != nil {
		return nil, fmt.Errorf("read OpenCode messages: %w", err)
	}
	type msgRow struct {
		id   string
		data string
	}
	var messages []msgRow
	for messageRows.Next() {
		var id, raw string
		if err := messageRows.Scan(&id, &raw); err != nil {
			messageRows.Close()
			return nil, fmt.Errorf("scan OpenCode message: %w", err)
		}
		messages = append(messages, msgRow{id: id, data: raw})
	}
	if err := messageRows.Err(); err != nil {
		messageRows.Close()
		return nil, fmt.Errorf("read OpenCode messages: %w", err)
	}
	if err := messageRows.Close(); err != nil {
		return nil, err
	}
	for _, message := range messages {
		var msgData map[string]json.RawMessage
		if json.Unmarshal([]byte(message.data), &msgData) != nil {
			continue
		}
		role := strings.ToLower(handoffJSONString(msgData["role"]))
		fmt.Fprintf(&sourceData, "%s\x00%s\n", message.id, message.data)
		partRows, err := db.Query(`SELECT data FROM part WHERE message_id = ? ORDER BY id`, message.id)
		if err != nil {
			return nil, fmt.Errorf("read OpenCode parts: %w", err)
		}
		var textParts []string
		var toolItems []handoffItem
		for partRows.Next() {
			var raw string
			if err := partRows.Scan(&raw); err != nil {
				partRows.Close()
				return nil, fmt.Errorf("scan OpenCode part: %w", err)
			}
			fmt.Fprintf(&sourceData, "%s\n", raw)
			var part openCodeStoragePart
			if json.Unmarshal([]byte(raw), &part) != nil {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(part.Type)) {
			case "text":
				if text := strings.TrimSpace(part.Text); text != "" {
					textParts = append(textParts, text)
				}
			case "tool":
				var state openCodePartState
				_ = json.Unmarshal(part.State, &state)
				item, callID := handoffToolItemFromRaw(part.Tool, state.Input, firstNonEmptyString(part.CallID, part.ID))
				if item == nil {
					continue
				}
				if item.ID == "" {
					item.ID = part.ID
				}
				output := handoffOpenCodePartOutput(state.Output, state.Error)
				status := strings.ToLower(strings.TrimSpace(state.Status))
				if status == "completed" || status == "success" {
					status = "completed"
				}
				if status == "failed" {
					status = "error"
				}
				if status != "" {
					item.Status = status
				}
				if output != "" || status != "" {
					attachHandoffToolResult(item, output, status == "error")
				}
				if callID != "" {
					item.ID = callID
				}
				toolItems = append(toolItems, *item)
			}
		}
		if err := partRows.Err(); err != nil {
			partRows.Close()
			return nil, fmt.Errorf("read OpenCode parts: %w", err)
		}
		if err := partRows.Close(); err != nil {
			return nil, err
		}
		if role == "user" || role == "assistant" {
			parser.addTurn(message.id, role, strings.Join(textParts, "\n"))
			if role == "assistant" {
				parser.items = append(parser.items, toolItems...)
			}
		}
	}
	return exportParsedPortable(inst, id, path, "opencode-sqlite", sourceData.Bytes(), parser.items, maxBytes, currentPrompt, includeToolOutput)
}
