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
// message through send_discord_output (mode "reply:<conductor>", with that
// conductor's image root) or through
// _deliver_need_alert (mode "need", the path NEED alerts and the human
// outbox use). It prints one "UPLOADED <path>" line per upload attempt and
// one "SENT <text>" line per text message.
const bridgeImageMarkerScript = `
import asyncio, sys, types
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))

uploads = []
class File:
    def __init__(self, fp, *a, **k):
        data = fp.getvalue() if hasattr(fp, "getvalue") else open(fp, "rb").read()
        name = k.get("filename") or str(fp)
        uploads.append(name + (" OUTSIDE" if b"OUTSIDE-BYTES" in data else ""))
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
# Optional swap: once the marker path has been resolved, replace the file
# with a symlink to a file outside the conductor dir (a check-then-open race
# won deterministically).
swap = sys.argv[4:6]
if swap:
    import os, pathlib
    _orig_resolve = pathlib.Path.resolve
    def _resolve(self, *a, **k):
        r = _orig_resolve(self, *a, **k)
        # A dir target fires when its parent is resolved too, so the swap
        # lands after the upload root's path was checked.
        if swap and (str(r) == swap[0] or (os.path.isdir(swap[0]) and str(r) == os.path.dirname(swap[0]))):
            if os.path.isdir(swap[0]) and not os.path.islink(swap[0]):
                os.rename(swap[0], swap[0] + ".moved")
            else:
                os.unlink(swap[0])
            os.symlink(swap[1], swap[0])
            swap.clear()
        return r
    pathlib.Path.resolve = _resolve
if mode.startswith("reply:"):
    root = bridge.conductor_image_root(mode.split(":", 1)[1])
    asyncio.run(bridge.send_discord_output(Channel(), text, image_root=root))
else:
    asyncio.run(bridge._deliver_need_alert(text, None, None, None, None, Bot(), 1))
for u in uploads:
    print("UPLOADED " + u)
`

// bridgeMarkerPNG is a minimal PNG signature plus padding; the bridge checks only
// the leading magic bytes.
var bridgeMarkerPNG = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)

// bridgeOutsidePNG is a valid-looking PNG whose bytes the stub reports as
// OUTSIDE when uploaded, so a test can tell which file was sent.
var bridgeOutsidePNG = append(append([]byte("\x89PNG\r\n\x1a\n"), []byte("OUTSIDE-BYTES")...), bytes.Repeat([]byte{0}, 64)...)

func runBridgeImageMarker(t *testing.T, home, condDir, mode, text string, extra ...string) string {
	t.Helper()
	py := findPython3()
	if py == "" {
		t.Skip("python3 not found; cannot exercise the embedded bridge")
	}
	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "bridge.py"), []byte(conductorBridgePy), 0o600); err != nil {
		t.Fatalf("write temp bridge.py: %v", err)
	}
	args := append([]string{"-I", "-c", bridgeImageMarkerScript, modDir, mode, text}, extra...)
	cmd := exec.Command(py, args...)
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
// resolve, after symlinks, inside the replying conductor's own dir, and never
// from NEED alerts or the human outbox.
func TestBridgeImageMarkerOnlyUploadsSafeImages(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	condDir := filepath.Join(home, "conductor")
	demoDir := filepath.Join(condDir, "demo")
	otherDir := filepath.Join(condDir, "other")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{demoDir, otherDir, outside} {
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
	outsidePNG := write(filepath.Join(outside, "x.png"), bridgeOutsidePNG)
	insidePNG := write(filepath.Join(demoDir, "chart.png"), bridgeMarkerPNG)
	insideText := write(filepath.Join(demoDir, "notes.png"), []byte("not an image\n"))
	otherPNG := write(filepath.Join(otherDir, "theirs.png"), bridgeMarkerPNG)
	link := filepath.Join(demoDir, "link.png")
	if err := os.Symlink(outsidePNG, link); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(demoDir, "big.png")
	write(big, bridgeMarkerPNG)
	if err := os.Truncate(big, 11<<20); err != nil {
		t.Fatal(err)
	}

	refused := []struct{ name, mode, text string }{
		{"secret outside conductor dir", "reply:demo", "summary [IMAGE:" + secret + "]"},
		{"tilde path outside conductor dir", "reply:demo", "summary [IMAGE:~/config.toml]"},
		{"png outside conductor dir", "reply:demo", "[IMAGE:" + outsidePNG + "]"},
		{"symlink escaping conductor dir", "reply:demo", "[IMAGE:" + link + "]"},
		{"dotdot escaping conductor dir", "reply:demo", "[IMAGE:" + demoDir + "/../../outside/x.png]"},
		{"non-image inside conductor dir", "reply:demo", "[IMAGE:" + insideText + "]"},
		{"oversized image", "reply:demo", "[IMAGE:" + big + "]"},
		{"image in another conductor's dir", "reply:demo", "[IMAGE:" + otherPNG + "]"},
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

	// The marker path is swapped for a symlink to a file outside the dir
	// after the bridge resolved it: the open must not follow it.
	t.Run("symlink swapped in after the path check", func(t *testing.T) {
		swapped := write(filepath.Join(demoDir, "swap.png"), bridgeMarkerPNG)
		out := runBridgeImageMarker(t, home, condDir, "reply:demo", "[IMAGE:"+swapped+"]", swapped, outsidePNG)
		if strings.Contains(out, "UPLOADED ") {
			t.Fatalf("bridge uploaded through a symlink swapped in after the check:\n%s", out)
		}
	})

	// The conductor dir itself is swapped for a symlink to a dir outside it
	// after the bridge resolved it: the walk must not follow it either.
	t.Run("conductor dir swapped for a symlink after the path check", func(t *testing.T) {
		raceDir := filepath.Join(condDir, "race")
		if err := os.MkdirAll(raceDir, 0o700); err != nil {
			t.Fatal(err)
		}
		out := runBridgeImageMarker(t, home, condDir, "reply:race", "[IMAGE:"+filepath.Join(raceDir, "x.png")+"]", raceDir, outside)
		if strings.Contains(out, "UPLOADED ") {
			t.Fatalf("bridge uploaded through a conductor dir swapped for a symlink:\n%s", out)
		}
	})

	// A conductor dir that is itself a symlink is not an upload root: images
	// under its target are outside the conductor dir.
	t.Run("conductor dir that is a symlink", func(t *testing.T) {
		if err := os.Symlink(outside, filepath.Join(condDir, "linked")); err != nil {
			t.Fatal(err)
		}
		out := runBridgeImageMarker(t, home, condDir, "reply:linked", "[IMAGE:"+filepath.Join(condDir, "linked", "x.png")+"]")
		if strings.Contains(out, "UPLOADED ") {
			t.Fatalf("bridge uploaded from a symlinked conductor dir:\n%s", out)
		}
	})

	t.Run("valid image inside conductor dir", func(t *testing.T) {
		out := runBridgeImageMarker(t, home, condDir, "reply:demo", "chart [IMAGE:"+insidePNG+"]")
		if !strings.Contains(out, "UPLOADED chart.png\n") {
			t.Fatalf("bridge did not upload a valid image in the conductor dir:\n%s", out)
		}
	})
}
