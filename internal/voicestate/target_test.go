package voicestate

import "testing"

func TestState_MatchesTarget(t *testing.T) {
	liveLocal := &State{
		On:     true,
		Phase:  "listening",
		Target: Target{SessionID: "s1", Title: "alpha"},
	}
	liveLocalWork := &State{
		On:     true,
		Phase:  "speaking",
		Target: Target{SessionID: "s1", Title: "alpha", Profile: "work"},
	}
	liveRemote := &State{
		On:     true,
		Phase:  "listening",
		Target: Target{SessionID: "r1", Title: "gamma", Remote: "box-sam"},
	}

	cases := []struct {
		name           string
		state          *State
		id             string
		profile        string
		remote         string
		defaultProfile string
		want           bool
	}{
		{"nil state", nil, "s1", "default", "", "default", false},
		{"off state", &State{On: false, Phase: "listening", Target: Target{SessionID: "s1"}}, "s1", "default", "", "default", false},
		{"phase off", &State{On: true, Phase: "off", Target: Target{SessionID: "s1"}}, "s1", "default", "", "default", false},
		{"empty target session id", &State{On: true, Phase: "listening", Target: Target{Title: "alpha"}}, "s1", "default", "", "default", false},
		{"empty row id", liveLocal, "", "default", "", "default", false},
		{"local match empty profile", liveLocal, "s1", "default", "", "default", true},
		{"local match other profile when target profile empty", liveLocal, "s1", "work", "", "default", true},
		{"local id mismatch", liveLocal, "s2", "default", "", "default", false},
		{"local profile match", liveLocalWork, "s1", "work", "", "default", true},
		{"local profile mismatch", liveLocalWork, "s1", "default", "", "default", false},
		{"local default profile fallback", &State{On: true, Phase: "listening", Target: Target{SessionID: "s1", Profile: "default"}}, "s1", "", "", "default", true},
		{"local target does not match remote row", liveLocal, "s1", "default", "box-sam", "default", false},
		{"remote target does not match local row", liveRemote, "r1", "default", "", "default", false},
		{"remote match exact", liveRemote, "r1", "default", "box-sam", "default", true},
		{"remote match case-insensitive", liveRemote, "r1", "default", "Box-Sam", "default", true},
		{"remote match trimmed whitespace", liveRemote, "r1", "default", "  BOX-SAM  ", "default", true},
		{"remote mismatch", liveRemote, "r1", "default", "agentbox", "default", false},
		{"remote id mismatch", liveRemote, "r2", "default", "box-sam", "default", false},
		{"resting still matches target", &State{On: true, Phase: "resting", Target: Target{SessionID: "s1"}}, "s1", "default", "", "default", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.state.MatchesTarget(tc.id, tc.profile, tc.remote, tc.defaultProfile); got != tc.want {
				t.Errorf("MatchesTarget(%q, %q, %q, %q) = %v, want %v", tc.id, tc.profile, tc.remote, tc.defaultProfile, got, tc.want)
			}
		})
	}
}
