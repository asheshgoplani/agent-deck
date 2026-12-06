package tmux

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// A working directory name is user input: a newline or carriage return in
// it must not reach a logged value, so a log reader that splits on line
// breaks never sees a forged record. The refusal logs the requested path
// and the error, whose text repeats that path.
func TestStartRefusedWorkDirLog_ValuesCarryNoLineBreaks(t *testing.T) {
	readLog := diagRedactorCaptureLog(t)
	dir := filepath.Join(t.TempDir(), "proj\ntime=forged level=ERROR msg=injected\rx")
	s := diagRedactorSession(t, dir)
	if err := s.Start(""); err == nil {
		t.Fatal("precondition: a missing working directory must be refused")
	}
	found := false
	for _, line := range strings.Split(readLog(), "\n") {
		if !strings.Contains(line, "tmux_start_refused_bad_workdir") {
			continue
		}
		found = true
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %v\n%s", err, line)
		}
		for _, key := range []string{"requested_workdir", "error"} {
			v, _ := rec[key].(string)
			if v == "" {
				t.Fatalf("precondition: %s missing from %s", key, line)
			}
			if strings.ContainsAny(v, "\n\r") {
				t.Errorf("%s carries a raw line break: %q", key, v)
			}
		}
	}
	if !found {
		t.Fatal("precondition: the refusal was not logged")
	}
}
