package media

import (
	"context"
	"errors"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

func TestValidateRequestResolvesISRC(t *testing.T) {
	t.Parallel()
	cat := fakeDownloaderCatalog{
		songsByISRC: map[string][]applemusic.Song{
			"cn/TWK970300503": {{ID: "535824738", AlbumID: "535824731", Name: "Sunny Day"}},
			"jp/JPP302300157": {{ID: "1679278167", AlbumID: "1679278166", Name: "Idol"}},
		},
	}
	tokens := usertoken.New()
	tokens.SetAccounts([]usertoken.Account{
		{ID: "cn", Region: "cn", Position: 0, Active: true},
		{ID: "jp", Region: "jp", Position: 1, Active: true},
	})
	downloader := newTestDownloader(&Downloader{
		cfg:     config.Default(),
		tokens:  tokens,
		catalog: cat,
		wrapper: fakeDownloaderWrapper{status: wrapper.Status{Ready: true, LoggedIn: true, Regions: []string{"cn", "jp"}}},
	})

	// Default account storefront (cn) with hyphenated lowercase input.
	res, err := downloader.ValidateRequest(context.Background(), "isrc:tw-k97-03-00503")
	if err != nil {
		t.Fatalf("ValidateRequest(isrc): %v", err)
	}
	if res.Type != "song" || res.Storefront != "cn" || res.ID != "535824738" || res.AlbumID != "535824731" {
		t.Fatalf("validation = %+v, want song cn/535824738 album 535824731", res)
	}

	// Explicit storefront in isrc:jp:...
	res, err = downloader.ValidateRequest(context.Background(), "isrc:jp:JPP302300157")
	if err != nil {
		t.Fatalf("ValidateRequest(isrc:jp:...): %v", err)
	}
	if res.Type != "song" || res.Storefront != "jp" || res.ID != "1679278167" || res.AlbumID != "1679278166" {
		t.Fatalf("jp validation = %+v", res)
	}

	// Invalid ISRC returns invalid_url RequestError.
	if _, err := downloader.ValidateRequest(context.Background(), "isrc:not-valid"); err == nil {
		t.Fatal("expected invalid ISRC error")
	} else {
		var reqErr *jobs.RequestError
		if !errors.As(err, &reqErr) || reqErr.Code != "invalid_url" {
			t.Fatalf("err = %v, want RequestError(invalid_url)", err)
		}
	}

	// Unmatched ISRC returns catalog_not_found RequestError satisfying applemusic.IsNotFound.
	if _, err := downloader.ValidateRequest(context.Background(), "isrc:XX0000000000"); err == nil {
		t.Fatal("expected unmatched ISRC error")
	} else {
		var reqErr *jobs.RequestError
		if !errors.As(err, &reqErr) || reqErr.Code != domain.SubmitCodeCatalogNotFound || !applemusic.IsNotFound(err) {
			t.Fatalf("err = %v, want catalog_not_found wrapping IsNotFound", err)
		}
	}

	// Transient upstream catalog failure is NOT wrapped as RequestError so submits stay retryable.
	failing := newTestDownloader(&Downloader{
		cfg:     config.Default(),
		catalog: fakeDownloaderCatalog{isrcErr: errors.New("upstream 503")},
		wrapper: fakeDownloaderWrapper{status: wrapper.Status{Ready: true, LoggedIn: true, Regions: []string{"cn"}}},
	})
	if _, err := failing.ValidateRequest(context.Background(), "isrc:TWK970300503"); err == nil {
		t.Fatal("expected upstream error")
	} else {
		var reqErr *jobs.RequestError
		if errors.As(err, &reqErr) {
			t.Fatalf("upstream error was misclassified as RequestError: %v", reqErr)
		}
	}
}

func TestDownloaderLowPressureTrackLookahead(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.MaxParallelDownloads = 1
	d := newTestDownloader(&Downloader{cfg: cfg})
	if got := d.trackLookaheadLimit(); got < 8 {
		t.Fatalf("default trackLookaheadLimit = %d, want >= 8", got)
	}
	d.SetLowPressure(true)
	if got := d.trackLookaheadLimit(); got != 1 {
		t.Fatalf("low-pressure trackLookaheadLimit (parallel=1) = %d, want 1", got)
	}
	d.cfg.Download.MaxParallelDownloads = 3
	if got := d.trackLookaheadLimit(); got != 3 {
		t.Fatalf("low-pressure trackLookaheadLimit (parallel=3) = %d, want 3", got)
	}
}
