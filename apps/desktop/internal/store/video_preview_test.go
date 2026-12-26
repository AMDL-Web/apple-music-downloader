package store

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestOpenVideoPreviewForPreservesAccountEpochAndStorefront(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.Server.Accounts = []client.Account{
		{ID: "jp1", Region: "jp", Default: true, Enabled: true, State: client.AccountActive},
		{ID: "jp2", Region: "jp", Enabled: true, State: client.AccountActive},
	}

	j := s.OpenVideoPreviewFor(client.SearchHit{
		Type: "music-video", ID: "170000222", Name: "Clip", ArtistName: "Artist", ArtistID: "art-1", DurationMS: 215000,
	}, "jp2")
	if j == nil || !j.PreviewOnly || !j.RecordOnly {
		t.Fatalf("OpenVideoPreviewFor returned invalid job: %+v", j)
	}
	if j.PreviewAccount != "jp2" || j.Storefront != "jp" || j.PreviewDBEpoch != s.DBEpoch() {
		t.Fatalf("OpenVideoPreviewFor fields = (acct=%q sf=%q epoch=%d), want (jp2, jp, %d)", j.PreviewAccount, j.Storefront, j.PreviewDBEpoch, s.DBEpoch())
	}
	if !strings.Contains(j.ArtistURL, "/jp/artist/art-1") {
		t.Fatalf("ArtistURL = %q, want jp artist URL", j.ArtistURL)
	}

	// Opening from Search (empty account) must clear PreviewAccount.
	j2 := s.OpenVideoPreview(client.SearchHit{
		Type: "music-video", ID: "170000222", Name: "Clip",
		URL: "https://music.apple.com/us/music-video/clip/170000222",
	})
	if j2.PreviewAccount != "" || j2.Storefront != "us" {
		t.Fatalf("OpenVideoPreview leaked account/storefront: acct=%q sf=%q", j2.PreviewAccount, j2.Storefront)
	}
}

func TestAccountUsableAndBrowseOwner(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	if s.AccountsKnown() {
		t.Fatal("AccountsKnown should be false before accounts load")
	}
	if !s.AccountUsable("jp2") {
		t.Fatal("AccountUsable should allow before accounts load")
	}

	s.Server.Accounts = []client.Account{
		{ID: "jp1", Region: "jp", Default: true, Enabled: true, State: client.AccountActive},
		{ID: "jp2", Region: "jp", Enabled: true, State: client.AccountActive},
		{ID: "jp3", Region: "jp", Enabled: false, State: client.AccountActive},
		{ID: "us1", Region: "us", Enabled: true, State: client.AccountMissing},
	}
	if !s.AccountsKnown() {
		t.Fatal("AccountsKnown should be true once accounts load")
	}
	if !s.AccountUsable("jp2") || s.AccountUsable("jp3") || s.AccountUsable("us1") || s.AccountUsable("deleted") {
		t.Fatalf("AccountUsable unexpected results: jp2=%v jp3=%v us1=%v deleted=%v",
			s.AccountUsable("jp2"), s.AccountUsable("jp3"), s.AccountUsable("us1"), s.AccountUsable("deleted"))
	}
	if got := s.BrowseOwner("jp"); got != "jp1:jp" {
		t.Fatalf("BrowseOwner(jp) = %q, want jp1:jp", got)
	}

	// Signed out (explicit non-nil empty slice) invalidates all explicit accounts.
	s.Server.Accounts = []client.Account{}
	if s.AccountUsable("jp2") {
		t.Fatal("AccountUsable should be false after sign-out")
	}
}

func TestLoadVideoPreviewLookupAndDBEpochFence(t *testing.T) {
	t.Parallel()
	releaseSlow := make(chan struct{})
	slowStarted := make(chan struct{}, 1)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseSlow) }) })

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/lookup", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.URL, "/910"):
			_ = json.NewEncoder(w).Encode(client.Lookup{
				Input:      req.URL,
				Type:       "music-video",
				Storefront: "jp",
				ID:         "910",
				Title:      "Recovered MV",
				ArtistName: "YOASOBI",
				ArtistID:   "art-1",
				Genre:      "J-Pop",
				DurationMS: 215000,
			})
		case strings.Contains(req.URL, "/slow"):
			select {
			case slowStarted <- struct{}{}:
			default:
			}
			<-releaseSlow
			_ = json.NewEncoder(w).Encode(client.Lookup{
				Input:      req.URL,
				Type:       "music-video",
				Storefront: "jp",
				ID:         "slow",
				Title:      "Stale MV",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	s, settle := live(t, mux)
	var gotHit client.SearchHit
	var gotFound bool
	var done bool
	if !s.LoadVideoPreview("jp", "910", func(h client.SearchHit, ok bool) {
		gotHit, gotFound, done = h, ok, true
	}) {
		t.Fatal("LoadVideoPreview returned false when connected")
	}
	settle(func() bool { return done })
	if !gotFound || gotHit.ID != "910" || gotHit.Name != "Recovered MV" || gotHit.ArtistID != "art-1" || gotHit.DurationMS != 215000 {
		t.Fatalf("LoadVideoPreview(jp, 910) = (%+v, %v)", gotHit, gotFound)
	}
	if s.Job(videoPreviewJobID("910")) != nil {
		t.Fatal("LoadVideoPreview must not mutate s.byID before caller accepts")
	}

	// Database replacement (advanceDBEpoch via CursorReset snapshot) must fence stale lookup.
	var staleDone, staleFound bool
	if !s.LoadVideoPreview("jp", "slow", func(_ client.SearchHit, ok bool) {
		staleFound, staleDone = ok, true
	}) {
		t.Fatal("LoadVideoPreview(slow) returned false")
	}
	<-slowStarted
	s.applySnapshot(client.DownloadList{EventCursor: 1, Downloads: []domain.Job{}}, true, true)
	once.Do(func() { close(releaseSlow) })
	settle(func() bool { return staleDone })
	if staleFound {
		t.Fatal("LoadVideoPreview accepted response from pre-CursorReset DB epoch")
	}
}

func TestVideoPreviewPromotionAfterNavigation(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"feed", "recovery", "other-account", "other-storefront", "cursor-reset", "failed-submit"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			s, _ := newTestStore(t)
			h := client.SearchHit{Type: "music-video", ID: "910", Name: "Preview", URL: "https://music.apple.com/jp/music-video/910"}
			s.OpenDetail(s.OpenVideoPreviewFor(h, "jp2").ID)
			s.BeginVideoPreviewDownload(h.ID)
			s.CloseDetail()
			account := "jp2"
			switch stage {
			case "other-account":
				account = "jp1"
			case "other-storefront":
				h.URL = "https://music.apple.com/us/music-video/910"
			case "cursor-reset":
				s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
			case "failed-submit":
				s.clearVideoPreviewPromoting(h.ID)
			}
			s.OpenDetail(s.OpenVideoPreviewFor(h, account).ID)

			real := domain.Job{Type: "music-video", ID: "run", ResourceKind: domain.ResourceMusicVideo, ResourceID: h.ID, Status: domain.JobRunning}
			counts := domain.JobStatusCounts{Total: 1, Running: 1}
			if stage == "recovery" {
				s.ApplyRecoverySnapshot(client.DownloadList{EventCursor: 7, Total: 1, StatusCounts: counts, Downloads: []domain.Job{real}})
			} else {
				s.ApplyMessage(domain.DownloadFeedMessage{Type: "download_upserted", EventID: 7, StatusCounts: counts, Job: &real})
			}
			if stage == "feed" || stage == "recovery" {
				if s.Detail() == nil || s.DetailID != real.ID || s.Job(videoPreviewJobID(h.ID)) != nil {
					t.Fatalf("preview did not hand off to the active run: %q", s.DetailID)
				}
			} else if s.Detail() == nil || !s.Detail().PreviewOnly || s.Detail().PreviewPromoting {
				t.Fatalf("unrelated preview inherited pending download: %q", s.DetailID)
			}
		})
	}
}
