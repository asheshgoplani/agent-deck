package main

import (
	"flag"
	"io"
	"slices"
	"strings"
	"testing"
)

// Regression for #415: `agent-deck remote add <name> <host> --profile X`
// saved the remote with an empty profile. The global -p/--profile extractor
// swallowed the subcommand's --profile, and reorderRemoteArgs did not know the
// single-dash -profile spelling, so its value became a stray positional.
//
// Each row runs the real argv pipeline: main's extractProfileFlag, then
// reorderRemoteArgs and flag parsing with the flags `remote add` declares.
func TestRegression_Issue415_RemoteAddProfileReachesSubcommand(t *testing.T) {
	cases := []struct {
		name          string
		argv          string
		wantGlobal    string
		wantRemote    string
		wantAgentPath string
	}{
		{name: "issue415 trailing --profile", argv: "remote add mac-studio chuck@localhost --profile gh", wantRemote: "gh"},
		{name: "issue415 trailing -profile", argv: "remote add mac-studio chuck@localhost -profile gh", wantRemote: "gh"},
		{name: "issue415 trailing --profile=", argv: "remote add mac-studio chuck@localhost --profile=gh", wantRemote: "gh"},
		{name: "issue415 trailing -profile=", argv: "remote add mac-studio chuck@localhost -profile=gh", wantRemote: "gh"},
		{name: "issue415 leading --profile", argv: "remote add --profile gh mac-studio chuck@localhost", wantRemote: "gh"},
		{name: "issue415 leading -profile", argv: "remote add -profile gh mac-studio chuck@localhost", wantRemote: "gh"},
		{name: "issue415 global -p and remote --profile", argv: "-p work remote add mac-studio chuck@localhost --profile dev", wantGlobal: "work", wantRemote: "dev"},
		{name: "issue415 global --profile= and remote -profile", argv: "--profile=work remote add mac-studio chuck@localhost -profile dev", wantGlobal: "work", wantRemote: "dev"},
		{
			name:          "issue415 -profile with -agent-deck-path",
			argv:          "remote add mac-studio chuck@localhost -agent-deck-path /opt/ad -profile dev",
			wantRemote:    "dev",
			wantAgentPath: "/opt/ad",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			global, rest := extractProfileFlag(strings.Fields(tc.argv))
			if global != tc.wantGlobal {
				t.Errorf("global profile = %q, want %q (the subcommand's --profile must not be taken as global)", global, tc.wantGlobal)
			}
			if len(rest) < 2 || rest[0] != "remote" || rest[1] != "add" {
				t.Fatalf("args after global extraction = %v, want them to start with remote add", rest)
			}

			// The flags handleRemoteAdd declares.
			fs := flag.NewFlagSet("remote add", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			agentDeckPath := fs.String("agent-deck-path", "", "")
			remoteProfile := fs.String("profile", "", "")
			if err := fs.Parse(reorderRemoteArgs(fs, rest[2:])); err != nil {
				t.Fatalf("parse remote add args %v: %v", rest[2:], err)
			}

			if *remoteProfile != tc.wantRemote {
				t.Errorf("remote profile = %q, want %q", *remoteProfile, tc.wantRemote)
			}
			if *agentDeckPath != tc.wantAgentPath {
				t.Errorf("agent-deck-path = %q, want %q", *agentDeckPath, tc.wantAgentPath)
			}
			if want := []string{"mac-studio", "chuck@localhost"}; !slices.Equal(fs.Args(), want) {
				t.Errorf("positional args = %v, want %v", fs.Args(), want)
			}
		})
	}
}
