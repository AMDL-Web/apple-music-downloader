package hooks

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestJSONLRejectsIncompleteOrExcessOutput(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"oops", "null", "{\"type\":\"unknown\"}", strings.Repeat(" ", 65537), strings.Repeat("\n", 262145), "{\"type\":\"result\",\"notices\":[{\"level\":\"error\"}]}", "{\"type\":\"result\"}\ninvalid"} {
		var out jsonlOutput
		if _, err := out.Write([]byte(bad)); err == nil && out.finish() == nil {
			t.Errorf("accepted malformed stream (%d bytes)", len(bad))
		}
	}
}

func TestJSONLChunksAndExit(t *testing.T) {
	t.Parallel()
	var got ActiveRun
	out := jsonlOutput{progress: func(p ActiveRun) { got = p }}
	for _, part := range []string{"\r\n{\"type\":\"pro", "gress\",\"current\":-5,\"total\":-1,\"message\":\" go \"}\r\n{\"type\":\"result\",\"summary\":\"" + strings.Repeat("日", 190) + "\"}"} {
		if _, err := out.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if got.Message != "go" || got.Total != 0 || got.Current != 0 {
		t.Fatal(got)
	}
	if err := out.finish(); err != nil || len(out.result.Summary) > 512 || !utf8.ValidString(out.result.Summary) {
		t.Fatal(err, out.result)
	}
	cmd := `printf '%s\n' '{"type":"result","summary":"ignored"}'; exit 1`
	if runtime.GOOS == "windows" {
		cmd = `echo {"type":"result","summary":"ignored"} & exit /b 1`
	}
	r := &execRunner{}
	if err := r.Run(context.Background(), Entry{Protocol: "jsonl_v1", Command: cmd}, Payload{}); err == nil || r.result.Summary != "" {
		t.Fatal(err, r.result)
	}
}

func TestJSONLCommandStreamsBeforeExit(t *testing.T) {
	t.Parallel()
	cmd := `echo '{"type":"progress","current":1}'; echo '{"type":"result","summary":"ok"}'`
	if runtime.GOOS == "windows" {
		cmd = `echo {"type":"progress","current":1} & echo {"type":"result","summary":"ok"}`
	}
	var current int
	r := &execRunner{progress: func(a ActiveRun) { current = a.Current }}
	if err := r.Run(t.Context(), Entry{Command: cmd, Protocol: ProtocolJSONL}, Payload{}); err != nil || current != 1 || r.result.Summary != "ok" {
		t.Fatal(err, current, r.result)
	}
}

func TestActiveRunInvalidationsCoalesceAndPreserveConcurrentRuns(t *testing.T) {
	t.Parallel()
	d := NewDispatcher(Default(), nil, discardLogger())
	pulse := make(chan struct{}, 16)
	d.OnExec(func() { pulse <- struct{}{} }, nil)
	r1, r2 := &execRunner{}, &execRunner{}
	stop1 := d.track(r1, "first", "1")
	stop2 := d.track(r2, "second", "2")
	if len(pulse) != 2 {
		t.Fatal("missing start invalidations")
	}
	for i := 1; i <= 10; i++ {
		r1.progress(ActiveRun{Current: i})
	}
	if runs := d.List().ActiveRuns; len(runs) != 2 || runs[0].Current != 10 || runs[1].JobID != "2" {
		t.Fatal(runs)
	}
	if len(pulse) != 2 {
		t.Fatal("unthrottled progress")
	}
	<-pulse
	<-pulse
	select {
	case <-pulse:
	case <-time.After(3 * time.Second):
		t.Fatal("missing trailing progress")
	}
	stop1()
	if runs := d.List().ActiveRuns; len(runs) != 1 || runs[0].JobID != "2" {
		t.Fatal(runs)
	}
	stop2()
	if len(pulse) != 2 || len(d.List().ActiveRuns) != 0 {
		t.Fatal("missing completion invalidations")
	}
}
