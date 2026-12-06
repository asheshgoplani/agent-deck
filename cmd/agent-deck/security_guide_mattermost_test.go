package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// mattermostGuideHarness loads the real bridge (toml stubbed, the guide's
// [conductor.mattermost] table fed to load_config) and checks what the guide
// says about the Mattermost bridge: who it answers and when plain http is
// refused.
const mattermostGuideHarness = `
import json, sys, types
from pathlib import Path

_toml = types.ModuleType("toml")
_toml.load = lambda *a, **k: {}
sys.modules["toml"] = _toml
sys.path.insert(0, sys.argv[1])
import bridge

guide = json.loads(sys.argv[2])
bridge.CONFIG_PATH = Path(sys.argv[1]) / "bridge.py"
bridge.discover_conductors = lambda: [{"name": "a", "profile": "default"}]

def load(table):
    # A configured Telegram table keeps load_config from exiting when the
    # Mattermost table is refused.
    cfg = {"conductor": {"mattermost": table, "telegram": {"token": "t", "user_id": "1"}}}
    bridge.toml = types.SimpleNamespace(load=lambda *a, **k: cfg)
    return bridge.load_config()["mattermost"]

mm = load(dict(guide))
assert mm["configured"], ("the guide's [conductor.mattermost] block is not a working setup", mm)
assert mm["bot_token"] == "guide-test-token", mm
assert mm["user"] == guide["user"].lstrip("@"), mm
assert mm["allow_insecure_http"] is False, "allow_insecure_http must default to off"
assert not bridge._MM_ID_RE.match(mm["user"]), "the guide's example user should be a username"
assert bridge._MM_ID_RE.match("a" * 26), "a 26-character Mattermost user ID must be taken as an ID"

plain = dict(guide, server_url="http://mm.example.com")
assert not load(plain)["configured"], "plain http on a remote host must be refused by default"
assert load(dict(plain, allow_insecure_http=True))["configured"], "allow_insecure_http must allow plain http"
assert load(dict(guide, server_url="http://localhost:8065"))["configured"], "plain http on localhost is allowed"

def post(uid, **kw):
    p = {"id": "p1", "user_id": uid, "channel_id": "HOME", "message": "run it", "props": {}}
    p.update(kw)
    return p

def text(p):
    return bridge.mattermost_post_text(p, "BOT", "bot", "OWNER", "HOME", True, "all")

assert text(post("OWNER")) == "run it"
assert text(post("SOMEONE")) is None, "only the configured user may be obeyed"
assert text(post("OWNER", props={"from_webhook": "true"})) is None, "webhook posts must be ignored"
print("OK")
`

// The guide's Mattermost section must name its one allowed person and the
// plain-http switch, and its example must be what the real bridge accepts.
func TestSecurityGuide_MattermostBridgeSection(t *testing.T) {
	md := securityGuideRepoFile(t, securityGuideRel)
	blocks, _ := splitMarkdown(md)
	var body string
	for _, b := range blocks {
		if b.lang == "toml" && strings.Contains(b.body, "[conductor.mattermost]") {
			body = b.body
			break
		}
	}
	if body == "" {
		t.Fatal("the guide has no [conductor.mattermost] toml example")
	}
	var cfg struct {
		Conductor struct {
			Mattermost map[string]any `toml:"mattermost"`
		} `toml:"conductor"`
	}
	if _, err := toml.Decode(body, &cfg); err != nil {
		t.Fatal(err)
	}
	table := cfg.Conductor.Mattermost
	if v, _ := table["allow_insecure_http"].(bool); v {
		t.Error("the guide's example must keep allow_insecure_http off")
	}
	if u, _ := table["server_url"].(string); !strings.HasPrefix(u, "https://") {
		t.Errorf("the guide's example server_url must be https, got %q", u)
	}

	t.Run("text", func(t *testing.T) {
		var intro, allow, user, insecure, link bool
		for _, p := range securityGuideParagraphs(md) {
			if strings.Contains(p, "takes instructions from") && strings.Contains(p, "Mattermost") {
				intro = true
			}
			if strings.HasPrefix(p, "Allow lists") && strings.Contains(p, "Mattermost") {
				allow = true
			}
			if strings.Contains(p, "`[conductor.mattermost] user`") && strings.Contains(p, "username or user ID") {
				user = true
			}
			if strings.Contains(p, "`[conductor.mattermost] allow_insecure_http`") && strings.Contains(p, "off") && strings.Contains(p, "https") {
				insecure = true
			}
			if strings.Contains(p, "(../conductor/mattermost.md)") {
				link = true
			}
		}
		for what, ok := range map[string]bool{
			"say the conductor takes instructions from Mattermost too":                   intro,
			"name what Mattermost's allow setting takes in the allow-list sentence":      allow,
			"say `[conductor.mattermost] user` is a username or user ID":                 user,
			"say to keep `[conductor.mattermost] allow_insecure_http` off and use https": insecure,
			"link the Mattermost setup page":                                             link,
		} {
			if !ok {
				t.Errorf("the guide must %s", what)
			}
		}
	})

	t.Run("bridge accepts the example", func(t *testing.T) {
		py, err := exec.LookPath("python3")
		if err != nil {
			t.Skip("python3 not found; cannot run the bridge")
		}
		src, err := os.ReadFile(filepath.Join("..", "..", "internal", "session", "conductor_bridge.py"))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "bridge.py"), src, 0o644); err != nil {
			t.Fatal(err)
		}
		env := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
		if tok, _ := table["bot_token"].(string); strings.HasPrefix(tok, "$") {
			env = append(env, strings.Trim(strings.TrimPrefix(tok, "$"), "{}")+"=guide-test-token")
		} else {
			t.Errorf("the guide's example should reference the bot token from the environment, got %q", tok)
		}
		js, err := json.Marshal(table)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(py, "-I", "-c", mattermostGuideHarness, dir, string(js))
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "OK") {
			t.Fatalf("the real bridge disagrees with the guide's Mattermost section: %v\n%s", err, out)
		}
	})
}
