package hooks

import (
	"context"
	"runtime"
	"strings"
	"testing"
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
