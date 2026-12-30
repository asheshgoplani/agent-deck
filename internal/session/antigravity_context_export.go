package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// agy's native log contains private reasoning and tool results. Both export
// paths carry only readable turns, with the full log identified by its hash.
func exportAntigravityContext(inst *Instance, sessionID string, maxBytes int, portable bool) (*ContextExport, error) {
	transcript, err := inst.openAntigravityTranscript(sessionID)
	if err != nil {
		return nil, err
	}
	defer transcript.Close()
	before, err := transcript.Stat()
	if err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		maxBytes = DefaultHandoffMaxChars
	}

	type turn struct {
		index int
		text  string
	}
	var turns []turn
	var retained int
	var discarded bool
	sourceHash := sha256.New()
	reader := io.TeeReader(io.LimitReader(transcript, before.Size()), sourceHash)
	shortened, err := scanAntigravitySteps(reader, before.Size(), func(s antigravityStep) error {
		var text string
		switch {
		case s.Type == "USER_INPUT" && s.Source == "USER_EXPLICIT" && s.Status == "DONE":
			request, err := antigravityUserRequest(s.Content)
			if err != nil {
				return fmt.Errorf("Antigravity step %d: %w", s.Index, err)
			}
			if request == "" {
				return nil
			}
			text = "User: " + request
		case s.isAnswer():
			text = "Assistant: " + strings.TrimSpace(s.Content)
		default:
			return nil
		}
		if portable {
			// Scrub the complete value before a budget cut can remove its key.
			text = neutralizeHandoffLines(redactHandoffConversation(text))
		}

		// Keep the newest steps by index, even when a late line belongs
		// earlier in the conversation. Discard a whole turn only when
		// the remaining suffix alone fills the byte budget.
		pos := sort.Search(len(turns), func(j int) bool { return turns[j].index >= s.Index })
		if len(turns) != 0 {
			retained += 2
		}
		turns = slices.Insert(turns, pos, turn{index: s.Index, text: text})
		retained += len(text)
		for len(turns) > 1 && retained-len(turns[0].text)-2 >= maxBytes {
			retained -= len(turns[0].text) + 2
			turns[0] = turn{}
			turns = turns[1:]
			discarded = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	after, err := transcript.Stat()
	if err != nil {
		return nil, err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return nil, fmt.Errorf("Antigravity transcript changed during export")
	}
	if len(turns) == 0 {
		return nil, fmt.Errorf("Antigravity transcript has no readable conversation text")
	}

	var projection bytes.Buffer
	for j, t := range turns {
		if j > 0 {
			projection.WriteString("\n\n")
		}
		projection.WriteString(t.text)
	}
	payload := projection.Bytes()
	if len(payload) > maxBytes {
		payload = payload[len(payload)-maxBytes:]
		for len(payload) > 0 && !utf8.RuneStart(payload[0]) {
			payload = payload[1:]
		}
		discarded = true
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		return nil, fmt.Errorf("Antigravity context budget leaves no readable text")
	}
	payload = bytes.Clone(payload)
	payloadHash := sha256.Sum256(payload)
	losses := []string{"Antigravity export contains user requests and completed answers only"}
	if shortened {
		losses = append(losses, "source contains shortened fields or an unfinished final record")
	}
	if discarded {
		losses = append(losses, fmt.Sprintf("readable context truncated to fit %d bytes", maxBytes))
	}
	return &ContextExport{
		Manifest: ContextManifest{
			Version: 1,
			Source: ContextSourceIdentity{
				InstanceID: inst.ID, Tool: inst.Tool, SessionID: transcript.id,
				Account: inst.Account, ProjectPath: inst.ProjectPath,
				WorkingDir: inst.EffectiveWorkingDir(), Title: inst.Title, GroupPath: inst.GroupPath,
			},
			Artifact: ContextArtifact{
				Path: transcript.path, Format: "antigravity-jsonl",
				SourceBytes: before.Size(), SourceSHA256: hex.EncodeToString(sourceHash.Sum(nil)),
				PayloadBytes: len(payload), PayloadSHA256: hex.EncodeToString(payloadHash[:]),
				Truncated: shortened || discarded,
			},
			Continuity: "transferred", LossDisclosure: losses,
		},
		Payload: payload, portable: portable,
	}, nil
}
