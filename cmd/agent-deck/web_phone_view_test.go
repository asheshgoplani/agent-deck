package main

import "testing"

func TestParseWebPhoneViewFlag(t *testing.T) {
	for _, tc := range []struct {
		args      []string
		value     bool
		overrides bool
	}{
		{nil, false, false},
		{[]string{"--phone-view"}, true, true},
		{[]string{"--phone-view=false"}, false, true},
	} {
		options, err := parseWebCommandOptions(tc.args)
		if err != nil {
			t.Fatalf("parse %v: %v", tc.args, err)
		}
		if options.phoneView != tc.value || options.phoneViewSet != tc.overrides {
			t.Errorf("parse %v: phoneView=%v set=%v, want %v %v", tc.args, options.phoneView, options.phoneViewSet, tc.value, tc.overrides)
		}
		if tc.overrides && resolvePhoneView(options) != tc.value {
			t.Errorf("resolvePhoneView(%v) = %v, want the flag value %v", tc.args, !tc.value, tc.value)
		}
	}
}
