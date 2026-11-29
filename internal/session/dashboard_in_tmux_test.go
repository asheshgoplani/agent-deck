package session

import "testing"

// #3253: hosting the dashboard in tmux is opt-in; off by default.
func TestInstanceSettingsDashboardInTmux(t *testing.T) {
	var s InstanceSettings
	if s.GetDashboardInTmux() {
		t.Fatal("dashboard_in_tmux must default to false")
	}
	on := true
	s.DashboardInTmux = &on
	if !s.GetDashboardInTmux() {
		t.Fatal("explicit true not honoured")
	}
}
