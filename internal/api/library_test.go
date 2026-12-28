package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/alacrepair"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/media"
	"amdl/internal/testwait"
	"amdl/internal/upgrade"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// The record routes read what the store keeps, add through the submit path
// with its statuses, and refuse a bad scope, kind or downloads dir with the
// documented codes.
func TestLibraryRoutesServeRecords(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.DownloadsDir = filepath.Join(t.TempDir(), "not-there")
	s := newServer(t, Deps{Config: config.NewStore(cfg)})
	h := s.Routes()
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}

	rec := requestJSON(t, h, http.MethodGet, "/api/v1/library/albums?flag=unresolved", "")
	var list struct {
		Items []struct {
			ID    string             `json:"id"`
			State domain.RecordState `json:"state"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || list.Total != 1 || list.Items[0].ID != "1" || list.Items[0].State != domain.RecordNone {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/albums/1", "")
	var detail struct {
		ID      string                `json:"id"`
		Sources []domain.RecordSource `json:"sources"`
		Tracks  []any                 `json:"tracks"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &detail) != nil || detail.ID != "1" || len(detail.Sources) != 1 || detail.Tracks == nil {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body)
	}

	// A second add of a record whose run is queued answers with that run.
	rec = requestJSON(t, h, http.MethodPost, "/api/v1/library/add", `{"urls":["album|cn|2"],"codecs":["aac"]}`)
	var batch domain.BatchSubmitResponse
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &batch) != nil || batch.Accepted != 1 {
		t.Fatalf("add = %d %s", rec.Code, rec.Body)
	}
	if r := batch.Results[0]; r.Resource == nil || r.Resource.ID != "2" || r.Job == nil || r.Job.ResourceID != "2" || r.Job.Trigger != domain.TriggerManual {
		t.Fatalf("add result = %+v", r)
	}
	if a, err := s.store.GetAlbum(ctx, "2"); err != nil || a.Overrides == nil || (*a.Overrides.QualityPriority)[0] != "aac" {
		t.Fatalf("codecs are not the record's overrides: %+v, %v", a.Overrides, err)
	}
	rec = requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/2/reset", `{"what":"audio"}`)
	assertErrorCode(t, rec, http.StatusConflict, CodeRunActive)

	// By activity, the record whose run was just queued comes first, and
	// every row and the detail carry the time.
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/albums?sort=activity", "")
	var byActivity struct {
		Items []struct {
			ID          string     `json:"id"`
			ActiveJobID string     `json:"active_job_id"`
			ActivityAt  *time.Time `json:"activity_at"`
		} `json:"items"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &byActivity) != nil || len(byActivity.Items) != 2 ||
		byActivity.Items[0].ID != "2" || byActivity.Items[0].ActiveJobID == "" || byActivity.Items[1].ActivityAt == nil ||
		!byActivity.Items[0].ActivityAt.After(*byActivity.Items[1].ActivityAt) {
		t.Fatalf("by activity = %d %s", rec.Code, rec.Body)
	}
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/albums/2", "")
	var withActivity struct {
		ActivityAt *time.Time `json:"activity_at"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &withActivity) != nil || withActivity.ActivityAt == nil ||
		!withActivity.ActivityAt.Equal(*byActivity.Items[0].ActivityAt) {
		t.Fatalf("detail activity = %d %s", rec.Code, rec.Body)
	}

	for _, tc := range []struct {
		method, path, body string
		status             int
		code               ErrorCode
	}{
		{http.MethodPost, "/api/v1/library/albums/1/reset", `{"what":"everything"}`, http.StatusBadRequest, CodeInvalidScope},
		{http.MethodPost, "/api/v1/library/albums/1/reset", `{"what":"lyrics","codecs":["alac"]}`, http.StatusBadRequest, CodeInvalidScope},
		{http.MethodPost, "/api/v1/library/reset", `{"what":"audio","filter":{}}`, http.StatusBadRequest, CodeInvalidScope},
		{http.MethodDelete, "/api/v1/library/songs/1", "", http.StatusNotFound, CodeResourceNotFound},
		{http.MethodGet, "/api/v1/library/albums/9", "", http.StatusNotFound, CodeResourceNotFound},
		{http.MethodPost, "/api/v1/library/albums/9/reset", `{"what":"audio"}`, http.StatusNotFound, CodeResourceNotFound},
		{http.MethodPost, "/api/v1/library/check", "", http.StatusServiceUnavailable, CodeDownloadsDirUnavailable},
		{http.MethodGet, "/api/v1/library/albums?flag=bogus", "", http.StatusBadRequest, CodeInvalidRequest},
		{http.MethodGet, "/api/v1/library/playlists?sort=recent", "", http.StatusBadRequest, CodeInvalidRequest},
	} {
		rec := requestJSON(t, h, tc.method, tc.path, tc.body)
		assertErrorCode(t, rec, tc.status, tc.code)
	}

	rec = requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/1/pause", "")
	var paused struct {
		Paused bool `json:"paused"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &paused) != nil || !paused.Paused {
		t.Fatalf("pause = %d %s", rec.Code, rec.Body)
	}
	rec = requestJSON(t, h, http.MethodDelete, "/api/v1/library/albums/1", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/check", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"check\":null}\n" {
		t.Fatalf("check before any = %d %q", rec.Code, rec.Body)
	}
}

// A client may first ask for its result after another check has started.
func TestLibraryCheckByID(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{})
	h := s.Routes()
	ctx := t.Context()
	now := time.Now().UTC()
	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	first, err := s.store.StartCheckRun(ctx, domain.CheckManual, "album:1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.FinishCheckRun(ctx, first.ID, 12, 2, "", now); err != nil {
		t.Fatal(err)
	}
	last, err := s.store.StartCheckRun(ctx, domain.CheckPatrol, domain.CheckScopeAll, now)
	if err != nil {
		t.Fatal(err)
	}
	get := func(query string) *httptest.ResponseRecorder {
		return requestJSON(t, h, http.MethodGet, "/api/v1/library/check"+query, "")
	}
	read := func(query string) *domain.CheckRun {
		t.Helper()
		rec := get(query)
		var out struct{ Check *domain.CheckRun }
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Check == nil {
			t.Fatalf("GET %q = %d %s", query, rec.Code, rec.Body)
		}
		return out.Check
	}
	query := fmt.Sprintf("?check_id=%d", first.ID)
	if c := read(query); c.ID != first.ID || c.Checked != 12 || c.Missing != 2 || c.FinishedAt == nil {
		t.Errorf("first check = %+v", c)
	}
	// An unfinished row left by a stopped server has no finish time.
	for _, q := range []string{"", fmt.Sprintf("?check_id=%d", last.ID)} {
		if c := read(q); c.ID != last.ID || c.AbortedReason != domain.CheckAbortedInterrupted || c.FinishedAt != nil {
			t.Errorf("last check = %+v", c)
		}
	}
	for _, id := range []string{"", "0", "-1", "x", "9223372036854775808", "1&check_id=2"} {
		assertErrorCode(t, get("?check_id="+id), http.StatusBadRequest, CodeInvalidRequest)
	}
	assertErrorCode(t, get("?check_id=999"), http.StatusNotFound, CodeResourceNotFound)
	if _, err := s.store.DeleteRecord(ctx, domain.ResourceAlbum, "1", now); err != nil {
		t.Fatal(err)
	}
	assertErrorCode(t, get(query), http.StatusNotFound, CodeResourceNotFound)
}

// Removing a record removes its runs, each with a job_deleted tombstone the
// feeds pass on, and leaves other records' runs alone.
func TestDeletingARecordDeletesItsRuns(t *testing.T) {
	t.Parallel()
	server := newServer(t, Deps{})
	ctx := context.Background()
	now := time.Now().UTC()
	for _, id := range []string{"7", "8"} {
		if _, err := server.store.AddAlbum(ctx, db.AlbumAdd{ID: id, WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
	}
	runs := []domain.Job{
		{ID: "run_done", Input: "album|jp|7", Type: "album", CanonicalKey: "album:7:a", Status: domain.JobCompleted, ResourceKind: domain.ResourceAlbum, ResourceID: "7"},
		{ID: "run_failed", Input: "album|jp|7", Type: "album", CanonicalKey: "album:7:b", Status: domain.JobFailed, ResourceKind: domain.ResourceAlbum, ResourceID: "7"},
		{ID: "run_other", Input: "album|jp|8", Type: "album", CanonicalKey: "album:8", Status: domain.JobCompleted, ResourceKind: domain.ResourceAlbum, ResourceID: "8"},
	}
	for _, run := range runs {
		if err := server.store.CreateJob(ctx, run); err != nil {
			t.Fatal(err)
		}
	}

	rec := requestJSON(t, server.Routes(), http.MethodDelete, "/api/v1/library/albums/7", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	for _, id := range []string{"run_done", "run_failed"} {
		if _, err := server.store.GetJob(ctx, id); err == nil {
			t.Errorf("%s outlived its record", id)
		}
		events, err := server.store.ListEventsAfterLimit(ctx, id, 0, 0)
		if err != nil || len(events) != 1 || events[0].Type != domain.EventJobDeleted {
			t.Errorf("events of %s = %v (%v), want one delete tombstone", id, events, err)
		}
	}
	if _, err := server.store.GetJob(ctx, "run_other"); err != nil {
		t.Errorf("another record's run went too: %v", err)
	}
}

// The pending adds list by state; a failed one is read again by retry, which
// answers it pending with its attempts and error cleared; delete drops it;
// both answer 404 resource_not_found for an id that is no add (or no number).
func TestPendingAddRoutes(t *testing.T) {
	t.Parallel()
	server := newServer(t, Deps{})
	h := server.Routes()
	ctx := context.Background()
	now := time.Now().UTC()
	song, err := server.store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "1001", AlbumHint: "2002", Source: domain.SourceManual, AddedAt: now, Storefront: "jp"})
	if err != nil {
		t.Fatal(err)
	}
	artist, err := server.store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: "3003", Include: "albums", Source: domain.SourceManual, AddedAt: now.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.store.RecordPendingFailure(ctx, artist.ID, "catalog read failed: 503", true); err != nil {
		t.Fatal(err)
	}

	list := func(query string) []domain.PendingAdd {
		t.Helper()
		rec := requestJSON(t, h, http.MethodGet, "/api/v1/library/pending"+query, "")
		var body struct {
			Items []domain.PendingAdd `json:"items"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			t.Fatalf("GET /library/pending%s = %d %s", query, rec.Code, rec.Body)
		}
		return body.Items
	}
	ids := func(items []domain.PendingAdd) []int64 {
		var out []int64
		for _, p := range items {
			out = append(out, p.ID)
		}
		return out
	}
	if got := list(""); len(got) != 2 {
		t.Fatalf("every add = %+v, want the song and the artist", got)
	}
	if got := list("?state=pending"); len(got) != 1 || got[0].ID != song.ID || got[0].AlbumHint != "2002" || got[0].Storefront != "jp" {
		t.Fatalf("pending adds = %+v, want the song with its album hint and storefront", got)
	}
	failed := list("?state=failed")
	if len(failed) != 1 || failed[0].ID != artist.ID || failed[0].State != domain.PendingAddFailed || failed[0].Attempts != 1 || failed[0].LastError == "" {
		t.Fatalf("failed adds = %+v, want the artist with its attempt and error", failed)
	}
	assertErrorCode(t, requestJSON(t, h, http.MethodGet, "/api/v1/library/pending?state=done", ""), http.StatusBadRequest, CodeInvalidRequest)

	retryPath := fmt.Sprintf("/api/v1/library/pending/%d/retry", artist.ID)
	rec := requestJSON(t, h, http.MethodPost, retryPath, "")
	var retried domain.PendingAdd
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &retried) != nil ||
		retried.ID != artist.ID || retried.State != domain.PendingAddPending || retried.Attempts != 0 || retried.LastError != "" || retried.Include != "albums" {
		t.Fatalf("retry = %d %s, want the artist pending again", rec.Code, rec.Body)
	}
	if got := ids(list("?state=failed")); len(got) != 0 {
		t.Fatalf("failed adds after the retry = %v", got)
	}

	rec = requestJSON(t, h, http.MethodDelete, fmt.Sprintf("/api/v1/library/pending/%d", song.ID), "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("delete = %d %q, want 204 and no body", rec.Code, rec.Body)
	}
	if got := ids(list("")); len(got) != 1 || got[0] != artist.ID {
		t.Fatalf("adds after the delete = %v, want only the artist", got)
	}

	for _, tc := range []struct{ method, path string }{
		{http.MethodDelete, fmt.Sprintf("/api/v1/library/pending/%d", song.ID)},
		{http.MethodPost, fmt.Sprintf("/api/v1/library/pending/%d/retry", song.ID)},
		{http.MethodDelete, "/api/v1/library/pending/abc"},
		{http.MethodPost, "/api/v1/library/pending/abc/retry"},
	} {
		assertErrorCode(t, requestJSON(t, h, tc.method, tc.path, ""), http.StatusNotFound, CodeResourceNotFound)
	}

	// A store that fails answers store_error, not an empty list or a 404.
	if err := server.store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/library/pending"},
		{http.MethodDelete, fmt.Sprintf("/api/v1/library/pending/%d", artist.ID)},
		{http.MethodPost, retryPath},
	} {
		assertErrorCode(t, requestJSON(t, h, tc.method, tc.path, ""), http.StatusInternalServerError, CodeStoreError)
	}
}

func TestLibraryDownloadValidationErrors(t *testing.T) {
	t.Parallel()
	server := newServer(t, Deps{})
	h := server.Routes()
	if _, err := server.store.AddAlbum(context.Background(), db.AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceManual, Now: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, body string
		status     int
		code       ErrorCode
	}{
		{"/api/v1/library/albums/1/download", `{"codec":"mp3"}`, http.StatusBadRequest, CodeInvalidRequest},
		{"/api/v1/library/albums/1/download", `{"codec":`, http.StatusBadRequest, CodeInvalidJSON},
		{"/api/v1/library/albums/9/download", "", http.StatusNotFound, CodeResourceNotFound},
	} {
		assertErrorCode(t, requestJSON(t, h, http.MethodPost, tc.path, tc.body), tc.status, tc.code)
	}
}

func TestLibraryRepairALACGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	// Disabled remote repair -> 409 feature_unavailable.
	sOff := newServer(t, Deps{})
	assertErrorCode(t, requestJSON(t, sOff.Routes(), http.MethodPost, "/api/v1/library/albums/1/repair-alac", ""), http.StatusConflict, CodeFeatureUnavailable)

	// Enabled remote repair with valid public HTTPS endpoint.
	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.CheckIntegrity = true
	cfg.Download.ALACRepairRemoteEnabled = true
	cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
	s := newServer(t, Deps{Config: config.NewStore(cfg)})
	h := s.Routes()

	// Missing album -> 404 resource_not_found.
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/999/repair-alac", ""), http.StatusNotFound, CodeResourceNotFound)

	// Active run on album -> 409 run_active.
	rec := requestJSON(t, h, http.MethodPost, "/api/v1/library/add", `{"urls":["album|jp|42"]}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("add = %d %s", rec.Code, rec.Body)
	}
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/42/repair-alac", ""), http.StatusConflict, CodeRunActive)

	// Patched-only file (PatchedPackets>0, DamagedEscapeFrames==0) must be skipped
	// without clearing its DB damage record.
	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "7", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:      domain.Album{ID: "7", Name: "PatchedOnly", ArtistName: "Artist"},
		Tracks:     []domain.Track{{SongID: "s7", Name: "Track", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
		Storefront: "jp",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "7", SongID: "s7", Slot: "main"}
	if err := s.store.MarkFileDone(ctx, key, db.FileOutcome{
		Path: filepath.Join(cfg.Download.DownloadsDir, "track.m4a"), Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: 123,
		ALACDamage: &domain.ALACDamage{PatchedPackets: 1},
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	rec = requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/7/repair-alac", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("repair patched-only = %d %s", rec.Code, rec.Body)
	}
	var out repairRecordALACResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Repaired != 0 || out.Failed != 0 || len(out.Items) != 0 {
		t.Fatalf("patched-only response = %+v, want 0 items", out)
	}
	fAfter, err := s.store.GetFile(ctx, key)
	if err != nil || !fAfter.ALACDamage.HasDamage() || fAfter.ALACDamage.PatchedPackets != 1 {
		t.Fatalf("patched-only DB damage should remain intact, got %+v err=%v", fAfter.ALACDamage, err)
	}
}

func writeTestALACForAPIRepair(t *testing.T, path, isrc string, damaged bool) (truthL, truthR []int32) {
	t.Helper()
	const frameLen = 4096
	buildPkt := func(l, r []int32, corruptTail4 []byte) []byte {
		n := len(l)
		totalBits := 3 + 4 + 12 + 1 + 2 + 1 + n*2*16 + 3
		out := make([]byte, (totalBits+7)/8)
		pos := 0
		writeBits := func(v uint32, width int) {
			for i := width - 1; i >= 0; i-- {
				if (v>>uint(i))&1 != 0 {
					out[pos>>3] |= 1 << uint(7-(pos&7))
				}
				pos++
			}
		}
		writeBits(1, 3)
		writeBits(0, 4)
		writeBits(0, 12)
		writeBits(0, 1)
		writeBits(0, 2)
		writeBits(1, 1)
		for i := 0; i < n; i++ {
			writeBits(uint32(l[i])&0xffff, 16)
			writeBits(uint32(r[i])&0xffff, 16)
		}
		writeBits(7, 3)
		if len(corruptTail4) == 4 && len(out) >= 4 {
			copy(out[len(out)-4:], corruptTail4)
		}
		return out
	}
	pkts := make([][]byte, 3)
	for i := range 3 {
		l := make([]int32, frameLen)
		r := make([]int32, frameLen)
		for s := range frameLen {
			idx := i*frameLen + s
			l[s] = int32(((idx * 17) % 9000) - 4500)
			r[s] = int32(((idx * 23) % 9000) - 4500)
		}
		truthL = append(truthL, l...)
		truthR = append(truthR, r...)
		var tail []byte
		if damaged && i == 1 {
			tail = []byte{0x10, 0x40, 0x01, 0x00}
		}
		pkts[i] = buildPkt(l, r, tail)
	}
	box := func(typ string, payload []byte) []byte {
		b := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
		copy(b[4:8], typ)
		copy(b[8:], payload)
		return b
	}
	fullBox := func(typ string, ver byte, payload []byte) []byte {
		p := make([]byte, 4+len(payload))
		p[0] = ver
		copy(p[4:], payload)
		return box(typ, p)
	}
	ftyp := box("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42isom"))
	cookie := make([]byte, 24)
	binary.BigEndian.PutUint32(cookie[0:4], uint32(frameLen))
	cookie[5] = 16
	cookie[6] = 40
	cookie[7] = 10
	cookie[8] = 14
	cookie[9] = 2
	binary.BigEndian.PutUint32(cookie[20:24], 44100)
	alacCfg := fullBox("alac", 0, cookie)
	entry := make([]byte, 28)
	binary.BigEndian.PutUint16(entry[6:8], 1)
	binary.BigEndian.PutUint16(entry[16:18], 2)
	binary.BigEndian.PutUint16(entry[18:20], 16)
	binary.BigEndian.PutUint32(entry[24:28], 44100<<16)
	entry = append(entry, alacCfg...)
	stsdPayload := make([]byte, 4)
	binary.BigEndian.PutUint32(stsdPayload, 1)
	stsd := fullBox("stsd", 0, append(stsdPayload, box("alac", entry)...))
	sttsPayload := make([]byte, 12)
	binary.BigEndian.PutUint32(sttsPayload[0:4], 1)
	binary.BigEndian.PutUint32(sttsPayload[4:8], uint32(len(pkts)))
	binary.BigEndian.PutUint32(sttsPayload[8:12], uint32(frameLen))
	stts := fullBox("stts", 0, sttsPayload)
	stscPayload := make([]byte, 16)
	binary.BigEndian.PutUint32(stscPayload[0:4], 1)
	binary.BigEndian.PutUint32(stscPayload[4:8], 1)
	binary.BigEndian.PutUint32(stscPayload[8:12], uint32(len(pkts)))
	binary.BigEndian.PutUint32(stscPayload[12:16], 1)
	stsc := fullBox("stsc", 0, stscPayload)
	stszPayload := make([]byte, 8+len(pkts)*4)
	binary.BigEndian.PutUint32(stszPayload[4:8], uint32(len(pkts)))
	var mdatBody []byte
	for i, p := range pkts {
		binary.BigEndian.PutUint32(stszPayload[8+i*4:12+i*4], uint32(len(p)))
		mdatBody = append(mdatBody, p...)
	}
	stsz := fullBox("stsz", 0, stszPayload)
	buildMoov := func(off uint32) []byte {
		stcoPayload := make([]byte, 8)
		binary.BigEndian.PutUint32(stcoPayload[0:4], 1)
		binary.BigEndian.PutUint32(stcoPayload[4:8], off)
		stco := fullBox("stco", 0, stcoPayload)
		stbl := box("stbl", append(append(append(append(stsd, stts...), stsc...), stsz...), stco...))
		minf := box("minf", append(fullBox("smhd", 0, make([]byte, 4)), stbl...))
		hdlr := fullBox("hdlr", 0, append([]byte{0, 0, 0, 0, 's', 'o', 'u', 'n'}, make([]byte, 13)...))
		mdia := box("mdia", append(append(fullBox("mdhd", 0, make([]byte, 20)), hdlr...), minf...))
		return box("moov", append(fullBox("mvhd", 0, make([]byte, 96)), box("trak", mdia)...))
	}
	probeMoov := buildMoov(0)
	moov := buildMoov(uint32(len(ftyp) + len(probeMoov) + 8))
	raw := append(append(ftyp, moov...), box("mdat", mdatBody)...)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	custom := map[string]string{"ISRC": isrc}
	if damaged {
		custom["AlacBroken"] = "result=damaged; noEnd=1; frames=3; escapes=3; format=16/44100; bad=#1@0.093:noEnd; by=amdl"
	}
	if err := ammp4.WriteTags(t.Context(), path, ammp4.TrackTags{Title: filepath.Base(path), Custom: custom}, ammp4.TagWriteOptions{}); err != nil {
		t.Fatal(err)
	}
	return truthL, truthR
}

func startAPIMockRepairServer(t *testing.T, truthByISRC map[string][2][]int32, beforeRespond func(isrc string)) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChallengeNonce string `json:"challenge_nonce"`
			Track          struct {
				ISRC string `json:"isrc"`
			} `json:"track"`
			Frames []struct {
				Pkt0           int   `json:"pkt0"`
				TargetSample   int64 `json:"target_sample"`
				CtxLeft        int   `json:"ctx_left"`
				CtxRight       int   `json:"ctx_right"`
				CtxExcludedRel []int `json:"ctx_excluded_rel"`
			} `json:"frames"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if beforeRespond != nil {
			beforeRespond(req.Track.ISRC)
		}
		truth, ok := truthByISRC[req.Track.ISRC]
		if !ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"protocol_version": "v2", "status": "not_found"})
			return
		}
		nonce, _ := hex.DecodeString(req.ChallengeNonce)
		var patches []map[string]any
		for _, f := range req.Frames {
			excl := make(map[int]struct{}, len(f.CtxExcludedRel)+1)
			excl[0] = struct{}{}
			for _, rel := range f.CtxExcludedRel {
				excl[rel] = struct{}{}
			}
			var hdr [12]byte
			binary.LittleEndian.PutUint32(hdr[0:4], uint32(f.Pkt0))
			binary.LittleEndian.PutUint32(hdr[4:8], uint32(f.CtxLeft))
			binary.LittleEndian.PutUint32(hdr[8:12], uint32(f.CtxRight))
			h := sha256.New()
			h.Write(nonce)
			h.Write(hdr[:])
			var le4 [4]byte
			for rel := -f.CtxLeft; rel <= f.CtxRight; rel++ {
				if _, skip := excl[rel]; skip {
					continue
				}
				s := int(f.TargetSample) + rel
				binary.LittleEndian.PutUint32(le4[:], uint32(truth[0][s]))
				h.Write(le4[:])
				binary.LittleEndian.PutUint32(le4[:], uint32(truth[1][s]))
				h.Write(le4[:])
			}
			patches = append(patches, map[string]any{
				"pkt0": f.Pkt0, "target_sample": f.TargetSample,
				"l": truth[0][f.TargetSample], "r": truth[1][f.TargetSample],
				"proof_sha256": hex.EncodeToString(h.Sum(nil)),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"protocol_version": "v2",
			"request_id":       "req-api-ok",
			"status":           "matched",
			"patches":          patches,
		})
	}))
}

type blockingUpgradeTool struct {
	id      string
	entered chan struct{}
	release chan struct{}
}

func (b *blockingUpgradeTool) ID() string                      { return b.id }
func (b *blockingUpgradeTool) MinVersion() string              { return "2.5.0" }
func (b *blockingUpgradeTool) DefaultOptions() upgrade.Options { return upgrade.Options{} }
func (b *blockingUpgradeTool) Probe(ctx context.Context, _ upgrade.Options, _ func(upgrade.RunProgress)) (upgrade.ProbeSummary, error) {
	return upgrade.ProbeSummary{}, nil
}
func (b *blockingUpgradeTool) Run(ctx context.Context, _ upgrade.Options, _ func(upgrade.RunProgress)) (upgrade.RunSummary, error) {
	if b.entered != nil {
		close(b.entered)
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return upgrade.RunSummary{Cancelled: true}, ctx.Err()
	}
	return upgrade.RunSummary{}, nil
}

func TestLibraryRepairALACCoordinatesWithUpgradesAndReconcilesClean(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC()

	t.Run("refuses while upgrade run is active and blocks concurrent upgrade and migration", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		trackPath := filepath.Join(root, "01. Race.m4a")
		l1, r1 := writeTestALACForAPIRepair(t, trackPath, "JPTES2610001", true)

		reqEntered := make(chan struct{})
		releaseHTTP := make(chan struct{})
		var releaseHTTPOnce sync.Once
		unlockHTTP := func() { releaseHTTPOnce.Do(func() { close(releaseHTTP) }) }
		t.Cleanup(unlockHTTP)
		var enterOnce sync.Once
		srv := startAPIMockRepairServer(t, map[string][2][]int32{"JPTES2610001": {l1, r1}}, func(string) {
			enterOnce.Do(func() { close(reqEntered) })
			<-releaseHTTP
		})
		defer srv.Close()

		toolEntered := make(chan struct{})
		toolRelease := make(chan struct{})
		var releaseToolOnce sync.Once
		unlockTool := func() { releaseToolOnce.Do(func() { close(toolRelease) }) }
		t.Cleanup(unlockTool)
		mgr := upgrade.NewManager(nil, nil, &blockingUpgradeTool{
			id:      upgrade.ToolIDALACToFLAC,
			entered: toolEntered,
			release: toolRelease,
		})
		defer mgr.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
		s := newServer(t, Deps{Config: config.NewStore(cfg), Upgrades: mgr})
		s.alacRepairClientFactory = func(_ config.DownloadConfig) (*alacrepair.Client, error) {
			return alacrepair.NewClient(alacrepair.Config{
				Endpoint:          srv.URL,
				HTTPClient:        srv.Client(),
				SkipURLValidation: true,
			})
		}
		h := s.Routes()

		if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-race", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-race", Name: "Race", ArtistName: "Artist"},
			Tracks:     []domain.Track{{SongID: "s1", Name: "Track", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(trackPath)
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-race", SongID: "s1", Slot: domain.SlotMain}
		if err := s.store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		// 1. While an upgrade tool is running, repair-alac must return 409 run_active.
		if _, err := mgr.StartRun(upgrade.ToolIDALACToFLAC, upgrade.Options{}); err != nil {
			t.Fatalf("StartRun: %v", err)
		}
		<-toolEntered
		assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/alb-race/repair-alac", ""), http.StatusConflict, CodeRunActive)
		unlockTool()
		testwait.Until(t, 5*time.Second, "upgrade run finished", func() upgrade.ToolSnapshot {
			snap, _ := mgr.Get(upgrade.ToolIDALACToFLAC)
			return snap
		}, func(snap upgrade.ToolSnapshot) bool {
			return snap.State != upgrade.StateRunning
		})

		// 2. While repair-alac is in flight, both upgrade StartRun and MigrateALACToFLAC must be serialized.
		repairRec := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			repairRec <- requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/alb-race/repair-alac", "")
		}()
		select {
		case <-reqEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for repair-alac HTTP request")
		}

		if _, err := mgr.StartRun(upgrade.ToolIDALACToFLAC, upgrade.Options{}); err != upgrade.ErrBusy {
			unlockHTTP()
			<-repairRec
			t.Fatalf("mgr.StartRun during repair-alac = %v, want upgrade.ErrBusy", err)
		}
		assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/alb-race/repair-alac", ""), http.StatusConflict, CodeRunActive)

		migrateDone := make(chan error, 1)
		go func() {
			_, err := media.MigrateALACToFLAC(ctx, trackPath, media.ALACToFLACMigrateOptions{CompressionLevel: 5})
			migrateDone <- err
		}()
		select {
		case err := <-migrateDone:
			unlockHTTP()
			<-repairRec
			t.Fatalf("MigrateALACToFLAC bypassed repair-alac output lock (err=%v)", err)
		case <-time.After(50 * time.Millisecond):
		}

		unlockHTTP()
		rec := <-repairRec
		if rec.Code != http.StatusOK {
			t.Fatalf("repair-alac status = %d %s", rec.Code, rec.Body.String())
		}
		if err := <-migrateDone; err != nil {
			t.Fatalf("MigrateALACToFLAC after repair-alac: %v", err)
		}
		if _, err := os.Stat(trackPath); !os.IsNotExist(err) {
			t.Fatalf("deleted .m4a resurrected beside .flac (stat err=%v)", err)
		}
	})

	t.Run("reconciles stale DB damage when track on disk is already clean", func(t *testing.T) {
		t.Parallel()
		for _, markMode := range []string{config.ALACRepairRemoteMarkRepaired, config.ALACRepairRemoteMarkClear} {
			t.Run("mark_"+markMode, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				cleanPath := filepath.Join(root, "01. AlreadyClean.m4a")
				writeTestALACForAPIRepair(t, cleanPath, "JPTES2610002", false)
				if markMode == config.ALACRepairRemoteMarkRepaired {
					if err := ammp4.WriteTags(ctx, cleanPath, ammp4.TrackTags{
						Title: filepath.Base(cleanPath),
						Custom: map[string]string{
							"ISRC":         "JPTES2610002",
							"AlacRepaired": "result=repaired; repaired=1; frames=#1@0.093; verified=proof_sha256; via=repair.example.com; by=amdl",
						},
					}, ammp4.TagWriteOptions{}); err != nil {
						t.Fatal(err)
					}
				}

				deadSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					t.Error("unexpected remote HTTP call on already-clean file with stale FrameIndices")
					http.Error(w, "unexpected", http.StatusInternalServerError)
				}))
				deadURL, deadClient := deadSrv.URL, deadSrv.Client()
				deadSrv.Close() // Unreachable remote must still allow local reconciliation.

				cfg := config.Default()
				cfg.Download.DownloadsDir = root
				cfg.Download.ALACRepairRemoteEnabled = true
				cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
				cfg.Download.ALACRepairRemoteMark = markMode
				s := newServer(t, Deps{Config: config.NewStore(cfg)})
				s.alacRepairClientFactory = func(_ config.DownloadConfig) (*alacrepair.Client, error) {
					return alacrepair.NewClient(alacrepair.Config{
						Endpoint:          deadURL,
						HTTPClient:        deadClient,
						SkipURLValidation: true,
					})
				}
				h := s.Routes()

				if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-clean-api", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
					t.Fatal(err)
				}
				if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
					Album:      domain.Album{ID: "alb-clean-api", Name: "Clean", ArtistName: "Artist"},
					Tracks:     []domain.Track{{SongID: "s1", Name: "Track", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
					Storefront: "jp",
					Now:        now,
				}); err != nil {
					t.Fatal(err)
				}
				info, _ := os.Stat(cleanPath)
				key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-clean-api", SongID: "s1", Slot: domain.SlotMain}
				dmg := &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}}
				if markMode == config.ALACRepairRemoteMarkRepaired {
					dmg.PatchedPackets = 1
					dmg.Concealed = true
				}
				if err := s.store.MarkFileDone(ctx, key, db.FileOutcome{
					Path: cleanPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
					ALACDamage: dmg,
					Now:        now,
				}); err != nil {
					t.Fatal(err)
				}

				rec := requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/alb-clean-api/repair-alac", "")
				if rec.Code != http.StatusOK {
					t.Fatalf("repair-alac clean retry = %d %s", rec.Code, rec.Body.String())
				}
				fAfter, err := s.store.GetFile(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				if fAfter.ALACDamage.HasDamage() || fAfter.ALACDamage.HasEscapeDamage() {
					t.Fatalf("clean retry failed to reconcile stale DB alac_damage: %+v", fAfter.ALACDamage)
				}
				if markMode == config.ALACRepairRemoteMarkRepaired && !fAfter.ALACDamage.IsRemoteRepaired() {
					t.Fatalf("expected RemoteRepaired=true under mark=repaired, got %+v", fAfter.ALACDamage)
				}
				if markMode == config.ALACRepairRemoteMarkClear && fAfter.ALACDamage != nil {
					t.Fatalf("expected nil ALACDamage under mark=clear, got %+v", fAfter.ALACDamage)
				}
			})
		}
	})

	t.Run("preserves DB ALACDamage for unsupported mono 16-bit damaged ALAC in both mark modes", func(t *testing.T) {
		t.Parallel()
		for _, markMode := range []string{config.ALACRepairRemoteMarkRepaired, config.ALACRepairRemoteMarkClear} {
			t.Run("mark_"+markMode, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				monoPath := filepath.Join(root, "01. Mono16.m4a")
				writeMono16DamagedALACForAPIRepair(t, monoPath, "JPTES2610099")

				deadSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					t.Error("unexpected remote call for unsupported mono 16-bit ALAC")
					http.Error(w, "unexpected", http.StatusInternalServerError)
				}))
				defer deadSrv.Close()

				cfg := config.Default()
				cfg.Download.DownloadsDir = root
				cfg.Download.ALACRepairRemoteEnabled = true
				cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
				cfg.Download.ALACRepairRemoteMark = markMode
				s := newServer(t, Deps{Config: config.NewStore(cfg)})
				s.alacRepairClientFactory = func(_ config.DownloadConfig) (*alacrepair.Client, error) {
					return alacrepair.NewClient(alacrepair.Config{Endpoint: deadSrv.URL, HTTPClient: deadSrv.Client(), SkipURLValidation: true})
				}

				if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-mono-api", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
					t.Fatal(err)
				}
				if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
					Album:      domain.Album{ID: "alb-mono-api", Name: "Mono", ArtistName: "Artist"},
					Tracks:     []domain.Track{{SongID: "s1", Name: "Track", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
					Storefront: "jp",
					Now:        now,
				}); err != nil {
					t.Fatal(err)
				}
				info, _ := os.Stat(monoPath)
				key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-mono-api", SongID: "s1", Slot: domain.SlotMain}
				if err := s.store.MarkFileDone(ctx, key, db.FileOutcome{
					Path: monoPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
					ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
					Now:        now,
				}); err != nil {
					t.Fatal(err)
				}

				rec := requestJSON(t, s.Routes(), http.MethodPost, "/api/v1/library/albums/alb-mono-api/repair-alac", "")
				if rec.Code != http.StatusOK {
					t.Fatalf("repair-alac mono16 = %d %s", rec.Code, rec.Body.String())
				}
				var out repairRecordALACResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Fatal(err)
				}
				if out.Repaired != 0 || out.Skipped != 1 || out.Failed != 0 || len(out.Items) != 1 || out.Items[0].Status != "unsupported" {
					t.Fatalf("repair-alac mono16 response = %+v, want Skipped=1 status=unsupported", out)
				}
				fAfter, err := s.store.GetFile(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				if !fAfter.ALACDamage.HasEscapeDamage() || fAfter.ALACDamage.IsRemoteRepaired() {
					t.Fatalf("mono 16-bit DB ALACDamage was wiped under mark=%s: %+v", markMode, fAfter.ALACDamage)
				}
			})
		}
	})

	t.Run("skips stale CompletedAt version change detected inside LockOutputPath", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		track1 := filepath.Join(root, "01. Trigger.m4a")
		track2 := filepath.Join(root, "02. VersionConflict.m4a")
		l1, r1 := writeTestALACForAPIRepair(t, track1, "JPTES2610087", true)
		l2, r2 := writeTestALACForAPIRepair(t, track2, "JPTES2610088", true)
		t1 := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
		t2 := t1.Add(15 * time.Second)

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
		s := newServer(t, Deps{Config: config.NewStore(cfg)})

		if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-ver", WantedAll: true, Source: domain.SourceManual, Now: t1}); err != nil {
			t.Fatal(err)
		}
		if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: "alb-ver", Name: "Ver", ArtistName: "Artist"},
			Tracks: []domain.Track{
				{SongID: "s1", Name: "Trigger", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available},
				{SongID: "s2", Name: "Target", TrackNumber: 2, SongNumber: 2, Wanted: true, Availability: domain.Available},
			},
			Storefront: "jp",
			Now:        t1,
		}); err != nil {
			t.Fatal(err)
		}
		info1, _ := os.Stat(track1)
		info2, _ := os.Stat(track2)
		key1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-ver", SongID: "s1", Slot: domain.SlotMain}
		key2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-ver", SongID: "s2", Slot: domain.SlotMain}
		for _, tc := range []struct {
			key  domain.FileKey
			path string
			size int64
		}{
			{key1, track1, info1.Size()},
			{key2, track2, info2.Size()},
		} {
			if err := s.store.MarkFileDone(ctx, tc.key, db.FileOutcome{
				Path: tc.path, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: tc.size,
				ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
				Now:        t1,
			}); err != nil {
				t.Fatal(err)
			}
		}

		var track2Requested bool
		srv := startAPIMockRepairServer(t, map[string][2][]int32{
			"JPTES2610087": {l1, r1},
			"JPTES2610088": {l2, r2},
		}, func(isrc string) {
			if isrc == "JPTES2610087" {
				// DoneFiles already captured s2 at t1; bump s2's CompletedAt to t2
				// at the exact same path before repairRecordALAC locks s2.
				if err := s.store.MarkFileDone(ctx, key2, db.FileOutcome{
					Path: track2, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info2.Size(),
					ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 2, FrameIndices: []int{2, 3}},
					Now:        t2,
				}); err != nil {
					t.Errorf("MarkFileDone(s2 at t2): %v", err)
				}
			} else if isrc == "JPTES2610088" {
				track2Requested = true
			}
		})
		defer srv.Close()
		s.alacRepairClientFactory = func(_ config.DownloadConfig) (*alacrepair.Client, error) {
			return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
		}

		rec := requestJSON(t, s.Routes(), http.MethodPost, "/api/v1/library/albums/alb-ver/repair-alac", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("repair-alac stale version = %d %s", rec.Code, rec.Body.String())
		}
		var out repairRecordALACResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Repaired != 1 || out.Skipped != 1 || track2Requested {
			t.Fatalf("repair-alac stale version = %+v track2Requested=%v, want Repaired=1 Skipped=1 track2Requested=false", out, track2Requested)
		}
		fAfter, err := s.store.GetFile(ctx, key2)
		if err != nil || fAfter.ALACDamage == nil || fAfter.ALACDamage.DamagedEscapeFrames != 2 {
			t.Fatalf("newer CompletedAt DB record altered: %+v err=%v", fAfter.ALACDamage, err)
		}
	})

	t.Run("uses fresh post-lock ALACDamage snapshot rather than stale pre-lock snapshot", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		track1 := filepath.Join(root, "01. Trigger.m4a")
		track2 := filepath.Join(root, "02. FreshSnap.m4a")
		l1, r1 := writeTestALACForAPIRepair(t, track1, "JPTES2610089", true)
		// track2 has clean terminators and NO AlacBroken tag (simulating stealth
		// locally-patched damage whose FrameIndices are updated before s2 is locked).
		l2, r2 := writeTestALACForAPIRepair(t, track2, "JPTES2610090", false)
		t1 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
		s := newServer(t, Deps{Config: config.NewStore(cfg)})

		if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-fresh", WantedAll: true, Source: domain.SourceManual, Now: t1}); err != nil {
			t.Fatal(err)
		}
		if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: "alb-fresh", Name: "Fresh", ArtistName: "Artist"},
			Tracks: []domain.Track{
				{SongID: "s1", Name: "Trigger", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available},
				{SongID: "s2", Name: "FreshSnap", TrackNumber: 2, SongNumber: 2, Wanted: true, Availability: domain.Available},
			},
			Storefront: "jp",
			Now:        t1,
		}); err != nil {
			t.Fatal(err)
		}
		info1, _ := os.Stat(track1)
		info2, _ := os.Stat(track2)
		key1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-fresh", SongID: "s1", Slot: domain.SlotMain}
		key2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-fresh", SongID: "s2", Slot: domain.SlotMain}
		if err := s.store.MarkFileDone(ctx, key1, db.FileOutcome{
			Path: track1, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info1.Size(),
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
			Now:        t1,
		}); err != nil {
			t.Fatal(err)
		}
		// Pre-lock DB snapshot for s2 has no PatchedPackets and no FrameIndices.
		if err := s.store.MarkFileDone(ctx, key2, db.FileOutcome{
			Path: track2, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info2.Size(),
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1},
			Now:        t1,
		}); err != nil {
			t.Fatal(err)
		}
		doneSnap2, ok, err := s.store.GetDoneFile(ctx, key2)
		if err != nil || !ok {
			t.Fatalf("GetDoneFile: ok=%v err=%v", ok, err)
		}

		var track2Requested bool
		srv := startAPIMockRepairServer(t, map[string][2][]int32{
			"JPTES2610089": {l1, r1},
			"JPTES2610090": {l2, r2},
		}, func(isrc string) {
			if isrc == "JPTES2610089" {
				// DoneFiles already captured s2 without PatchedPackets/FrameIndices;
				// update s2's ALACDamage in place (same CompletedAt!) before s2 locks.
				updated, err := s.store.UpdateFileALACDamage(ctx, doneSnap2, &domain.ALACDamage{
					PatchedPackets:      1,
					DamagedEscapeFrames: 1,
					FrameIndices:        []int{2},
				}, info2.Size(), t1.Add(time.Second))
				if err != nil || !updated {
					t.Errorf("UpdateFileALACDamage(s2): updated=%v err=%v", updated, err)
				}
			} else if isrc == "JPTES2610090" {
				track2Requested = true
			}
		})
		defer srv.Close()
		s.alacRepairClientFactory = func(_ config.DownloadConfig) (*alacrepair.Client, error) {
			return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
		}

		rec := requestJSON(t, s.Routes(), http.MethodPost, "/api/v1/library/albums/alb-fresh/repair-alac", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("repair-alac fresh snap = %d %s", rec.Code, rec.Body.String())
		}
		var out repairRecordALACResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Repaired != 2 || !track2Requested {
			t.Fatalf("repair-alac used stale pre-lock ALACDamage instead of fresh snapshot: out=%+v track2Requested=%v", out, track2Requested)
		}
		fAfter, err := s.store.GetFile(ctx, key2)
		if err != nil || !fAfter.ALACDamage.IsRemoteRepaired() || len(fAfter.ALACDamage.FrameIndices) != 1 {
			t.Fatalf("post-repair DB snapshot missing fresh FrameIndices: %+v err=%v", fAfter.ALACDamage, err)
		}
	})

	t.Run("stops before second track when active run appears mid-repair and detaches DB sync on cancel", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		track1 := filepath.Join(root, "01. First.m4a")
		track2 := filepath.Join(root, "02. Second.m4a")
		l1, r1 := writeTestALACForAPIRepair(t, track1, "JPTES2610011", true)
		l2, r2 := writeTestALACForAPIRepair(t, track2, "JPTES2610012", true)

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
		s := newServer(t, Deps{Config: config.NewStore(cfg)})

		var secondTrackRequested bool
		srv := startAPIMockRepairServer(t, map[string][2][]int32{
			"JPTES2610011": {l1, r1},
			"JPTES2610012": {l2, r2},
		}, func(isrc string) {
			if isrc == "JPTES2610011" {
				// Simulate a new download/reset run being queued while track 1 is in flight.
				_ = s.store.CreateJob(ctx, domain.Job{
					ID:           "job-mid-repair",
					Input:        "album|jp|alb-toctou",
					CanonicalKey: "album|jp|alb-toctou",
					ResourceKind: domain.ResourceAlbum,
					ResourceID:   "alb-toctou",
					Status:       domain.JobQueued,
					CreatedAt:    now,
					UpdatedAt:    now,
				})
			} else if isrc == "JPTES2610012" {
				secondTrackRequested = true
			}
		})
		defer srv.Close()
		s.alacRepairClientFactory = func(_ config.DownloadConfig) (*alacrepair.Client, error) {
			return alacrepair.NewClient(alacrepair.Config{
				Endpoint:          srv.URL,
				HTTPClient:        srv.Client(),
				SkipURLValidation: true,
			})
		}

		if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-toctou", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: "alb-toctou", Name: "TOCTOU", ArtistName: "Artist"},
			Tracks: []domain.Track{
				{SongID: "s1", Name: "First", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available},
				{SongID: "s2", Name: "Second", TrackNumber: 2, SongNumber: 2, Wanted: true, Availability: domain.Available},
			},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			song, path string
		}{{"s1", track1}, {"s2", track2}} {
			info, _ := os.Stat(tc.path)
			key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-toctou", SongID: tc.song, Slot: domain.SlotMain}
			if err := s.store.MarkFileDone(ctx, key, db.FileOutcome{
				Path: tc.path, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
				ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
				Now:        now,
			}); err != nil {
				t.Fatal(err)
			}
		}

		// Mid-batch active run must stop repair before track 2 is touched.
		assertErrorCode(t, requestJSON(t, s.Routes(), http.MethodPost, "/api/v1/library/albums/alb-toctou/repair-alac", ""), http.StatusConflict, CodeRunActive)
		if secondTrackRequested {
			t.Fatal("repairRecordALAC proceeded to track 2 after an active run started")
		}
		f1, err := s.store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-toctou", SongID: "s1", Slot: domain.SlotMain})
		if err != nil || !f1.ALACDamage.IsRemoteRepaired() {
			t.Fatalf("track 1 should have been synced before aborting on track 2: %+v err=%v", f1.ALACDamage, err)
		}

		// Detached DB sync: syncRepairedRecordFile with an already-cancelled ctx still updates DB.
		doneFiles, err := s.store.DoneFiles(ctx, domain.ResourceAlbum, "alb-toctou")
		if err != nil {
			t.Fatal(err)
		}
		var s2File db.DoneFile
		for _, df := range doneFiles {
			if df.Key.SongID == "s2" {
				s2File = df
			}
		}
		cancelledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if !s.syncRepairedRecordFile(cancelledCtx, domain.ResourceAlbum, "alb-toctou", s2File, alacrepair.RepairOutcome{
			Status:         "matched",
			RepairedFrames: 1,
			EndpointHost:   "repair.example.com",
		}, true, 12, nil) {
			t.Fatal("syncRepairedRecordFile failed under cancelled HTTP context")
		}
		f2, err := s.store.GetFile(ctx, s2File.Key)
		if err != nil || !f2.ALACDamage.IsRemoteRepaired() {
			t.Fatalf("track 2 DB sync did not persist under cancelled ctx: %+v err=%v", f2.ALACDamage, err)
		}
	})

	t.Run("partial 51-frame repair with 50 DB FrameIndices never stamps AlacRepaired or marks RemoteRepaired offline", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		trackPath := filepath.Join(root, "01. Partial51API.m4a")
		damagedPkts := make([]int, 51)
		dbFrameIndices := make([]int, 50)
		for i := range damagedPkts {
			pkt0 := 2*i + 1
			damagedPkts[i] = pkt0
			if i < len(dbFrameIndices) {
				dbFrameIndices[i] = pkt0 + 1
			}
		}
		truthL, truthR := writeStealthALACForAPIRepair(t, trackPath, "JPTES2610511", 103, damagedPkts)

		var remoteCalls atomic.Int32
		srv := startAPIMockRepairServer(t, map[string][2][]int32{"JPTES2610511": {truthL, truthR}}, func(string) {
			remoteCalls.Add(1)
		})
		defer srv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
		cfg.Download.ALACRepairRemoteMark = config.ALACRepairRemoteMarkRepaired
		s := newServer(t, Deps{Config: config.NewStore(cfg)})
		s.alacRepairClientFactory = func(_ config.DownloadConfig) (*alacrepair.Client, error) {
			return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
		}
		h := s.Routes()

		if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-p51-api", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-p51-api", Name: "P51", ArtistName: "Artist"},
			Tracks:     []domain.Track{{SongID: "s1", Name: "T", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(trackPath)
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-p51-api", SongID: "s1", Slot: domain.SlotMain}
		if err := s.store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{
				PatchedPackets:      51,
				DamagedEscapeFrames: 51,
				Concealed:           true,
				FrameIndices:        dbFrameIndices,
			},
			Now: now,
		}); err != nil {
			t.Fatal(err)
		}

		// Run 1: partial repair (50 of 51) MUST NOT stamp AlacRepaired and MUST preserve DB damage.
		rec1 := requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/alb-p51-api/repair-alac", "")
		if rec1.Code != http.StatusOK {
			t.Fatalf("repair-alac partial 51 = %d %s", rec1.Code, rec1.Body.String())
		}
		var out1 repairRecordALACResponse
		if err := json.Unmarshal(rec1.Body.Bytes(), &out1); err != nil {
			t.Fatal(err)
		}
		if out1.Repaired != 0 || out1.Skipped != 1 || out1.Failed != 0 || len(out1.Items) != 1 || out1.Items[0].Status != "unsupported" {
			t.Fatalf("Run 1 response = %+v, want Repaired=0 Skipped=1 Failed=0 status=unsupported", out1)
		}
		if remoteCalls.Load() != 1 {
			t.Fatalf("Run 1 remoteCalls = %d, want 1", remoteCalls.Load())
		}
		diskBytes, err := os.ReadFile(trackPath)
		if err != nil {
			t.Fatal(err)
		}
		tags, err := ammp4.ReadTags(bytes.NewReader(diskBytes), int64(len(diskBytes)))
		if err != nil {
			t.Fatal(err)
		}
		if tags.Custom["AlacRepaired"] != "" {
			t.Fatalf("partial repair stamped AlacRepaired on disk: %q", tags.Custom["AlacRepaired"])
		}
		fAfter1, err := s.store.GetFile(ctx, key)
		if err != nil || !fAfter1.ALACDamage.HasEscapeDamage() || fAfter1.ALACDamage.IsRemoteRepaired() || fAfter1.ALACDamage.DamagedEscapeFrames != 51 {
			t.Fatalf("Run 1 corrupted DB ALACDamage: %+v err=%v", fAfter1.ALACDamage, err)
		}

		// Run 2 (offline): MUST NOT mark DB RemoteRepaired: true and MUST preserve DB damage.
		srv.Close()
		rec2 := requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/alb-p51-api/repair-alac", "")
		if rec2.Code != http.StatusOK {
			t.Fatalf("repair-alac offline retry = %d %s", rec2.Code, rec2.Body.String())
		}
		var out2 repairRecordALACResponse
		if err := json.Unmarshal(rec2.Body.Bytes(), &out2); err != nil {
			t.Fatal(err)
		}
		if out2.Repaired != 0 || out2.Skipped != 0 || out2.Failed != 1 {
			t.Fatalf("Run 2 offline response = %+v, want Repaired=0 Skipped=0 Failed=1", out2)
		}
		fAfter2, err := s.store.GetFile(ctx, key)
		if err != nil || !fAfter2.ALACDamage.HasEscapeDamage() || fAfter2.ALACDamage.IsRemoteRepaired() || fAfter2.ALACDamage.DamagedEscapeFrames != 51 {
			t.Fatalf("Run 2 offline wrongly mutated DB ALACDamage: %+v err=%v", fAfter2.ALACDamage, err)
		}
	})

	t.Run("mark=clear stealth repair reconciles offline via receipt on repairRecordALAC", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		trackPath := filepath.Join(root, "01. StealthClearAPI.m4a")
		truthL, truthR := writeStealthALACForAPIRepair(t, trackPath, "JPTES2610601", 3, []int{1})

		srv := startAPIMockRepairServer(t, map[string][2][]int32{"JPTES2610601": {truthL, truthR}}, nil)
		defer srv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
		cfg.Download.ALACRepairRemoteMark = config.ALACRepairRemoteMarkClear
		s := newServer(t, Deps{Config: config.NewStore(cfg)})

		if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-sc-api", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-sc-api", Name: "StealthClear", ArtistName: "Artist"},
			Tracks:     []domain.Track{{SongID: "s1", Name: "T", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		infoBefore, _ := os.Stat(trackPath)
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-sc-api", SongID: "s1", Slot: domain.SlotMain}
		dmg := &domain.ALACDamage{PatchedPackets: 1, DamagedEscapeFrames: 1, Concealed: true, FrameIndices: []int{2}}
		if err := s.store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: infoBefore.Size(),
			ALACDamage: dmg,
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		// Simulate Run 1 applying exact repair on disk under mark=clear and persisting
		// the cryptographic receipt before a DB sync failure leaves DB damage stale.
		client, err := alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
		if err != nil {
			t.Fatal(err)
		}
		ch, _, err := upgrade.ExtractALACRepairChallengeWithReceipt(ctx, trackPath, dmg, s.store)
		if err != nil {
			t.Fatal(err)
		}
		outcome, err := client.RepairChallenge(ctx, trackPath, ch, alacrepair.TrackMetadata{}, ammp4.ALACExactRepairOptions{
			ClearAlacBroken: true,
			PreserveModTime: true,
		})
		if err != nil || outcome.Status != "matched" {
			t.Fatalf("RepairChallenge: outcome=%+v err=%v", outcome, err)
		}
		infoAfter, err := os.Stat(trackPath)
		if err != nil {
			t.Fatal(err)
		}
		upgrade.SaveALACRepairReceipt(ctx, s.store, trackPath, infoAfter, outcome)

		// Close remote before Run 2 via HTTP handler: MUST reconcile offline with
		// 0 remote calls and clear DB ALACDamage to nil.
		srv.Close()
		s.alacRepairClientFactory = func(_ config.DownloadConfig) (*alacrepair.Client, error) {
			return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
		}
		rec := requestJSON(t, s.Routes(), http.MethodPost, "/api/v1/library/albums/alb-sc-api/repair-alac", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("repair-alac mark=clear offline reconcile = %d %s", rec.Code, rec.Body.String())
		}
		var out repairRecordALACResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Repaired != 0 || out.Skipped != 1 || out.Failed != 0 {
			t.Fatalf("offline reconcile response = %+v, want Repaired=0 Skipped=1 Failed=0", out)
		}
		fAfter, err := s.store.GetFile(ctx, key)
		if err != nil || fAfter.ALACDamage != nil {
			t.Fatalf("expected DB ALACDamage == nil after offline mark=clear reconcile, got %+v err=%v", fAfter.ALACDamage, err)
		}
	})
}

func writeStealthALACForAPIRepair(t *testing.T, path, isrc string, numPkts int, damagedPkt0s []int) (truthL, truthR []int32) {
	t.Helper()
	const frameLen = 4096
	damaged := make(map[int]struct{}, len(damagedPkt0s))
	for _, p := range damagedPkt0s {
		damaged[p] = struct{}{}
	}
	buildStereoPkt := func(l, r []int32) []byte {
		n := len(l)
		totalBits := 3 + 4 + 12 + 1 + 2 + 1 + n*2*16 + 3
		out := make([]byte, (totalBits+7)/8)
		pos := 0
		writeBits := func(v uint32, width int) {
			for i := width - 1; i >= 0; i-- {
				if (v>>uint(i))&1 != 0 {
					out[pos>>3] |= 1 << uint(7-(pos&7))
				}
				pos++
			}
		}
		writeBits(1, 3)
		writeBits(0, 4)
		writeBits(0, 12)
		writeBits(0, 1)
		writeBits(0, 2)
		writeBits(1, 1)
		for i := 0; i < n; i++ {
			writeBits(uint32(l[i])&0xffff, 16)
			writeBits(uint32(r[i])&0xffff, 16)
		}
		writeBits(7, 3)
		return out
	}
	pkts := make([][]byte, numPkts)
	for i := 0; i < numPkts; i++ {
		l := make([]int32, frameLen)
		r := make([]int32, frameLen)
		for s := 0; s < frameLen; s++ {
			idx := i*frameLen + s
			l[s] = int32(((idx * 19) % 10000) - 5000)
			r[s] = int32(((idx * 29) % 10000) - 5000)
		}
		truthL = append(truthL, l...)
		truthR = append(truthR, r...)
		pktL := append([]int32(nil), l...)
		pktR := append([]int32(nil), r...)
		if _, ok := damaged[i]; ok {
			pktL[frameLen-1] ^= 0x3
			pktR[frameLen-1] ^= 0x5
		}
		pkts[i] = buildStereoPkt(pktL, pktR)
	}
	box := func(typ string, payload []byte) []byte {
		b := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
		copy(b[4:8], typ)
		copy(b[8:], payload)
		return b
	}
	fullBox := func(typ string, ver byte, payload []byte) []byte {
		p := make([]byte, 4+len(payload))
		p[0] = ver
		copy(p[4:], payload)
		return box(typ, p)
	}
	ftyp := box("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42isom"))
	cookie := make([]byte, 24)
	binary.BigEndian.PutUint32(cookie[0:4], frameLen)
	cookie[5] = 16
	cookie[6] = 40
	cookie[7] = 10
	cookie[8] = 14
	cookie[9] = 2
	binary.BigEndian.PutUint32(cookie[20:24], 44100)
	entry := make([]byte, 28)
	binary.BigEndian.PutUint16(entry[6:8], 1)
	binary.BigEndian.PutUint16(entry[16:18], 2)
	binary.BigEndian.PutUint16(entry[18:20], 16)
	binary.BigEndian.PutUint32(entry[24:28], 44100<<16)
	entry = append(entry, fullBox("alac", 0, cookie)...)
	stsd := fullBox("stsd", 0, append([]byte{0, 0, 0, 1}, box("alac", entry)...))
	sttsPayload := make([]byte, 12)
	binary.BigEndian.PutUint32(sttsPayload[0:4], 1)
	binary.BigEndian.PutUint32(sttsPayload[4:8], uint32(len(pkts)))
	binary.BigEndian.PutUint32(sttsPayload[8:12], frameLen)
	stts := fullBox("stts", 0, sttsPayload)
	stscPayload := make([]byte, 16)
	binary.BigEndian.PutUint32(stscPayload[0:4], 1)
	binary.BigEndian.PutUint32(stscPayload[4:8], 1)
	binary.BigEndian.PutUint32(stscPayload[8:12], uint32(len(pkts)))
	binary.BigEndian.PutUint32(stscPayload[12:16], 1)
	stsc := fullBox("stsc", 0, stscPayload)
	stszPayload := make([]byte, 8+len(pkts)*4)
	binary.BigEndian.PutUint32(stszPayload[4:8], uint32(len(pkts)))
	var mdatBody []byte
	for i, p := range pkts {
		binary.BigEndian.PutUint32(stszPayload[8+i*4:12+i*4], uint32(len(p)))
		mdatBody = append(mdatBody, p...)
	}
	stsz := fullBox("stsz", 0, stszPayload)
	buildMoov := func(off uint32) []byte {
		stcoPayload := make([]byte, 8)
		binary.BigEndian.PutUint32(stcoPayload[0:4], 1)
		binary.BigEndian.PutUint32(stcoPayload[4:8], off)
		stbl := box("stbl", append(append(append(append(stsd, stts...), stsc...), stsz...), fullBox("stco", 0, stcoPayload)...))
		minf := box("minf", append(fullBox("smhd", 0, make([]byte, 4)), stbl...))
		mdia := box("mdia", append(append(fullBox("mdhd", 0, make([]byte, 20)), fullBox("hdlr", 0, append([]byte{0, 0, 0, 0, 's', 'o', 'u', 'n'}, make([]byte, 13)...))...), minf...))
		return box("moov", append(fullBox("mvhd", 0, make([]byte, 96)), box("trak", mdia)...))
	}
	probeMoov := buildMoov(0)
	moov := buildMoov(uint32(len(ftyp) + len(probeMoov) + 8))
	raw := append(append(ftyp, moov...), box("mdat", mdatBody)...)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ammp4.WriteTags(t.Context(), path, ammp4.TrackTags{
		Title:  filepath.Base(path),
		Custom: map[string]string{"ISRC": isrc},
	}, ammp4.TagWriteOptions{}); err != nil {
		t.Fatal(err)
	}
	return truthL, truthR
}

func writeMono16DamagedALACForAPIRepair(t *testing.T, path, isrc string) {
	t.Helper()
	const frameLen = 4096
	buildMonoPkt := func(l []int32, corruptTail4 []byte) []byte {
		n := len(l)
		totalBits := 3 + 4 + 12 + 1 + 2 + 1 + n*16 + 3
		out := make([]byte, (totalBits+7)/8)
		pos := 0
		writeBits := func(v uint32, width int) {
			for i := width - 1; i >= 0; i-- {
				if (v>>uint(i))&1 != 0 {
					out[pos>>3] |= 1 << uint(7-(pos&7))
				}
				pos++
			}
		}
		writeBits(0, 3)
		writeBits(0, 4)
		writeBits(0, 12)
		writeBits(0, 1)
		writeBits(0, 2)
		writeBits(1, 1)
		for i := 0; i < n; i++ {
			writeBits(uint32(l[i])&0xffff, 16)
		}
		writeBits(7, 3)
		if len(corruptTail4) == 4 && len(out) >= 4 {
			copy(out[len(out)-4:], corruptTail4)
		}
		return out
	}
	pkts := make([][]byte, 3)
	for i := 0; i < 3; i++ {
		l := make([]int32, frameLen)
		for s := 0; s < frameLen; s++ {
			l[s] = int32((((i*frameLen + s) * 19) % 10000) - 5000)
		}
		var tail []byte
		if i == 1 {
			tail = []byte{0x10, 0x40, 0x01, 0x00}
		}
		pkts[i] = buildMonoPkt(l, tail)
	}
	box := func(typ string, payload []byte) []byte {
		b := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
		copy(b[4:8], typ)
		copy(b[8:], payload)
		return b
	}
	fullBox := func(typ string, ver byte, payload []byte) []byte {
		p := make([]byte, 4+len(payload))
		p[0] = ver
		copy(p[4:], payload)
		return box(typ, p)
	}
	ftyp := box("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42isom"))
	cookie := make([]byte, 24)
	binary.BigEndian.PutUint32(cookie[0:4], frameLen)
	cookie[5] = 16
	cookie[6] = 40
	cookie[7] = 10
	cookie[8] = 14
	cookie[9] = 1
	binary.BigEndian.PutUint32(cookie[20:24], 44100)
	entry := make([]byte, 28)
	binary.BigEndian.PutUint16(entry[6:8], 1)
	binary.BigEndian.PutUint16(entry[16:18], 1)
	binary.BigEndian.PutUint16(entry[18:20], 16)
	binary.BigEndian.PutUint32(entry[24:28], 44100<<16)
	entry = append(entry, fullBox("alac", 0, cookie)...)
	stsd := fullBox("stsd", 0, append([]byte{0, 0, 0, 1}, box("alac", entry)...))
	sttsPayload := make([]byte, 12)
	binary.BigEndian.PutUint32(sttsPayload[0:4], 1)
	binary.BigEndian.PutUint32(sttsPayload[4:8], uint32(len(pkts)))
	binary.BigEndian.PutUint32(sttsPayload[8:12], frameLen)
	stts := fullBox("stts", 0, sttsPayload)
	stscPayload := make([]byte, 16)
	binary.BigEndian.PutUint32(stscPayload[0:4], 1)
	binary.BigEndian.PutUint32(stscPayload[4:8], 1)
	binary.BigEndian.PutUint32(stscPayload[8:12], uint32(len(pkts)))
	binary.BigEndian.PutUint32(stscPayload[12:16], 1)
	stsc := fullBox("stsc", 0, stscPayload)
	stszPayload := make([]byte, 8+len(pkts)*4)
	binary.BigEndian.PutUint32(stszPayload[4:8], uint32(len(pkts)))
	var mdatBody []byte
	for i, p := range pkts {
		binary.BigEndian.PutUint32(stszPayload[8+i*4:12+i*4], uint32(len(p)))
		mdatBody = append(mdatBody, p...)
	}
	stsz := fullBox("stsz", 0, stszPayload)
	buildMoov := func(off uint32) []byte {
		stcoPayload := make([]byte, 8)
		binary.BigEndian.PutUint32(stcoPayload[0:4], 1)
		binary.BigEndian.PutUint32(stcoPayload[4:8], off)
		stbl := box("stbl", append(append(append(append(stsd, stts...), stsc...), stsz...), fullBox("stco", 0, stcoPayload)...))
		minf := box("minf", append(fullBox("smhd", 0, make([]byte, 4)), stbl...))
		mdia := box("mdia", append(append(fullBox("mdhd", 0, make([]byte, 20)), fullBox("hdlr", 0, append([]byte{0, 0, 0, 0, 's', 'o', 'u', 'n'}, make([]byte, 13)...))...), minf...))
		return box("moov", append(fullBox("mvhd", 0, make([]byte, 96)), box("trak", mdia)...))
	}
	probeMoov := buildMoov(0)
	moov := buildMoov(uint32(len(ftyp) + len(probeMoov) + 8))
	raw := append(append(ftyp, moov...), box("mdat", mdatBody)...)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ammp4.WriteTags(t.Context(), path, ammp4.TrackTags{
		Title: filepath.Base(path),
		Custom: map[string]string{
			"ISRC":       isrc,
			"AlacBroken": "result=damaged; noEnd=1; frames=3; escapes=3; format=16/44100; bad=#1@0.093:noEnd; by=amdl",
		},
	}, ammp4.TagWriteOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestResetRecordRefusesMainCodecCollidingWithSecondarySlot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	s := newServer(t, Deps{})
	h := s.Routes()

	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb1", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	mainKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
	if err := s.store.MarkFileDone(ctx, mainKey, db.FileOutcome{Path: "a/s1.m4a", Codec: "alac", FileSize: 1000, Now: now}); err != nil {
		t.Fatal(err)
	}
	aacKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: "aac"}
	if err := s.store.RequestSlot(ctx, aacKey, now); err != nil {
		t.Fatal(err)
	}
	if err := s.store.MarkFileDone(ctx, aacKey, db.FileOutcome{Path: "a/s1 [AAC].m4a", Codec: "aac", FileSize: 400, Now: now}); err != nil {
		t.Fatal(err)
	}

	rec := requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/alb1/reset", `{"what":"audio","slot":"main","codecs":["aac"]}`)
	assertErrorCode(t, rec, http.StatusConflict, CodeQualityPresent)

	// Bulk POST /api/v1/library/reset must also surface all-conflict as 400 invalid_scope
	// (strictly compliant with openapi.yaml) rather than silently returning 200 reset=0.
	bulkRec := requestJSON(t, h, http.MethodPost, "/api/v1/library/reset", `{"what":"audio","slot":"main","codecs":["aac"],"filter":{"state":["partial","complete","none"]}}`)
	assertErrorCode(t, bulkRec, http.StatusBadRequest, CodeInvalidScope)

	// Item 6 (R4 residual): Partial-conflict bulk reset resets eligible records
	// and reports skipped_conflict in the HTTP 200 JSON body (passing openapitest).
	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb2", SongIDs: []string{"s2"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb2", SongID: "s2", Slot: domain.SlotMain},
		db.FileOutcome{Path: "a/s2.m4a", Codec: "alac", FileSize: 1000, Now: now}); err != nil {
		t.Fatal(err)
	}
	partialRec := requestJSON(t, h, http.MethodPost, "/api/v1/library/reset", `{"what":"audio","slot":"main","codecs":["aac"],"filter":{"state":["partial","complete","none"]}}`)
	if partialRec.Code != http.StatusOK {
		t.Fatalf("partial bulk reset = %d %s", partialRec.Code, partialRec.Body.String())
	}
	var partialBody struct {
		Reset           int `json:"reset"`
		SkippedActive   int `json:"skipped_active"`
		SkippedConflict int `json:"skipped_conflict"`
	}
	if err := json.Unmarshal(partialRec.Body.Bytes(), &partialBody); err != nil {
		t.Fatal(err)
	}
	if partialBody.Reset != 1 || partialBody.SkippedActive != 0 || partialBody.SkippedConflict != 1 {
		t.Fatalf("partial bulk reset body = %+v, want reset=1 skipped_active=0 skipped_conflict=1", partialBody)
	}
}

func TestLibraryRecordAllSlotsAndQualityPriorityMatchResetScope(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.QualityPriority = []string{"alac", "aac"}
	s := newServer(t, Deps{Config: config.NewStore(cfg)})
	h := s.Routes()
	ctx := context.Background()
	now := time.Now().UTC()

	// Album with track s1 holding BOTH main (ALAC) + secondary (aac) slots,
	// plus track s2 holding main pinned to quality_priority=["aac"].
	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{
		ID: "alb-slots", SongIDs: []string{"s1", "s2"}, Source: domain.SourceManual, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "alb-slots", Name: "Multi Slot", ArtistName: "Band"},
		Tracks: []domain.Track{
			{SongID: "s1", DiscNumber: 1, TrackNumber: 1, Name: "Track 1"},
			{SongID: "s2", DiscNumber: 1, TrackNumber: 2, Name: "Track 2"},
		},
		Storefront: "jp",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	// Pin s2 main to ["aac"] while global priority is ["alac", "aac"].
	if _, err := s.store.ResetFiles(ctx, db.FileReset{
		Kind: domain.ResourceAlbum, ID: "alb-slots", SongIDs: []string{"s2"},
		Slot: domain.SlotMain, QualityPriority: []string{"aac"}, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-slots", SongID: "s1", Slot: domain.SlotMain},
		db.FileOutcome{Path: "a/01-alac.m4a", Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 1000, Now: now}); err != nil {
		t.Fatal(err)
	}
	secKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-slots", SongID: "s1", Slot: "aac"}
	if err := s.store.RequestSlot(ctx, secKey, now); err != nil {
		t.Fatal(err)
	}
	if err := s.store.MarkFileDone(ctx, secKey,
		db.FileOutcome{Path: "a/01-aac.m4a", Codec: "aac", Bitrate: 256, FileSize: 400, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-slots", SongID: "s2", Slot: domain.SlotMain},
		db.FileOutcome{Path: "a/02-aac.m4a", Codec: "aac", Bitrate: 256, FileSize: 400, Now: now}); err != nil {
		t.Fatal(err)
	}

	// OpenAPI-validated GET must return all 3 slots AND expose s2's quality_priority=["aac"].
	rec := requestJSON(t, h, http.MethodGet, "/api/v1/library/albums/alb-slots", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET album = %d %s", rec.Code, rec.Body.String())
	}
	var detail struct {
		Tracks []struct {
			SongID string `json:"song_id"`
			Files  []struct {
				Slot            string   `json:"slot"`
				Codec           string   `json:"codec"`
				QualityPriority []string `json:"quality_priority"`
			} `json:"files"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Tracks) != 2 || len(detail.Tracks[0].Files) != 2 || len(detail.Tracks[1].Files) != 1 {
		t.Fatalf("unexpected track file slots: %+v", detail.Tracks)
	}
	if got := detail.Tracks[1].Files[0].QualityPriority; len(got) != 1 || got[0] != "aac" {
		t.Fatalf("s2 main quality_priority = %v, want [aac]", got)
	}

	// Unscoped reset on s1 (no slot, no codecs) resets BOTH main and secondary aac (slots == 2).
	resetAll := requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/alb-slots/reset", `{"what":"audio","songs":["s1"]}`)
	if resetAll.Code != http.StatusOK {
		t.Fatalf("unscoped reset = %d %s", resetAll.Code, resetAll.Body.String())
	}
	var resetAllBody struct {
		Slots int64 `json:"slots"`
	}
	if err := json.Unmarshal(resetAll.Body.Bytes(), &resetAllBody); err != nil {
		t.Fatal(err)
	}
	if resetAllBody.Slots != 2 {
		t.Fatalf("unscoped reset slots = %d, want 2 (main + secondary aac)", resetAllBody.Slots)
	}
}
