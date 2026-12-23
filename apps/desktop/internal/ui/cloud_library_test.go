package ui

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestCloudRecordMenuAndUpload(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	uploads := make(chan domain.CloudUploadRequest, 1)
	a, run := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/uploads": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudUploadRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			uploads <- req
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{})
		},
	}))
	a.Screen = ScreenQueue
	a.Tab = int(store.TabDone)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && a.Store.Server.Accounts != nil &&
			a.Store.Queue.List(store.TabDone).Status == store.SearchReady && tt.HasText("More actions")
	})
	tt.Frame()
	rows, _ := a.Store.QueueRows(store.TabDone)
	if len(rows) == 0 || rows[0].Record == nil {
		t.Fatal("missing downloaded record")
	}
	record := rows[0].Record
	click := func(name string) {
		t.Helper()
		if err := tt.Click(name); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	click("More actions")
	click("Upload to cloud…")
	if a.cloud == nil || a.cloud.source.Peek() == nil || a.cloud.source.Peek().record != record.Ref {
		t.Fatal("menu did not bind the downloaded record")
	}
	click("us@example.com · US")
	click("Start upload")
	run(func() bool { tt.Frame(); return a.cloud.tab.Peek() == cloudQueue })
	req := <-uploads
	if req.AccountID != "acc-us" || req.Library == nil || req.Library.ID != record.Ref.ID || req.Library.Kind != record.Ref.Kind.Plural() || req.AllowDuplicate {
		t.Fatalf("wrong upload: %+v, source: %+v", req, req.Library)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.Store.Cloud != nil || a.cloud != nil {
		t.Fatal("cloud panel still subscribed after Escape")
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestCloudTargetDropdownSyncsWithAccountSwitch(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	longAccounts := []client.Account{
		{ID: "jp", Name: "long-japan-account@example.com", Region: "jp", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive},
		{ID: "us", Name: "long-united-states-account@example.com", Region: "us", Default: false, Enabled: true, AppleLibrary: true, State: client.AccountActive},
	}
	a, run := demoOver(t, cloudAcceptanceBaseRoutes(longAccounts, nil))
	a.PickAudioFile = func(func(string, []byte, string)) {}
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return len(a.Store.CloudAccounts()) == 2 && tt.HasText("Upload to cloud")
	})
	tt.Frame()

	if err := tt.Click("Upload to cloud"); err != nil {
		t.Fatalf("open cloud dialog: %v", err)
	}
	tt.Frame()
	if !tt.HasText("long-japan-account@example.com · JP") {
		t.Fatalf("expected initial JP target in dropdown, got %q", tt.Texts())
	}

	a.Store.OpenCloudLibrary("us")
	a.SyncStore()
	tt.Frame()
	if !tt.HasText("long-united-states-account@example.com · US") {
		t.Fatalf("dropdown did not sync after switching target account to US: %q", tt.Texts())
	}
	assertNoTesterDiagnostics(t, tt)
}
