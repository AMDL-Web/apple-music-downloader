// Package credvault constructs the desktop OS credential vault used by both
// the AMDL Desktop GUI and the desktop-bundled `amdl serve --local` CLI.
package credvault

import "github.com/egoist/mygo"

const (
	releaseService = "me.lyjw.amdl"
	devService     = "me.lyjw.amdl.dev"
)

// ServiceName returns the OS credential vault service identifier, matching
// MyGo's bundle identifier in release and `<identifier>.dev` under `mygo dev`.
func ServiceName() string {
	if mygo.IsDev() {
		return devService
	}
	return releaseService
}
