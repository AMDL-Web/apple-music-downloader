package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
)

func TestLibraryMusicVideoRoutesAndDownloadsQuery(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	s := newServer(t, Deps{Config: config.NewStore(cfg)})
	h := s.Routes()
	ctx := context.Background()
	now := time.Now().UTC()

	// GET /downloads?type=music-video and resource_kind=music-video must return 200.
	rec := requestJSON(t, h, http.MethodGet, "/api/v1/downloads?type=music-video&resource_kind=music-video", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /downloads?type=music-video = %d %s, want 200", rec.Code, rec.Body)
	}

	// Seed a first-class music-video record and verify list, detail, summary, marks, pause/resume, reset, delete.
	if _, err := s.store.AddMusicVideo(ctx, db.MusicVideoAdd{
		ID:         "1558533900",
		Source:     domain.SourceManual,
		Storefront: "jp",
		Now:        now,
	}); err != nil {
		t.Fatalf("AddMusicVideo: %v", err)
	}
	if err := s.store.ApplyMusicVideoRead(ctx, db.MusicVideoRead{
		MusicVideo: domain.MusicVideo{
			ID:         "1558533900",
			Name:       "Never Gonna Give You Up",
			ArtistName: "Rick Astley",
			AlbumName:  "Whenever You Need Somebody",
			DurationMS: 213000,
		},
		Storefront: "jp",
		Now:        now.Add(time.Second),
	}); err != nil {
		t.Fatalf("ApplyMusicVideoRead: %v", err)
	}
	if err := s.store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceMusicVideo,
		OwnerID:   "1558533900",
		SongID:    "1558533900",
		Slot:      domain.SlotMain,
	}, db.FileOutcome{
		Path:         cfg.Download.DownloadsDir + "/music-videos/Rick Astley/Never Gonna Give You Up.m4v",
		Codec:        "h264",
		QualityLabel: "1080p",
		FileSize:     1024,
		Now:          now.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("MarkFileDone: %v", err)
	}

	// List endpoint.
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/music-videos?state=complete", "")
	var list struct {
		Items []struct {
			ID    string             `json:"id"`
			Name  string             `json:"name"`
			State domain.RecordState `json:"state"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || list.Total != 1 || list.Items[0].ID != "1558533900" {
		t.Fatalf("GET /library/music-videos = %d %s", rec.Code, rec.Body)
	}

	// Detail endpoint exposes the single music-video track with its main file slot.
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/music-videos/1558533900", "")
	var detail struct {
		ID     string `json:"id"`
		Tracks []struct {
			SongID string `json:"song_id"`
			Kind   string `json:"kind"`
			Files  []struct {
				Slot         string `json:"slot"`
				Codec        string `json:"codec"`
				QualityLabel string `json:"quality_label"`
			} `json:"files"`
		} `json:"tracks"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &detail) != nil ||
		len(detail.Tracks) != 1 || detail.Tracks[0].Kind != "music-video" ||
		len(detail.Tracks[0].Files) != 1 || detail.Tracks[0].Files[0].Codec != "h264" || detail.Tracks[0].Files[0].QualityLabel != "1080p" {
		t.Fatalf("GET /library/music-videos/1558533900 = %d %s", rec.Code, rec.Body)
	}

	// Summary includes music_videos counts.
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/summary", "")
	var summary struct {
		MusicVideos struct {
			Total  int                        `json:"total"`
			States map[domain.RecordState]int `json:"states"`
		} `json:"music_videos"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &summary) != nil ||
		summary.MusicVideos.Total != 1 || summary.MusicVideos.States[domain.RecordComplete] != 1 {
		t.Fatalf("GET /library/summary = %d %s", rec.Code, rec.Body)
	}

	// Persistent resourceMark works for applemusic.TypeVideo.
	mark := s.resourceMark(ctx, applemusic.TypeVideo, "1558533900")
	if mark == nil || mark.Kind != domain.ResourceMusicVideo || mark.State != domain.RecordComplete {
		t.Fatalf("resourceMark(music-video) = %+v, want complete music-video mark", mark)
	}

	// Reject additional audio codec slot requests on standalone music videos.
	if rec := requestJSON(t, h, http.MethodPost, "/api/v1/library/music-videos/1558533900/download", `{"codec":"alac"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /library/music-videos/1558533900/download with audio codec = %d %s, want 400", rec.Code, rec.Body)
	}

	// Pause, resume, delete routes accept music-videos.
	if rec := requestJSON(t, h, http.MethodPost, "/api/v1/library/music-videos/1558533900/pause", ""); rec.Code != http.StatusOK {
		t.Fatalf("POST /pause = %d %s", rec.Code, rec.Body)
	}
	if rec := requestJSON(t, h, http.MethodPost, "/api/v1/library/music-videos/1558533900/resume", ""); rec.Code != http.StatusOK {
		t.Fatalf("POST /resume = %d %s", rec.Code, rec.Body)
	}
	if rec := requestJSON(t, h, http.MethodDelete, "/api/v1/library/music-videos/1558533900", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /music-videos/1558533900 = %d %s", rec.Code, rec.Body)
	}
}

func TestLibraryMusicVideoDetailIncludesInAppleLibrary(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	al := &fakeAppleLibrary{in: map[string]map[string]bool{
		"music-videos": {"1558533900": true},
	}}
	s := newServer(t, Deps{Config: config.NewStore(cfg), AppleLibrary: al})
	h := s.Routes()
	ctx := context.Background()
	now := time.Now().UTC()

	for _, id := range []string{"1558533900", "1558533901"} {
		if _, err := s.store.AddMusicVideo(ctx, db.MusicVideoAdd{ID: id, Source: domain.SourceManual, Storefront: "jp", Now: now}); err != nil {
			t.Fatalf("AddMusicVideo(%s): %v", id, err)
		}
		if err := s.store.ApplyMusicVideoRead(ctx, db.MusicVideoRead{
			MusicVideo: domain.MusicVideo{ID: id, Name: "MV " + id, ArtistName: "Artist"},
			Storefront: "jp",
			Now:        now.Add(time.Second),
		}); err != nil {
			t.Fatalf("ApplyMusicVideoRead(%s): %v", id, err)
		}
	}

	readInApple := func(id string) *bool {
		t.Helper()
		rec := requestJSON(t, h, http.MethodGet, "/api/v1/library/music-videos/"+id, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /library/music-videos/%s = %d %s", id, rec.Code, rec.Body)
		}
		var out struct {
			InAppleLibrary *bool `json:"in_apple_library"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		return out.InAppleLibrary
	}

	if got := readInApple("1558533900"); got == nil || !*got {
		t.Fatalf("in_apple_library for synced MV = %v, want true", got)
	}
	if got := readInApple("1558533901"); got == nil || *got {
		t.Fatalf("in_apple_library for non-library MV = %v, want false", got)
	}

	// When the cache has no full read for music-videos, omit in_apple_library.
	al.in["music-videos"] = nil
	if got := readInApple("1558533900"); got != nil {
		t.Fatalf("in_apple_library without cached music-videos = %v, want omitted", *got)
	}
}

func TestDownloadDetailExposesItemQualityLabelAndRecordTrackExposesEmbeddedMVArtwork(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	s := newServer(t, Deps{Config: config.NewStore(cfg)})
	h := s.Routes()
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed an album containing a song and an embedded MV with distinct artwork.
	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-mv", Source: domain.SourceManual, WantedAll: true, Storefront: "us", Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{
			ID: "alb-mv", Name: "Mixed Album", ArtistName: "Artist",
			Artwork: domain.Artwork{URL: "https://example.test/{w}x{h}alb.jpg"},
		},
		Tracks: []domain.Track{
			{SongID: "s1", Kind: "song", TrackNumber: 1, SongNumber: 1, Name: "Audio Track"},
			{SongID: "mv1", Kind: "music-video", TrackNumber: 2, SongNumber: 2, Name: "Bonus Video", ArtworkURL: "https://example.test/{w}x{h}mv.jpg"},
		},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}

	// Verify GET /library/albums/{id} returns embedded MV artwork_url directly on recordTrack.
	rec := requestJSON(t, h, http.MethodGet, "/api/v1/library/albums/alb-mv", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /library/albums/alb-mv = %d %s", rec.Code, rec.Body)
	}
	var albDetail struct {
		Tracks []struct {
			SongID     string `json:"song_id"`
			Kind       string `json:"kind"`
			ArtworkURL string `json:"artwork_url"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &albDetail); err != nil {
		t.Fatal(err)
	}
	if len(albDetail.Tracks) != 2 || albDetail.Tracks[0].ArtworkURL != "" || albDetail.Tracks[1].ArtworkURL != "https://example.test/{w}x{h}mv.jpg" {
		t.Fatalf("album record tracks artwork = %+v", albDetail.Tracks)
	}

	// Seed a run with an item and finish its file slot with a quality label.
	if err := s.store.CreateJob(ctx, domain.Job{
		ID: "job_mv_ql", Input: "https://music.apple.com/us/album/mixed/alb-mv", Type: "album",
		Status: domain.JobCompleted, ResourceKind: domain.ResourceAlbum, ResourceID: "alb-mv",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateItem(ctx, domain.JobItem{
		ID: "item_mv1", JobID: "job_mv_ql", AdamID: "mv1", Kind: "music-video", Index: 1,
		Title: "Bonus Video", Status: domain.ItemCompleted, Codec: "hevc",
		Slot: domain.SlotMain, OwnerKind: domain.ResourceAlbum, OwnerID: "alb-mv",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb-mv", SongID: "mv1", Slot: domain.SlotMain,
	}, db.FileOutcome{
		Path:  cfg.Download.DownloadsDir + "/Artist/Mixed Album/02 Bonus Video.m4v",
		Codec: "hevc", QualityLabel: "2160p", FileSize: 2048, RunID: "job_mv_ql", Now: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	// GET /downloads/{id} exposes quality_label directly on JobItem.
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/downloads/job_mv_ql", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /downloads/job_mv_ql = %d %s", rec.Code, rec.Body)
	}
	var dlDetail struct {
		Items []struct {
			ID           string `json:"id"`
			Codec        string `json:"codec"`
			QualityLabel string `json:"quality_label"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dlDetail); err != nil {
		t.Fatal(err)
	}
	if len(dlDetail.Items) != 1 || dlDetail.Items[0].QualityLabel != "2160p" || dlDetail.Items[0].Codec != "hevc" {
		t.Fatalf("GET /downloads/job_mv_ql items = %+v, want quality_label=2160p codec=hevc", dlDetail.Items)
	}
}
