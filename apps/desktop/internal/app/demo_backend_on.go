//go:build !amdl_wasm_nodemo

package app

import (
	"context"
	"net/http"
	"time"

	"amdl/internal/demo"
)

type demoBackend struct {
	b *demo.Backend
}

func startDemoBackend(ctx context.Context) (*demoBackend, string) {
	b := demo.New(time.Now)
	b.Start(ctx)
	return &demoBackend{b: b}, demo.Address
}

func (d *demoBackend) Transport() http.RoundTripper {
	if d == nil || d.b == nil {
		return nil
	}
	return d.b.Transport()
}

func (d *demoBackend) SetUpgradeScenario(scenario string) {
	if d != nil && d.b != nil {
		d.b.SetUpgradeScenario(scenario)
	}
}

func (d *demoBackend) SetUpgradeScenarioFor(toolID, scenario string) {
	if d != nil && d.b != nil {
		d.b.SetUpgradeScenarioFor(toolID, scenario)
	}
}
