// Package cli exposes the amdl command-line entrypoint so both the
// standalone amdl binary and the multi-call desktop executable share the exact
// same CLI implementation without duplicating binaries or relocating internal
// packages.
package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	internalcli "amdl/apps/amdl/internal/cli"
	"amdl/internal/credstore"
)

// Options configures a CLI invocation backed by the process's stdio.
type Options struct {
	// Executable resolves the command path written into service units and MCP
	// setup snippets. When nil, os.Executable is used.
	Executable func() (string, error)
	// ExePrefixArgs are prepended before subcommands when Executable points at
	// a multi-call desktop binary rather than a standalone amdl command or
	// symlink (for example []string{"--cli"}).
	ExePrefixArgs []string
	// CredentialVault optionally provides the OS credential vault for local
	// embedded/service backends (injected by the desktop multi-call binary).
	CredentialVault credstore.Vault
}

// RunProcess runs one amdl command against os.Stdin/os.Stdout/os.Stderr with
// standard signal handling and returns the process exit status.
func RunProcess(args []string, opts Options) int {
	if len(args) > 0 && args[0] == "serve" {
		// 1.x reloaded the config on SIGHUP, so a leftover `docker kill -s HUP`
		// habit must not stop the backend; POST /api/v1/config/reload applies a
		// hand-edited config.
		signal.Ignore(syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := internalcli.Run(ctx, args, internalcli.IO{
		Stdin:           os.Stdin,
		Stdout:          os.Stdout,
		Stderr:          os.Stderr,
		OutTTY:          internalcli.IsTerminal(os.Stdout),
		ErrTTY:          internalcli.IsTerminal(os.Stderr),
		InTTY:           internalcli.IsTerminal(os.Stdin),
		ReadSecret:      internalcli.TerminalSecret(os.Stdin),
		Executable:      opts.Executable,
		ExePrefixArgs:   opts.ExePrefixArgs,
		CredentialVault: opts.CredentialVault,
	})
	stop()
	return code
}
