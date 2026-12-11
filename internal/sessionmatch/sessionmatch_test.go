package sessionmatch

import (
	"math"
	"reflect"
	"testing"
)

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestTokens_PinnedBehaviour(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"only stop words", "the session a to my one please", nil},
		{"punctuation as spaces", "api-server_v2/prod.east", []string{"api", "server", "v2", "prod", "east"}},
		{"drops stop words keeps content", "please open the api session", []string{"open", "api"}},
		{"ascii lowercased", "Voice Test 0955", []string{"voice", "test", "0955"}},
		{"devanagari preserved", "कल voice 12", []string{"कल", "voice", "12"}},
		{"strips emoji decoration", "🎙 api-server", []string{"api", "server"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Tokens(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Tokens(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

func TestLevenshtein_PinnedBehaviour(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"abc", "", 3},
		{"", "abc", 3},
		{"claude", "cloud", 2},
		{"servr", "server", 1},
		{"कल", "कल", 0},
		{"कल", "कब", 1},
	}
	for _, tc := range tests {
		if got := Levenshtein(tc.a, tc.b); got != tc.want {
			t.Errorf("Levenshtein(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSimilar_PinnedBehaviour(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"api", "apx", false},       // len < 4
		{"servr", "server", true},   // distance 1 <= max(1, 5/4)
		{"server", "servxx", false}, // distance 2 > max(1, 6/4)
		{"conductr", "conductor", true},
		{"ab", "abcdef", false}, // length diff > 2
	}
	for _, tc := range tests {
		if got := Similar(tc.a, tc.b); got != tc.want {
			t.Errorf("Similar(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestTitleScore_PinnedBehaviour(t *testing.T) {
	tests := []struct {
		name  string
		query string
		title string
		want  float64
	}{
		{"empty query", "", "voice", 0},
		{"empty title", "voice", "", 0},
		{"stop words only", "the session", "api", 0},
		{"exact after punctuation", "api server", "api-server", 1},
		{"exact after stop words", "the api session", "api", 1},
		{"containment query in title", "voice", "voice test", 0.9},
		{"containment title in query", "voice test extra", "voice test", 0.9},
		{"typo via similar", "api servr", "api-server", 0.85},
		{"reordered words", "agent deck conductor", "conductor-agent-deck", 0.85},
		{"prefix match 4+ runes", "cond", "conductor", 0.9},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := TitleScore(tc.query, tc.title)
			if !almostEqual(got, tc.want) {
				t.Fatalf("TitleScore(%q, %q) = %v, want %v", tc.query, tc.title, got, tc.want)
			}
		})
	}
}

func TestTargetScore_PinnedBehaviour(t *testing.T) {
	api := Target{ID: "1", Title: "api-server", Group: "work/backend", Status: "running"}
	voice955 := Target{ID: "2", Title: "Voice Test 0955", Group: "lab", Status: "idle"}
	voice956 := Target{ID: "3", Title: "voice test 0956", Group: "lab", Status: "waiting"}

	tests := []struct {
		name   string
		query  string
		target Target
		want   float64
	}{
		{"exact title", "api server", api, 1},
		{"group words included", "backend api", api, 0.9},
		{"number matches exact word", "voice 0956", voice956, 0.85 * (2.0 / 3.0)},
		{"near number rejected", "voice 0957", voice956, 0},
		{"different number rejected", "voice 0956", voice955, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := TargetScore(tc.query, tc.target)
			if !almostEqual(got, tc.want) {
				t.Fatalf("TargetScore(%q, %+v) = %v, want %v", tc.query, tc.target, got, tc.want)
			}
		})
	}
}

// TestTitleScore_FoldsLikeEqualFold pins the Unicode case-folding agreement
// of EqualFoldMatcher for `agent-deck switch`: long-s ("ſ") folds with "s"
// like strings.EqualFold, while dotted capital "İ" stays apart from "i".
func TestTitleScore_FoldsLikeEqualFold(t *testing.T) {
	if got := EqualFoldMatcher.TitleScore("sync", "ſync"); !almostEqual(got, 1) {
		t.Errorf("EqualFoldMatcher.TitleScore(%q, %q) = %v, want 1", "sync", "ſync", got)
	}
	if got := EqualFoldMatcher.TitleScore("SYNC", "sync"); !almostEqual(got, 1) {
		t.Errorf("EqualFoldMatcher.TitleScore(%q, %q) = %v, want 1", "SYNC", "sync", got)
	}
	if got := EqualFoldMatcher.TitleScore("i", "İ"); almostEqual(got, 1) {
		t.Errorf("EqualFoldMatcher.TitleScore(%q, %q) = 1, want < 1 (EqualFold keeps them apart)", "i", "İ")
	}
}

// TestDefaultTokens_PreservesToLowerForVoiceDesk guards that default package
// Tokens/TargetScore keep strings.ToLower semantics (e.g. U+0130 İ -> "i")
// so internal/voicedesk resolution does not drift when switch uses Fold.
func TestDefaultTokens_PreservesToLowerForVoiceDesk(t *testing.T) {
	if got := Tokens("İstanbul"); !reflect.DeepEqual(got, []string{"istanbul"}) {
		t.Errorf("Tokens(%q) = %#v, want [istanbul]", "İstanbul", got)
	}
	t1 := Target{ID: "s1", Title: "İstanbul deploy", Group: "türkiye", Status: "running"}
	if got := TargetScore("ISTANBUL", t1); !almostEqual(got, 0.9) {
		t.Errorf("TargetScore(%q, %+v) = %v, want 0.9", "ISTANBUL", t1, got)
	}
}
