package main

import (
	"math"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/sessionmatch"
)

// switchTarget is one session `agent-deck switch` can go to.
type switchTarget = sessionmatch.Target

// switchCandidate is one choice of an ambiguous switch.
type switchCandidate struct {
	ID     string  `json:"id"`
	Title  string  `json:"title"`
	Group  string  `json:"group"`
	Status string  `json:"status"`
	Score  float64 `json:"score"`
}

const (
	switchMatchOne       = "match"
	switchMatchAmbiguous = "ambiguous"
	switchMatchNone      = "none"

	// The voice daemon's strict matchSession values (claude-code-voice
	// daemon/src/session-router.ts): a fuzzy score below the threshold is no
	// match, and the best one must lead the next by sessionmatch.FuzzyGap.
	switchFuzzyThreshold = 0.55
	switchMaxCandidates  = 5
)

type switchMatchResult struct {
	Kind       string
	Target     switchTarget
	Candidates []switchCandidate
}

// switchTargets keeps the sessions a switch may go to: archived ones are left out.
func switchTargets(instances []*session.InstanceData) []switchTarget {
	out := make([]switchTarget, 0, len(instances))
	for _, inst := range instances {
		if inst == nil || !inst.ArchivedAt.IsZero() {
			continue
		}
		out = append(out, switchTarget{ID: inst.ID, Title: inst.Title, Group: inst.GroupPath, Path: inst.ProjectPath, Status: string(inst.Status)})
	}
	return out
}

// withLiveSwitchStatus replaces each target's stored status with its live
// one (the status list shows), so the candidates and the live-session bonus
// agree with list. A target missing from live keeps its stored status.
func withLiveSwitchStatus(targets []switchTarget, live map[string]string) []switchTarget {
	for i := range targets {
		if st, ok := live[targets[i].ID]; ok && st != "" {
			targets[i].Status = st
		}
	}
	return targets
}

// matchSwitchTarget resolves a query by the rule every command shares
// (matchSessionRef: exact id, exact title, unique id prefix, title ignoring
// case and leading decoration), then, as an extra of switch only, by the
// voice daemon's strict fuzzy score over the title, with the group path as
// extra words. It never guesses: two equally good sessions are ambiguous.
// The order is the one of the session verbs, so a name goes to the same
// session on both. One extra tie: a switch query is often a spoken name,
// which has no letter case and no marker, so a title that matched in its
// stored spelling while another title differs from it only in case or in
// leading decoration ("api-server" and "API-Server", "gamma" and "🎙 gamma")
// is ambiguous here, where a typed `session show api-server` takes the
// stored spelling.
func matchSwitchTarget(query string, targets []switchTarget) switchMatchResult {
	q := strings.TrimSpace(query)
	if q == "" {
		return switchMatchResult{Kind: switchMatchNone}
	}
	index, tied, tiedOn := matchSessionRef(q, len(targets),
		func(i int) string { return targets[i].ID },
		func(i int) string { return strings.TrimSpace(targets[i].Title) })
	if index >= 0 && targets[index].ID != q && strings.TrimSpace(targets[index].Title) == q {
		var sameName []switchTarget
		for _, t := range targets {
			if sameSessionTitle(t.Title, q) {
				sameName = append(sameName, t)
			}
		}
		if len(sameName) > 1 {
			return ambiguousSwitch(sameName, 1)
		}
	}
	if index >= 0 {
		return switchMatchResult{Kind: switchMatchOne, Target: targets[index]}
	}
	tiedTargets := make([]switchTarget, 0, len(tied))
	for _, i := range tied {
		tiedTargets = append(tiedTargets, targets[i])
	}
	if tiedOn == sessionRefTiedTitle {
		return ambiguousSwitch(tiedTargets, 1)
	}
	if r := fuzzySwitchMatch(q, targets); r.Kind != switchMatchNone || tiedOn != sessionRefTiedID {
		return r
	}
	return ambiguousSwitch(tiedTargets, 1)
}

func ambiguousSwitch(targets []switchTarget, score float64) switchMatchResult {
	r := switchMatchResult{Kind: switchMatchAmbiguous}
	for i, t := range targets {
		if i == switchMaxCandidates {
			break
		}
		r.Candidates = append(r.Candidates, switchCandidate{ID: t.ID, Title: t.Title, Group: t.Group, Status: t.Status, Score: score})
	}
	return r
}

type scoredSwitchTarget struct {
	t           switchTarget
	base, score float64
}

func fuzzySwitchMatch(query string, targets []switchTarget) switchMatchResult {
	var scored []scoredSwitchTarget
	for _, t := range targets {
		base := sessionmatch.EqualFoldMatcher.TargetScore(query, t)
		score := base
		if t.Status == string(session.StatusRunning) || t.Status == string(session.StatusWaiting) {
			score += sessionmatch.ActiveBonus // live sessions win ties, idle ones still match
		}
		if score >= switchFuzzyThreshold {
			scored = append(scored, scoredSwitchTarget{t: t, base: base, score: score})
		}
	}
	if len(scored) == 0 {
		return switchMatchResult{Kind: switchMatchNone}
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].score > scored[j].score })
	top := scored[0]
	if len(scored) == 1 || top.score-scored[1].score >= sessionmatch.FuzzyGap-1e-9 || (top.base == 1 && scored[1].base < 1) {
		return switchMatchResult{Kind: switchMatchOne, Target: top.t}
	}
	// Unlike the voice daemon, two sessions whose names read the same are
	// not settled by status: the caller is asked which one.
	r := switchMatchResult{Kind: switchMatchAmbiguous}
	for i, s := range scored {
		if i == switchMaxCandidates {
			break
		}
		r.Candidates = append(r.Candidates, switchCandidate{ID: s.t.ID, Title: s.t.Title, Group: s.t.Group, Status: s.t.Status, Score: math.Round(s.score*100) / 100})
	}
	return r
}
