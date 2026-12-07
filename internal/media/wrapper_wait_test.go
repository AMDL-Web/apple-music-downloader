package media

import (
	"context"
	"strings"
	"testing"

	"amdl/internal/config"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

func waitTestDownloader(t *testing.T, w Wrapper) *Downloader {
	t.Helper()
	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.MaxAttempts = 1
	return newTestDownloader(&Downloader{store: config.NewStore(cfg), wrapper: w, catalog: fakeDownloaderCatalog{}})
}

// A link of a region whose account's Apple session stopped working in the
// native engine names that account and says to log it in again, rather than
// that no account serves the region.
func TestALinkOfASignedOutAccountsRegionSaysToLogItIn(t *testing.T) {
	t.Parallel()
	status := wrapper.Status{Ready: true, LoggedIn: true, Regions: []string{"jp"}, Listed: true, Instances: []wrapper.Instance{
		{ID: "cn-id", Name: "c@icloud.com"}, {ID: "jp-id", Region: "jp", Name: "j@icloud.com", Ready: true},
	}}
	d := waitTestDownloader(t, fakeDownloaderWrapper{status: status})
	d.tokens = usertoken.New()
	d.tokens.SetAccounts([]usertoken.Account{{ID: "cn-id", Region: "cn", Active: true}, {ID: "jp-id", Region: "jp", Position: 1, Active: true}})
	err := d.validateStorefront(context.Background(), "cn", "the link's storefront")
	if err == nil || !strings.Contains(err.Error(), "c@icloud.com") || !strings.Contains(err.Error(), "log it in again") {
		t.Fatalf("validateStorefront = %v, want it to name the account to log in again", err)
	}
}
