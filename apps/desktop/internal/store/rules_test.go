package store

import (
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
)

func TestStoreRuleSamplesAndImportRules(t *testing.T) {
	t.Parallel()
	_, c := testkit.Demo(t, time.Now)
	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	s.Connect(c)
	t.Cleanup(s.Close)
	s.WatchServer()

	th.Until(func() bool { return s.Server.Rules != nil })

	var (
		gotSamples []client.RuleSample
		sampleErr  string
		sampleDone bool
	)
	s.RuleSamples(func(samples []client.RuleSample, reason string) {
		gotSamples = samples
		sampleErr = reason
		sampleDone = true
	})
	th.Until(func() bool { return sampleDone })
	if sampleErr != "" || len(gotSamples) == 0 {
		t.Fatalf("RuleSamples failed: err=%q samples=%d", sampleErr, len(gotSamples))
	}

	const bundle = `{
		"version": 1,
		"rules": [
			{"version": 1, "name": "Rule A", "actions": [{"processor": "normalize", "params": {"field": "album", "ops": "nfc", "apply_to": "both"}}]},
			{"version": 1, "name": "Rule B", "actions": [{"processor": "remove_tag", "params": {"tag_key": "COMPOSER"}}]}
		]
	}`
	var (
		added      []client.Rule
		importErr  string
		importDone bool
	)
	s.ImportRules(bundle, func(rules []client.Rule, reason string) {
		added = rules
		importErr = reason
		importDone = true
	})
	th.Until(func() bool { return importDone })
	if importErr != "" || len(added) != 2 {
		t.Fatalf("ImportRules failed: err=%q added=%d", importErr, len(added))
	}
	if len(s.Server.Rules.Rules) != 2 {
		t.Fatalf("Server.Rules not updated after ImportRules: %+v", s.Server.Rules.Rules)
	}

	// Concurrent imports must each invoke their callback and retain all added rules.
	const singleA = `{"version":1,"name":"Concurrent A","actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`
	const singleB = `{"version":1,"name":"Concurrent B","actions":[{"processor":"remove_tag","params":{"tag_key":"PUBLISHER"}}]}`
	callbacks := 0
	s.ImportRules(singleA, func(rules []client.Rule, reason string) {
		if reason != "" || len(rules) != 1 {
			t.Errorf("concurrent import A: err=%q len=%d", reason, len(rules))
		}
		callbacks++
	})
	s.ImportRules(singleB, func(rules []client.Rule, reason string) {
		if reason != "" || len(rules) != 1 {
			t.Errorf("concurrent import B: err=%q len=%d", reason, len(rules))
		}
		callbacks++
	})
	th.Until(func() bool { return callbacks == 2 })
	if len(s.Server.Rules.Rules) != 4 {
		t.Fatalf("concurrent imports dropped rules: callbacks=%d store=%d", callbacks, len(s.Server.Rules.Rules))
	}
}
