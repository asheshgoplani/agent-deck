package session

import (
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/docker"
)

// The host's AGENT_DECK_HOME never reaches a sandbox container while it is
// active: inside the container it would name a path that does not exist
// there (or another layout), while hook status reaches the host through the
// instance-scoped hooks mount. Neither the exec-time name list nor the
// static environment_values map may carry it. Without the override both
// forward what the user configured, as before.
func TestSandboxEnv_ExcludesAgentDeckHomeUnderOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv(agentpaths.HomeEnv, home)
	t.Setenv("MY_KEY", "v")

	env := collectDockerEnvVars([]string{agentpaths.HomeEnv, "MY_KEY"})
	if _, ok := env[agentpaths.HomeEnv]; ok {
		t.Errorf("exec env forwards %s=%q", agentpaths.HomeEnv, env[agentpaths.HomeEnv])
	}
	if env["MY_KEY"] != "v" {
		t.Errorf("other configured names dropped: %v", env)
	}
	cfg := &UserConfig{}
	cfg.Docker.Environment = []string{agentpaths.HomeEnv}
	if cmd := buildExecCommand(docker.NewContainer("c", "img"), cfg, "true"); strings.Contains(cmd, agentpaths.HomeEnv) {
		t.Errorf("docker exec command carries %s:\n%s", agentpaths.HomeEnv, cmd)
	}

	static := sandboxStaticEnv(map[string]string{agentpaths.HomeEnv: "/somewhere", "K": "1"})
	if _, ok := static[agentpaths.HomeEnv]; ok {
		t.Errorf("static env forwards %s", agentpaths.HomeEnv)
	}
	if static["K"] != "1" {
		t.Errorf("other static values dropped: %v", static)
	}
}

func TestSandboxEnv_UnsetHomeUnchanged(t *testing.T) {
	t.Setenv(agentpaths.HomeEnv, "")
	_ = os.Unsetenv(agentpaths.HomeEnv)
	t.Setenv("MY_KEY", "v")
	env := collectDockerEnvVars([]string{"MY_KEY"})
	if env["MY_KEY"] != "v" {
		t.Errorf("configured name dropped: %v", env)
	}
	in := map[string]string{agentpaths.HomeEnv: "/in/container", "K": "1"}
	static := sandboxStaticEnv(in)
	if static[agentpaths.HomeEnv] != "/in/container" || static["K"] != "1" || len(static) != 2 {
		t.Errorf("static env changed without an override: %v", static)
	}
}
