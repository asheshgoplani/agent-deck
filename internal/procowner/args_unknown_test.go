package procowner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A row whose argv could not be read might be the host-wide OpenCode service.
// Treating "argv unknown" as "not a service" and reaping the member would
// signal something other sessions depend on, so the member must be left alone
// and reported as unknown.
func TestReap_UnknownAncestryIsNeverSignalled(t *testing.T) {
	p := newFakeProber()
	leader := p.add(500, 1, "500", 0)
	member := p.add(501, 500, "501", 0)
	p.setArgsUnknown(501)
	// If it could be read it would be the shared service. The point is that an
	// unreadable row must not be assumed harmless either.
	p.setArgs(501, "opencode", "serve", "--service")

	receipt := liveReceipt("i", memberOf(leader, RoleLeader), memberOf(member, RoleDescendant))
	// Let the leader be already gone so this test isolates the unknown member;
	// otherwise a live leader legitimately keeps the verdict Owned.
	p.remove(leader.PID)

	sig := newRecordingSignaler()
	report := Reap(p, sig, receipt, fastReapOptions())

	assert.Equal(t, 0, sig.sentTo(501), "an unreadable argv must never lead to a signal")

	var outcome *ReapOutcome
	for idx := range report.Outcomes {
		if report.Outcomes[idx].Member.PID == 501 {
			outcome = &report.Outcomes[idx]
		}
	}
	require.NotNil(t, outcome)
	assert.Equal(t, OutcomeNotSignalled, outcome.Outcome)
	assert.Contains(t, outcome.Detail, "could not be read")
	assert.Equal(t, VerdictUnknown, report.Verdict, "a kept receipt is the point: it stays visible")
}

// The read-only sibling must agree: an ancestry through an unknown row is
// unknown, never owned, so a restart is refused rather than duplicating it.
func TestVerify_UnknownAncestryIsUnknownNotOwned(t *testing.T) {
	p := newFakeProber()
	leader := p.add(500, 1, "500", 0)
	member := p.add(501, 500, "501", 0)
	p.setArgsUnknown(501)

	report := Verify(p, liveReceipt("i", memberOf(leader, RoleLeader), memberOf(member, RoleDescendant)))

	var memberStatus *MemberStatus
	for idx := range report.Members {
		if report.Members[idx].Member.PID == 501 {
			memberStatus = &report.Members[idx]
		}
	}
	require.NotNil(t, memberStatus)
	assert.Equal(t, StateUnknown, memberStatus.State)
	assert.Equal(t, VerdictUnknown, report.Verdict)
}
