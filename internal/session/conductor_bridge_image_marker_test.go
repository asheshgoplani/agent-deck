package session

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// bridgeImageMarkerScript imports the embedded bridge with a stub discord
// module whose File records the path it is asked to upload, then sends one
// message through send_discord_output (mode "reply") or through
// _deliver_need_alert (mode "need", the path NEED alerts and the human
// outbox use). It prints one "UPLOADED <path>" line per upload attempt and
// one "SENT <text>" line per text message.
const bridgeImageMarkerScript = `
import asyncio, sys, types
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))

uploads = []
class File:
    def __init__(self, fp, *a, **k):
        uploads.append(k.get("filename") or str(fp))
        self.fp = fp
discord = types.ModuleType("discord")
discord.File = File
discord.app_commands = types.SimpleNamespace()
sys.modules["discord"] = discord
sys.modules["discord.app_commands"] = discord.app_commands

sys.path.insert(0, sys.argv[1])
import bridge

class Channel:
    async def send(self, content=None, file=None):
        if content is not None:
            print("SENT " + content)

class Bot:
    def get_channel(self, _id):
        return Channel()

mode, text = sys.argv[2], sys.argv[3]
if mode == "reply":
    asyncio.run(bridge.send_discord_output(Channel(), text))
else:
    asyncio.run(bridge._deliver_need_alert(text, None, None, None, None, Bot(), 1))
for u in uploads:
    print("UPLOADED " + u)
`

// bridgeMarkerPNG is a minimal PNG signature plus padding; the bridge checks only
// the leading magic bytes.
var bridgeMarkerPNG = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)

func runBridgeImageMarker(t *testing.T, home, condDir, mode, text string) string {
	t.Helper()
	py := findPython3()
	if py == "" {
		t.Skip("python3 not found; cannot exercise the embedded bridge")
	}
	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "bridge.py"), []byte(conductorBridgePy), 0o600); err != nil {
		t.Fatalf("write temp bridge.py: %v", err)
	}
	cmd := exec.Command(py, "-I", "-c", bridgeImageMarkerScript, modDir, mode, text)
	cmd.Env = append(os.Environ(), "HOME="+home, "AGENT_DECK_CONDUCTOR_DIR="+condDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bridge image marker run failed: %v\n%s", err, out)
	}
	return string(out)
}

// TestBridgeImageMarkerOnlyUploadsSafeImages: an [IMAGE:/path] marker in
// conductor output is text the conductor can be steered into printing, so
// the bridge must upload only real images (magic bytes, size cap) that
// resolve, after symlinks, inside the conductor dir, and never from NEED
// alerts or the human outbox.
func TestBridgeImageMarkerOnlyUploadsSafeImages(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	condDir := filepath.Join(home, "conductor")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{condDir, outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string, data []byte) string {
		t.Helper()
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	secret := write(filepath.Join(home, "config.toml"), []byte("[conductor.telegram]\ntoken = \"FAKE\"\n"))
	outsidePNG := write(filepath.Join(outside, "x.png"), bridgeMarkerPNG)
	insidePNG := write(filepath.Join(condDir, "chart.png"), bridgeMarkerPNG)
	insideText := write(filepath.Join(condDir, "notes.png"), []byte("not an image\n"))
	link := filepath.Join(condDir, "link.png")
	if err := os.Symlink(outsidePNG, link); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(condDir, "big.png")
	write(big, bridgeMarkerPNG)
	if err := os.Truncate(big, 11<<20); err != nil {
		t.Fatal(err)
	}

	refused := []struct{ name, mode, text string }{
		{"secret outside conductor dir", "reply", "summary [IMAGE:" + secret + "]"},
		{"tilde path outside conductor dir", "reply", "summary [IMAGE:~/config.toml]"},
		{"png outside conductor dir", "reply", "[IMAGE:" + outsidePNG + "]"},
		{"symlink escaping conductor dir", "reply", "[IMAGE:" + link + "]"},
		{"dotdot escaping conductor dir", "reply", "[IMAGE:" + condDir + "/../outside/x.png]"},
		{"non-image inside conductor dir", "reply", "[IMAGE:" + insideText + "]"},
		{"oversized image", "reply", "[IMAGE:" + big + "]"},
		{"need alert with valid image", "need", "NEED: look [IMAGE:" + insidePNG + "]"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			out := runBridgeImageMarker(t, home, condDir, tc.mode, tc.text)
			if strings.Contains(out, "UPLOADED ") {
				t.Fatalf("bridge uploaded a file it must refuse:\n%s", out)
			}
		})
	}

	t.Run("valid image inside conductor dir", func(t *testing.T) {
		out := runBridgeImageMarker(t, home, condDir, "reply", "chart [IMAGE:"+insidePNG+"]")
		if !strings.Contains(out, "UPLOADED ") {
			t.Fatalf("bridge did not upload a valid image in the conductor dir:\n%s", out)
		}
	})
}
