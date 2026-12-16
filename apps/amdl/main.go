// Command amdl is the AMDL client and server in one binary: commands for
// agents and scripts with JSON results (internal/capability lists them), and
// amdl serve, the backend and web console.
package main

import (
	"os"

	amdlcli "amdl/apps/amdl/cli"
)

func main() {
	os.Exit(amdlcli.RunProcess(os.Args[1:], amdlcli.Options{}))
}
