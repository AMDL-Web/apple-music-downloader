package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"
)

// stderrTailBytes caps how much of a failed exec hook's stderr is kept. The
// text becomes the hook_failed event message, which is stored in SQLite and
// streamed to every SSE client, so a script that dumps megabytes must not land
// there whole. The end of the output is kept because that is where a script
// usually says why it failed.
const stderrTailBytes = 4 << 10

// backendEnvPrefix is the prefix of every environment variable the backend
// reads itself.
const backendEnvPrefix = "AMDL_"

type execRunner struct {
	progress func(ActiveRun)
	result   execResult
}

func (r *execRunner) Run(ctx context.Context, entry Entry, payload Payload) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode payload: %w", err)
	}

	var stdout io.Writer
	out := jsonlOutput{progress: r.progress}
	if entry.Protocol == ProtocolJSONL {
		stdout = &out
	}
	stderr := &tailWriter{limit: stderrTailBytes}
	if err := runExecCommand(ctx, entry, raw, hookEnv(os.Environ(), payload), stdout, stderr); err != nil {
		if tail := stderr.String(); tail != "" {
			return fmt.Errorf("%w: %s", err, tail)
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if stdout != nil {
		if err := out.finish(); err != nil {
			return err
		}
		r.result = out.result
	}
	return nil
}

// hookEnv is the environment of an exec hook: the backend's own environment
// without any AMDL_* variable, plus the documented hook variables. The AMDL_*
// variables are the backend's own settings, and one left over from an older
// install may hold a secret, so none is passed on; PATH, HOME, TZ and the
// rest are. On Windows, environment variable names are case-insensitive, so
// matching folds case there.
func hookEnv(environ []string, payload Payload) []string {
	return hookEnvForOS(environ, payload, runtime.GOOS == "windows")
}

func hookEnvForOS(environ []string, payload Payload, caseInsensitive bool) []string {
	env := make([]string, 0, len(environ)+18)
	for _, kv := range environ {
		if hasBackendEnvPrefix(kv, caseInsensitive) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, buildEnv(payload)...)
}

func hasBackendEnvPrefix(kv string, caseInsensitive bool) bool {
	if len(kv) < len(backendEnvPrefix) {
		return false
	}
	if caseInsensitive {
		return strings.EqualFold(kv[:len(backendEnvPrefix)], backendEnvPrefix)
	}
	return strings.HasPrefix(kv, backendEnvPrefix)
}

// buildEnv returns the documented hook variables (docs/automation.md, and the
// exec example in configs/hooks.example.yaml).
func buildEnv(payload Payload) []string {
	outputPaths := make([]string, 0, len(payload.Items))
	for _, item := range payload.Items {
		if item.OutputPath != "" {
			outputPaths = append(outputPaths, item.OutputPath)
		}
	}
	var resource ResourcePayload
	if payload.Resource != nil {
		resource = *payload.Resource
	}
	return []string{
		"AMDL_EVENT=" + payload.Event,
		"AMDL_JOB_ID=" + payload.Job.ID,
		"AMDL_JOB_TYPE=" + payload.Job.Type,
		"AMDL_JOB_STATUS=" + payload.Job.Status,
		"AMDL_JOB_INPUT=" + payload.Job.Input,
		"AMDL_STOREFRONT=" + payload.Job.Storefront,
		"AMDL_TOTAL_ITEMS=" + strconv.Itoa(payload.Job.TotalItems),
		"AMDL_COMPLETED_ITEMS=" + strconv.Itoa(payload.Job.CompletedItems),
		"AMDL_SKIPPED_ITEMS=" + strconv.Itoa(payload.Job.SkippedItems),
		"AMDL_FAILED_ITEMS=" + strconv.Itoa(payload.Job.FailedItems),
		"AMDL_CANCELLED_ITEMS=" + strconv.Itoa(payload.Job.CancelledItems),
		"AMDL_OUTPUT_PATHS=" + strings.Join(outputPaths, "\n"),
		"AMDL_OUTPUT_DIRS=" + strings.Join(payload.OutputDirs, "\n"),
		"AMDL_JOB_TRIGGER=" + payload.Job.Trigger,
		"AMDL_JOB_WILL_RETRY=" + strconv.FormatBool(payload.Job.WillRetry),
		"AMDL_RESOURCE_KIND=" + resource.Kind,
		"AMDL_RESOURCE_ID=" + resource.ID,
		"AMDL_ALBUM_UPC=" + resource.UPC,
	}
}

// tailWriter keeps the last limit bytes written to it.
type tailWriter struct {
	limit     int
	buf       []byte
	truncated bool
}

func (w *tailWriter) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= w.limit {
		w.truncated = w.truncated || len(w.buf) > 0 || len(p) > w.limit
		w.buf = append(w.buf[:0], p[len(p)-w.limit:]...)
		return n, nil
	}
	if overflow := len(w.buf) + len(p) - w.limit; overflow > 0 {
		w.truncated = true
		w.buf = append(w.buf[:0], w.buf[overflow:]...)
	}
	w.buf = append(w.buf, p...)
	return n, nil
}

// String returns the kept bytes, trimmed. A cut tail starts at the next whole
// UTF-8 character behind an ellipsis.
func (w *tailWriter) String() string {
	kept := w.buf
	if !w.truncated {
		return strings.TrimSpace(string(kept))
	}
	for len(kept) > 0 && !utf8.RuneStart(kept[0]) {
		kept = kept[1:]
	}
	return "…" + strings.TrimSpace(string(kept))
}
