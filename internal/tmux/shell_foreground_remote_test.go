package tmux

import (
	"slices"
	"strings"
	"testing"
)

// Only the program that runs in the container or on the host counts, never
// the name of the container, pod, host or user.
func TestHostsAgent_NamesAreNotPrograms(t *testing.T) {
	isAgent := func(args []string) bool { return RunsAgent("claude", []string{"router"}, args) }
	for _, tc := range []struct {
		line string
		want bool
	}{
		// The agent runs there.
		{"docker exec -it web claude", true}, {"docker exec -it web claude --resume x", true}, {"docker exec -it claude claude", true},
		{"docker exec -i -t -e A=b -u me -w /x web claude", true}, {"docker exec -itu me web claude", true}, {"docker exec -it web router", true},
		{"docker exec --interactive --tty --env=A=b --user me web claude", true}, {"docker exec -it -- web claude", true},
		{"docker --context x container exec -it web claude", true}, {"docker -H tcp://x exec -it web claude", true},
		{"docker exec -it web node /usr/lib/claude-code/cli.js", true}, {"docker exec -it web sh -c claude", true}, {"docker exec -it web bash -lc claude", true},
		{"docker run --rm -it -v /a:/b --name web node:22 claude", true}, {"docker run -it --entrypoint claude node:22 --resume x", true},
		{"podman exec -it web claude", true}, {"nerdctl exec -it web claude", true},
		{"kubectl exec -it web -- claude", true}, {"kubectl -n ns exec -it web -c main -- claude --resume x", true},
		{"ssh -t box claude", true}, {"ssh box -t claude", true}, {"ssh -p 22 -o A=b -t -- box claude", true}, {"ssh -tt -l me box claude --resume x", true},
		// Something else runs there.
		{"docker exec -it claude bash", false}, {"docker exec -it claude sh -c bash", false}, {"docker exec -it web bash", false},
		{"docker exec -it -e X=claude web bash", false}, {"docker exec -it -e claude web bash", false}, {"docker exec -it -u claude web bash", false},
		{"docker exec -itu claude web bash", false}, {"docker exec -uclaude -it web bash", false}, {"docker exec -it -w /claude web bash", false},
		{"docker exec -it --user claude web bash", false}, {"docker exec -it --env claude claude bash", false}, {"docker exec -it web bash claude", false},
		{"docker run -it --name claude ubuntu bash", false}, {"docker run -it --name claude --hostname claude ubuntu", false},
		{"docker run -it -v claude:/claude -u claude -h claude ubuntu bash", false}, {"docker run -it --entrypoint bash ubuntu claude", false},
		{"docker --context claude exec -it web bash", false}, {"podman exec -it claude bash", false}, {"nerdctl exec -it claude bash", false},
		{"kubectl exec -it claude -- bash", false}, {"kubectl exec -it web -c claude -- bash", false}, {"kubectl -n claude exec -it web -- bash", false},
		{"ssh claude", false}, {"ssh claude bash", false}, {"ssh -l claude box bash", false}, {"ssh -lclaude box", false}, {"ssh -J claude box bash", false},
		{"ssh -t claude bash -l", false},
		// It cannot be told, so it is no agent.
		{"docker run -it claude", false}, {"docker attach claude", false}, {"docker start -ai claude", false}, {"docker logs -f claude", false},
		{"docker exec -it --new-option web claude", false}, {"docker exec -itZ web claude", false}, {"docker --new-option x exec -it web claude", false},
		{"docker compose exec web claude", false}, {"kubectl exec -it web claude", false}, {"kubectl attach -it web -- claude", false},
		{"ssh -Z box claude", false}, {"ssh box claude ; bash", false}, {"ssh box claude && bash", false}, {"docker", false}, {"docker exec", false},
		{"docker exec -it", false}, {"docker exec -u", false}, {"ssh", false}, {"ssh -p", false}, {"kubectl exec web --", false},
	} {
		// No such process: only the command line can say it.
		if got := hostsAgent(foregroundProcess{pid: -1, args: strings.Fields(tc.line)}, isAgent); got != tc.want {
			t.Errorf("%s: agent = %v, want %v", tc.line, got, tc.want)
		}
	}
	for _, args := range [][]string{
		{"docker", "exec", "-it", "web", "sh", "-c", "claude; bash"},
		{"docker", "exec", "-it", "web", "sh", "-c", "bash", "claude"},
		{"docker", "run", "-it", "--entrypoint", "", "claude", "bash"},
		{"ssh", "box", "bash; claude"},
		{"ssh", "box", "bash", "-c", "claude;bash"},
	} {
		if hostsAgent(foregroundProcess{pid: -1, args: slices.Clone(args)}, isAgent) {
			t.Errorf("%q: read as the agent", args)
		}
	}
}
