package store

import (
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestJobPreviewHintsHydrateBeforeBackendResolution(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	s := New(func(fn func()) { fn() }, nil)
	s.SetClock(func() time.Time { return now })

	albumArt := "https://cdn.test/album-100/{w}x{h}bb.jpg"
	songArt := "https://cdn.test/album-200/{w}x{h}bb.jpg"
	plArt := "https://cdn.test/playlist-300/{w}x{h}bb.jpg"

	// 1. Register preview hints before any backend event arrives (simulating
	// SSE job_queued / job_started racing ahead of the POST /downloads reply).
	s.RememberHitPreview(client.SearchHit{
		ID: "100", Type: "album", Name: "Glass Weather", ArtistName: "Echoes",
		URL: "https://music.apple.com/us/album/glass-weather/100", ArtworkURL: albumArt,
		ArtworkBgColor: "112233", ArtworkTextColor1: "ffffff",
	})
	s.RememberHitPreview(client.SearchHit{
		ID: "s201", Type: "song", Name: "Track One", AlbumName: "Second Album", AlbumID: "200",
		ArtistName: "Artist Two", URL: "https://music.apple.com/us/song/track-one/s201",
		ArtworkURL: songArt, ArtworkBgColor: "223344",
	})
	s.RememberHitPreview(client.SearchHit{
		ID: "pl.u-300", Type: "playlist", Name: "Night Drive", ArtistName: "Apple Music",
		URL: "https://music.apple.com/us/playlist/night-drive/pl.u-300", ArtworkURL: plArt,
	})
	// Artist hits must never pollute album jobs with artist portraits.
	s.RememberHitPreview(client.SearchHit{
		ID: "999", Type: "artist", Name: "Some Artist",
		URL: "https://music.apple.com/us/artist/some-artist/999", ArtworkURL: "https://cdn.test/artist/{w}x{h}bb.jpg",
	})

	// Album job arrives with empty metadata on job_queued, then empty again on job_started.
	queued := domain.Job{
		ID: "job-alb", Type: "album", Status: domain.JobQueued,
		ResourceKind: domain.ResourceAlbum, ResourceID: "100",
		Input: "https://music.apple.com/us/album/100", CreatedAt: now,
	}
	s.upsertChecked(queued, false)
	got := s.Job("job-alb")
	if got == nil || got.ArtworkURL != albumArt || got.Title != "Glass Weather" || got.ArtistName != "Echoes" || got.ArtworkBgColor != "112233" {
		t.Fatalf("queued album job not prefilled from hit: %+v", got)
	}

	startedAt := now.Add(time.Second)
	started := queued
	started.Status = domain.JobRunning
	started.StartedAt = &startedAt
	started.UpdatedAt = startedAt
	s.upsertChecked(started, false)
	got = s.Job("job-alb")
	if got.ArtworkURL != albumArt || got.Title != "Glass Weather" {
		t.Fatalf("running album job lost preview hint before resolve: %+v", got)
	}

	// Backend resolves authoritative metadata: backend fields must win.
	resolved := started
	resolved.Title = "Glass Weather (Deluxe)"
	resolved.ArtworkURL = "https://cdn.test/album-100-final/{w}x{h}bb.jpg"
	resolved.ArtworkBgColor = "445566"
	resolved.UpdatedAt = now.Add(2 * time.Second)
	s.upsertChecked(resolved, false)
	got = s.Job("job-alb")
	if got.Title != "Glass Weather (Deluxe)" || got.ArtworkURL != "https://cdn.test/album-100-final/{w}x{h}bb.jpg" || got.ArtworkBgColor != "445566" {
		t.Fatalf("authoritative backend metadata did not win: %+v", got)
	}

	// Song download creates an album job: must use AlbumName (never song title)
	// and match by AlbumID even when submitted via /song/{id}.
	s.upsertChecked(domain.Job{
		ID: "job-song-alb", Type: "album", Status: domain.JobRunning,
		ResourceKind: domain.ResourceAlbum, ResourceID: "200",
		Input: "https://music.apple.com/us/album/200", CreatedAt: now,
	}, false)
	gotSong := s.Job("job-song-alb")
	if gotSong == nil || gotSong.ArtworkURL != songArt || gotSong.Title != "Second Album" {
		t.Fatalf("song album job = (%q, %q), want (%q, %q)", gotSong.Title, gotSong.ArtworkURL, "Second Album", songArt)
	}

	// Playlist hint populates CuratorName rather than ArtistName.
	s.upsertChecked(domain.Job{
		ID: "job-pl", Type: "playlist", Status: domain.JobRunning,
		ResourceKind: domain.ResourcePlaylist, ResourceID: "pl.u-300",
		Input: "https://music.apple.com/us/playlist/pl.u-300", CreatedAt: now,
	}, false)
	gotPl := s.Job("job-pl")
	if gotPl == nil || gotPl.ArtworkURL != plArt || gotPl.CuratorName != "Apple Music" || gotPl.ArtistName != "" {
		t.Fatalf("playlist job = (art=%q curator=%q artist=%q), want (%q, %q, \"\")",
			gotPl.ArtworkURL, gotPl.CuratorName, gotPl.ArtistName, plArt, "Apple Music")
	}
}

func TestSubmitHitBindsJobPreviewWhenURLAndResourceLackAlbumID(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
		artURL := "https://cdn.test/song-album/{w}x{h}bb.jpg"
		songURL := "https://music.apple.com/us/song/lonely-track/777"

		s, th := liveInProc(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads" {
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
					Accepted: 1,
					Results: []domain.SubmitResult{{
						URL:    songURL,
						Status: domain.SubmitAccepted,
						Job: &domain.Job{
							ID: "job-777", Type: "album", Status: domain.JobQueued,
							ResourceKind: domain.ResourceAlbum, ResourceID: "alb-777",
							Input: "https://music.apple.com/us/album/alb-777", CreatedAt: now,
						},
					}},
				})
				return
			}
			http.NotFound(w, r)
		}))
		s.SetClock(func() time.Time { return now })

		s.SubmitHit(client.SearchHit{
			ID: "777", Type: "song", Name: "Lonely Track", AlbumName: "Parent Album",
			URL: songURL, ArtworkURL: artURL, ArtworkBgColor: "abcdef",
		}, nil)

		th.Until(func() bool { return s.Job("job-777") != nil })
		j := s.Job("job-777")
		if j.ArtworkURL != artURL || j.Title != "Parent Album" || j.ArtworkBgColor != "abcdef" {
			t.Fatalf("submitted job = (title=%q art=%q bg=%q), want (Parent Album, %q, abcdef)",
				j.Title, j.ArtworkURL, j.ArtworkBgColor, artURL)
		}
	})
}

func TestOmniboxSubmitPrefillsJobFromLookupMetadata(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
		albURL := "https://music.apple.com/us/album/blue-hour/555"
		artURL := "https://cdn.test/blue-hour/{w}x{h}bb.jpg"

		s, th := liveInProc(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /api/v1/lookup":
				testkit.Reply(w, http.StatusOK, client.Lookup{
					Input: albURL, Type: "album", Storefront: "us", ID: "555",
					Title: "Blue Hour", ArtistName: "Wave", ArtworkURL: artURL, ArtworkBgColor: "123456",
				})
			case "POST /api/v1/downloads":
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
					Accepted: 1,
					Results: []domain.SubmitResult{{
						URL:    albURL,
						Status: domain.SubmitAccepted,
						Job: &domain.Job{
							ID: "job-555", Type: "album", Status: domain.JobQueued,
							ResourceKind: domain.ResourceAlbum, ResourceID: "555",
							Input: albURL, CreatedAt: now,
						},
					}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		s.SetClock(func() time.Time { return now })

		s.SetOmniText(albURL)
		th.Until(func() bool { return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == LinkReady })
		s.Submit()
		th.Until(func() bool { return s.Job("job-555") != nil })
		j := s.Job("job-555")
		if j.ArtworkURL != artURL || j.Title != "Blue Hour" || j.ArtistName != "Wave" || j.ArtworkBgColor != "123456" {
			t.Fatalf("omnibox submitted job = %+v, want prefilled lookup metadata", j)
		}
	})
}

func TestAddAppleItemAndAddApplePrefillUnresolvedJobs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		albURL := "https://music.apple.com/jp/album/meisekiha/1783644603"
		albArt := "https://cdn.test/lib-alb/{w}x{h}bb.jpg"
		libPlURL := "https://music.apple.com/jp/playlist/p.my-mix"
		libPlArt := "https://blobstore.apple.com/private/cover?X-Amz-Signature=sig1"
		songURL := "https://music.apple.com/jp/song/haruhikage/9001"
		songArt := "https://cdn.test/lib-song/{w}x{h}bb.jpg"

		s, th := liveInProc(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v1/downloads" {
				http.NotFound(w, r)
				return
			}
			var req struct {
				URLs []string `json:"urls"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if len(req.URLs) == 0 {
				http.Error(w, "empty", http.StatusBadRequest)
				return
			}
			switch req.URLs[0] {
			case albURL:
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
					Accepted: 1,
					Results: []domain.SubmitResult{{
						URL:    albURL,
						Status: domain.SubmitAccepted,
						Job: &domain.Job{
							ID: "job-lib-alb", Type: "album", Status: domain.JobQueued,
							ResourceKind: domain.ResourceAlbum, ResourceID: "1783644603",
							Input: albURL, CreatedAt: now,
						},
					}},
				})
			case libPlURL:
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
					Accepted: 1,
					Results: []domain.SubmitResult{{
						URL:    libPlURL,
						Status: domain.SubmitAccepted,
						Job: &domain.Job{
							ID: "job-lib-pl", Type: "playlist", Status: domain.JobQueued,
							ResourceKind: domain.ResourcePlaylist, ResourceID: "p.my-mix",
							Input: libPlURL, CreatedAt: now,
						},
					}},
				})
			case songURL:
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
					Accepted: 1,
					Results: []domain.SubmitResult{{
						URL:    songURL,
						Status: domain.SubmitAccepted,
						Job: &domain.Job{
							ID: "job-lib-song", Type: "album", Status: domain.JobQueued,
							ResourceKind: domain.ResourceAlbum, ResourceID: "alb-9001",
							Input: "https://music.apple.com/jp/album/alb-9001", CreatedAt: now,
						},
					}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		s.SetClock(func() time.Time { return now })

		// 1. Library tile bottom-right button -> AddAppleItem (catalog album).
		s.AddAppleItem("albums", domain.AppleLibraryItem{
			ID: "l.abc", CatalogID: "1783644603", URL: albURL,
			Name: "迷跡波", ArtistName: "MyGO!!!!!", ArtworkURL: albArt,
		})
		th.Until(func() bool { return s.Job("job-lib-alb") != nil })
		if j := s.Job("job-lib-alb"); j.ArtworkURL != albArt || j.Title != "迷跡波" || j.ArtistName != "MyGO!!!!!" {
			t.Fatalf("library album job = %+v, want prefilled library metadata", j)
		}

		// 2. Library-only playlist (p.*) -> AddAppleItem.
		s.AddAppleItem("playlists", domain.AppleLibraryItem{
			ID: "p.my-mix", URL: libPlURL, Name: "Night Mix", ArtworkURL: libPlArt,
		})
		th.Until(func() bool { return s.Job("job-lib-pl") != nil })
		if j := s.Job("job-lib-pl"); j.ArtworkURL != libPlArt || j.Title != "Night Mix" {
			t.Fatalf("library playlist job = %+v, want prefilled playlist metadata", j)
		}

		// 3. Library song row -> AddApple (fallback lookup in Library.Apple.Items)
		// must use AlbumName rather than song title and bind via response job ID.
		s.Library.AppleKind = "songs"
		s.Library.Apple.Items = []domain.AppleLibraryItem{{
			ID: "i.9001", CatalogID: "9001", URL: songURL,
			Name: "春日影", AlbumName: "迷跡波", ArtistName: "MyGO!!!!!", ArtworkURL: songArt,
		}}
		s.AddApple(songURL, "春日影")
		th.Until(func() bool { return s.Job("job-lib-song") != nil })
		if j := s.Job("job-lib-song"); j.ArtworkURL != songArt || j.Title != "迷跡波" {
			t.Fatalf("library song job = (title=%q art=%q), want (迷跡波, %q)", j.Title, j.ArtworkURL, songArt)
		}
	})
}
