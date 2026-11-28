package voicestream

import (
	"bytes"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

// When the bus never takes it, the producer says so on its log instead of
// going quiet.
func TestProducer_StopFrameRefusedIsLogged(t *testing.T) {
	r := newRig(t)
	r.write(nil)
	if ev, ok := r.step(); !ok || !ev.On {
		t.Fatalf("setup: %+v %v", ev, ok)
	}
	var log bytes.Buffer
	// set by name, so this test builds (and fails) on a producer without Log
	f := reflect.ValueOf(r.p).Elem().FieldByName("Log")
	if !f.IsValid() || !f.CanSet() {
		t.Fatal("the producer has no Log writer: a refused stop frame is silent")
	}
	f.Set(reflect.ValueOf(io.Writer(&log)))
	r.p.Publish = func(string, string, any) bool { return false }
	start := time.Now()
	r.p.stop()
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("stop waited %s for a bus that never takes the frame", d)
	}
	if !strings.Contains(log.String(), "stop frame") {
		t.Errorf("nothing logged when the bus refused the stop frame: %q", log.String())
	}
}
