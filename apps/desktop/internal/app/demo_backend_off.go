//go:build amdl_wasm_nodemo

package app

import (
	"context"
	"net/http"
)

type demoBackend struct{}

func startDemoBackend(context.Context) (*demoBackend, string) {
	return nil, ""
}

func (*demoBackend) Transport() http.RoundTripper {
	return nil
}

func (*demoBackend) SetUpgradeScenario(string)            {}
func (*demoBackend) SetUpgradeScenarioFor(string, string) {}
