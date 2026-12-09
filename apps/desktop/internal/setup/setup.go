// Package setup diagnoses remote amdl servers and formats checklist rows for
// the desktop setup screen. Setup's fields belong to the UI thread; background
// work hands its results back through post.
package setup

import (
	"context"

	"amdl/internal/buildinfo"
)

// State is where a requirement stands.
type State int

// The states, from not looked at to met.
const (
	Unchecked State = iota
	Checking
	// Missing needs an action: a sign-in or server address.
	Missing
	// Working is an action under way.
	Working
	Failed
	Ready
)

// Deps are what Setup reaches outside the process through, replaced in tests.
type Deps struct {
	// Diagnose tests the amdl at address, as TestServer asks; nil tests it
	// over the network with Diagnose.
	Diagnose func(ctx context.Context, address string) Server
}

// Setup holds the setup screen's remote server diagnosis state.
type Setup struct {
	post func(func())
	deps Deps

	// Server is the last finished test of a remote amdl; it stays while
	// the next one runs, until its answer replaces it. Testing is the
	// address under test, or "".
	Server  Server
	Testing string

	testGen int
}

// New returns a Setup that hands background results to post, which runs a
// function on the UI thread.
func New(post func(func()), deps Deps) *Setup {
	if deps.Diagnose == nil {
		deps.Diagnose = func(ctx context.Context, address string) Server {
			return Diagnose(ctx, address, buildinfo.Get().Version)
		}
	}
	return &Setup{post: post, deps: deps}
}

// SystemDeps returns the default Setup dependencies.
func SystemDeps() Deps {
	return Deps{}
}
