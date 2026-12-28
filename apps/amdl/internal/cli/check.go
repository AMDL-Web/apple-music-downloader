package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/url"
	"strconv"
	"time"

	"amdl/internal/capability"
	"amdl/internal/domain"
)

// checkPoll is how often library check --wait asks the server how far the
// check is; tests shorten it.
var checkPoll = time.Second

// libraryCheckCmd starts a disk check. The server runs it in the background;
// with --wait the command follows it until it is finished and prints that
// check, so a script needs no polling of its own.
func libraryCheckCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	op := capability.Lookup("startLibraryCheck")
	values := specFlags(fs, op, nil)
	wait := fs.Bool("wait", false, "wait until the check is finished and print it")
	timeout := fs.Duration("timeout", 10*time.Minute, "how long --wait waits, as a duration such as 90s or 20m (default 10m); 0 only looks once")
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl library check [--kind albums|playlists|music-videos --id <id>] [--force] [--wait]")
		}
		req, err := op.Build(values)
		if err != nil {
			return usageErr("%v", err)
		}
		if !*wait || e.dry {
			return e.send(req, nil)
		}
		var body any
		if req.Body != nil {
			body = req.Body
		}
		raw, err := e.c.Call(e.ctx, req.Method, req.Path, req.Query, body)
		if err != nil {
			return err
		}
		check, err := readCheck(raw)
		if err != nil {
			return err
		}
		id := strconv.FormatInt(check.ID, 10)
		query := url.Values{"check_id": {id}}
		status := "amdl library check-status --check-id " + id
		ctx, cancel := context.WithTimeout(e.ctx, *timeout)
		defer cancel()
		for check.FinishedAt == nil && check.AbortedReason == "" {
			raw, timedOut, err := e.pollStatus(ctx, checkPoll, req.Path, query)
			if timedOut {
				_ = e.out.result(map[string]any{"check": check}) // the error below is the outcome either way
				return &cliError{Code: "wait_timeout", exit: exitWaitTimeout,
					Message: "the disk check is still running", Hint: status}
			}
			if err != nil {
				return err
			}
			check, err = readCheck(raw)
			if err != nil {
				return err
			}
		}
		out := map[string]any{"check": check}
		if check.AbortedReason == domain.CheckAbortedTooManyMissing {
			out["hint"] = "more than half of the checked files are missing, so nothing was marked (an unmounted share looks like this); " +
				"if they are really gone, run it again with --force: " + checkForceCommand(values)
		}
		if err := e.out.result(out); err != nil {
			return err
		}
		if check.AbortedReason != "" && check.AbortedReason != domain.CheckAbortedTooManyMissing {
			return &cliError{Code: "check_failed", exit: exitJobFailed,
				Message: "disk check " + id + " ended " + check.AbortedReason, Hint: status}
		}
		return nil
	}
}

func readCheck(raw json.RawMessage) (*domain.CheckRun, error) {
	var out struct{ Check *domain.CheckRun }
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out.Check == nil || out.Check.ID <= 0 {
		return nil, errors.New("server returned no disk check ID")
	}
	return out.Check, nil
}

// checkForceCommand is the command line that repeats a check with --force,
// keeping the record it was limited to.
func checkForceCommand(values map[string]any) string {
	line := "amdl library check"
	if kind, ok := values["kind"].(string); ok {
		line += " --kind " + kind
	}
	if id, ok := values["id"].(string); ok {
		line += " --id " + id
	}
	return line + " --force --wait"
}
