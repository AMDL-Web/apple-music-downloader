package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"

	"amdl/internal/capability"
	"amdl/internal/client"
)

// migratePoll is how often migrate scan/run --wait asks the server how far
// the migration task is; tests shorten it.
var migratePoll = time.Second

func migrateScanCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	return migrateActionCmd("scanUpgrade", "migrate scan", fs)
}

func migrateRunCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	return migrateActionCmd("runUpgrade", "migrate run", fs)
}

func migrateActionCmd(opID, cmdName string, fs *flag.FlagSet) func(e *env, args []string) error {
	op := capability.Lookup(opID)
	values := specFlags(fs, op, []string{"tool_id"})
	wait := fs.Bool("wait", false, "wait until the migration task finishes and print its final status")
	timeout := fs.Duration("timeout", 30*time.Minute, "how long --wait waits, as a duration such as 90s or 30m (default 30m); 0 only looks once")
	return func(e *env, args []string) error {
		if len(args) > 1 {
			return usageErr("too many arguments; usage: amdl %s <tool_id> [flags]", cmdName)
		}
		if len(args) == 1 {
			values["tool_id"] = args[0]
		}
		req, err := op.Build(values)
		if err != nil {
			return usageErr("%v; usage: amdl %s <tool_id> [flags]", err, cmdName)
		}
		if !*wait || e.dry {
			return e.send(req, nil)
		}
		if e.cmd.Safety == capability.Destructive {
			if err := e.confirm(confirmPrompt(e.cmd.Command)); err != nil {
				return err
			}
		}
		var body any
		if req.Body != nil {
			body = req.Body
		}
		raw, err := e.c.Call(e.ctx, req.Method, req.Path, req.Query, body)
		if err != nil {
			return err
		}
		var tool client.UpgradeTool
		if err := json.Unmarshal(raw, &tool); err != nil {
			return err
		}
		toolID := tool.ID
		if toolID == "" {
			toolID, _ = values["tool_id"].(string)
		}
		deadline := time.Now().Add(*timeout)
		for isUpgradeActive(tool.State) {
			if !time.Now().Before(deadline) {
				_ = e.out.result(tool)
				return &cliError{
					Code:    "wait_timeout",
					exit:    exitWaitTimeout,
					Message: fmt.Sprintf("migration %s is still %s", toolID, tool.State),
					Hint:    "amdl migrate list",
				}
			}
			select {
			case <-e.ctx.Done():
				return e.ctx.Err()
			case <-time.After(migratePoll):
			}
			listRaw, err := e.c.Call(e.ctx, http.MethodGet, "/api/v1/system/upgrades", nil, nil)
			if err != nil {
				return err
			}
			var list client.UpgradeList
			if err := json.Unmarshal(listRaw, &list); err != nil {
				return err
			}
			for _, t := range list.Tools {
				if t.ID == toolID {
					tool = t
					break
				}
			}
		}
		if err := e.out.result(tool); err != nil {
			return err
		}
		if tool.State == client.UpgradeStateFailed || tool.State == client.UpgradeStateCancelled {
			why := strings.TrimSpace(tool.LastError)
			if why == "" && tool.LastRun != nil {
				why = strings.TrimSpace(tool.LastRun.LastError)
			}
			msg := fmt.Sprintf("migration %s ended %s", toolID, tool.State)
			if why != "" {
				msg += ": " + why
			}
			return &cliError{
				Code:    "migration_failed",
				exit:    exitJobFailed,
				Message: msg,
				Hint:    "amdl migrate list",
			}
		}
		return nil
	}
}

func isUpgradeActive(state string) bool {
	return state == client.UpgradeStateScanning || state == client.UpgradeStateRunning
}
