package db

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"amdl/internal/domain"
)

// Use the same owner and song IDs for both kinds. The model keeps full rows,
// not counts: assertRollupsConsistent independently runs the full aggregate.
type libraryModel struct {
	album    map[string]domain.Track
	playlist map[string]domain.PlaylistTrack
	files    map[domain.FileKey]domain.File
	all      bool
}

func (m *libraryModel) check(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	assertRollupsConsistent(t, s)
	tracks, err := s.ListAlbumTracks(ctx, "r")
	must(t, err)
	playlist, err := s.ListPlaylistTracks(ctx, "r")
	must(t, err)
	if len(tracks) != len(m.album) || len(playlist) != len(m.playlist) {
		t.Fatalf("track counts: album %d/%d, playlist %d/%d", len(tracks), len(m.album), len(playlist), len(m.playlist))
	}
	for _, got := range tracks {
		if want := m.album[got.SongID]; got != want {
			t.Fatalf("album track %+v, want %+v", got, want)
		}
	}
	for _, got := range playlist {
		if want := m.playlist[got.SongID]; !reflect.DeepEqual(got, want) {
			t.Fatalf("playlist track %+v, want %+v", got, want)
		}
	}
	n := 0
	for _, kind := range []domain.ResourceKind{domain.ResourceAlbum, domain.ResourcePlaylist} {
		files, err := s.ListFiles(ctx, kind, "r")
		must(t, err)
		for _, got := range files {
			if want := m.files[got.FileKey]; !reflect.DeepEqual(got, want) {
				t.Fatalf("file %+v, want %+v", got, want)
			}
		}
		n += len(files)
	}
	if n != len(m.files) {
		t.Fatalf("got %d files, want %d", n, len(m.files))
	}
	if t.Failed() {
		t.FailNow()
	}
}

func (m *libraryModel) plan(key domain.FileKey, now time.Time) {
	if _, exists := m.files[key]; !exists {
		m.files[key] = domain.File{FileKey: key, AudioState: domain.AudioPending, UpdatedAt: now}
	}
}

func (m *libraryModel) refresh(t *testing.T, s *Store, kind domain.ResourceKind, songs []string, now time.Time) {
	t.Helper()
	if kind == domain.ResourceAlbum {
		read := albumRead("r", now, songs...)
		for id, tr := range m.album {
			tr.Availability = domain.Unavailable
			m.album[id] = tr
		}
		for i, tr := range read.Tracks {
			tr.ISRC, tr.ArtistName = "code-"+tr.SongID, "artist"
			tr.DurationMS, tr.HasLyrics = i+1000, i%2 == 0
			read.Tracks[i] = tr
			tr.AlbumID, tr.Kind, tr.ListPosition, tr.Availability = "r", "song", i+1, domain.Available
			tr.Wanted = m.all || m.album[tr.SongID].Wanted
			m.album[tr.SongID] = tr
			if tr.Wanted {
				m.plan(mainSlot(kind, "r", tr.SongID), now)
			}
		}
		must(t, s.ApplyAlbumRead(t.Context(), read))
		return
	}
	read := PlaylistRead{Playlist: domain.Playlist{ID: "r"}, Now: now}
	for id, tr := range m.playlist {
		if tr.RemovedAt == nil {
			tr.RemovedAt = &now
			m.playlist[id] = tr
		}
	}
	for i, id := range songs {
		tr := domain.PlaylistTrack{SongID: id, Kind: "song", Name: "song " + id, ArtistName: "artist", AlbumName: "album",
			DurationMS: 1000 + i, HasLyrics: i%2 == 0}
		if i%3 == 2 {
			tr.Position, tr.Availability = 10+i, domain.Unavailable
		}
		read.Tracks = append(read.Tracks, tr)
		tr.PlaylistID = "r"
		if tr.Availability == "" {
			tr.Position, tr.Availability = i+1, domain.Available
			m.plan(mainSlot(kind, "r", id), now)
		}
		m.playlist[id] = tr
	}
	must(t, s.ApplyPlaylistRead(t.Context(), read))
}

func TestRollupModel(t *testing.T) {
	t.Parallel()
	for _, seed := range []uint64{17, 466} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			runLibraryModel(t, seed)
		})
	}
}

func runLibraryModel(t *testing.T, seed uint64) {
	s, ctx := openStore(t), t.Context()
	rng := rand.New(rand.NewPCG(seed, 1))
	m := libraryModel{album: map[string]domain.Track{}, playlist: map[string]domain.PlaylistTrack{}, files: map[domain.FileKey]domain.File{}}
	now := time.Unix(1700000000, 0).UTC()
	const album, playlist = domain.ResourceAlbum, domain.ResourcePlaylist
	songs := []string{"1", "2", "3", "4", "5", "6"}
	step := func(name string, op func()) {
		t.Helper()
		now = now.Add(time.Second)
		t.Log(now, name)
		op()
		m.check(t, s)
	}
	add := func(id string) {
		step("want "+id, func() {
			_, err := s.AddAlbum(ctx, AlbumAdd{ID: "r", Source: domain.SourceManual, SongIDs: []string{id}, Now: now})
			must(t, err)
			tr, exists := m.album[id]
			if !exists {
				tr = domain.Track{AlbumID: "r", SongID: id, Kind: "song", Availability: domain.Available}
			}
			tr.Wanted = true
			m.album[id] = tr
			if tr.Availability == domain.Available {
				m.plan(mainSlot(album, "r", id), now)
			}
		})
	}
	add("1")
	step("add playlist", func() {
		_, err := s.AddPlaylist(ctx, PlaylistAdd{ID: "r", Source: domain.SourceManual, Now: now})
		must(t, err)
	})
	for _, kind := range []domain.ResourceKind{album, playlist} {
		step("read", func() { m.refresh(t, s, kind, songs[:4], now) })
	}
	add("2")
	done := func(k domain.FileKey) {
		step("done", func() {
			f := m.files[k]
			f.Path, f.Codec, f.FileSize = fmt.Sprintf("%s-%s-%s.m4a", k.OwnerKind, k.SongID, k.Slot), "alac", 100
			if k.Slot != domain.SlotMain {
				f.Codec = k.Slot
			}
			must(t, s.MarkFileDone(ctx, k, FileOutcome{Path: "/music/" + f.Path, Codec: f.Codec, FileSize: f.FileSize, Now: now}))
			completed := now
			f.AudioState, f.CompletedAt, f.UpdatedAt = domain.AudioDone, &completed, now
			f.Failures, f.NextAttemptAt, f.LastError = 0, nil, ""
			m.files[k] = f
		})
	}
	fail := func(k domain.FileKey) {
		step("fail", func() {
			_, err := s.MarkFileFailed(ctx, k, FileFailure{Error: "retry", GiveUpAfter: 3, Now: now})
			must(t, err)
			f := m.files[k]
			f.Failures++
			f.AudioState, f.LastError, f.NextAttemptAt, f.UpdatedAt = domain.AudioGivenUp, "retry", nil, now
			if f.Failures < 3 {
				next := now.Add([]time.Duration{30 * time.Minute, 2 * time.Hour}[f.Failures-1])
				f.AudioState, f.NextAttemptAt = domain.AudioFailed, &next
			}
			m.files[k] = f
		})
	}
	for _, kind := range []domain.ResourceKind{album, playlist} {
		k := mainSlot(kind, "r", "1")
		done(k)
		for _, slot := range []string{"aac-lc", "atmos"} {
			k.Slot = slot
			step("addon", func() {
				must(t, s.RequestSlot(ctx, k, now))
				m.plan(k, now)
			})
		}
		for range 3 {
			fail(k)
		}
	}
	// Pick from a stable key order so a failing seed is exactly reproducible.
	keys := func(doneOnly bool) []domain.FileKey {
		var out []domain.FileKey
		for _, kind := range []domain.ResourceKind{album, playlist} {
			for _, song := range songs {
				for _, slot := range []string{domain.SlotMain, "aac-lc", "atmos"} {
					k := domain.FileKey{OwnerKind: kind, OwnerID: "r", SongID: song, Slot: slot}
					if f, ok := m.files[k]; ok && (!doneOnly || f.AudioState == domain.AudioDone) {
						out = append(out, k)
					}
				}
			}
		}
		return out
	}
	for i := range 120 {
		if i == 20 {
			step("want all", func() {
				_, err := s.AddAlbum(ctx, AlbumAdd{ID: "r", Source: domain.SourceManual, WantedAll: true, Now: now})
				must(t, err)
				m.all = true
				for id, tr := range m.album {
					tr.Wanted = true
					m.album[id] = tr
					if tr.Availability == domain.Available {
						m.plan(mainSlot(album, "r", id), now)
					}
				}
			})
		}
		all := keys(false)
		k := all[rng.IntN(len(all))]
		switch op := rng.IntN(13); op {
		case 0, 1:
			order := slices.Clone(songs)
			rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			step("refresh", func() { m.refresh(t, s, k.OwnerKind, order[:rng.IntN(len(order)+1)], now) })
		case 2:
			fail(k)
		case 3:
			step("batch failure", func() {
				_, err := s.FailPendingOrRunningFiles(ctx, all, FileFailure{NonRetryable: true, Now: now})
				must(t, err)
				for key, f := range m.files {
					if f.AudioState == domain.AudioPending || f.AudioState == domain.AudioRunning {
						f.AudioState, f.UpdatedAt, f.NextAttemptAt, f.LastError = domain.AudioGivenUp, now, nil, ""
						f.Failures++
						m.files[key] = f
					}
				}
			})
		case 4:
			step("unavailable", func() {
				must(t, s.MarkFileUnavailable(ctx, k, "", now))
				f := m.files[k]
				f.AudioState, f.UpdatedAt, f.NextAttemptAt = domain.AudioUnavailable, now, nil
				m.files[k] = f
			})
		case 5:
			step("reset song", func() {
				_, err := s.ResetFiles(ctx, FileReset{Kind: k.OwnerKind, ID: "r", SongIDs: []string{k.SongID}, Now: now})
				must(t, err)
				for key, f := range m.files {
					if key.OwnerKind == k.OwnerKind && key.SongID == k.SongID {
						f.AudioState, f.UpdatedAt = domain.AudioPending, now
						f.Failures, f.NextAttemptAt, f.LastError = 0, nil, ""
						m.files[key] = f
					}
				}
			})
		case 6, 7, 8, 9:
			ready := keys(true)
			if len(ready) == 0 {
				done(k)
				continue
			}
			k = ready[rng.IntN(len(ready))]
			step([]string{"missing", "batch missing", "size", "migrate"}[op-6], func() {
				f := m.files[k]
				snapshots, err := s.DoneFiles(ctx, "", "")
				must(t, err)
				idx := slices.IndexFunc(snapshots, func(file DoneFile) bool { return file.Key == k })
				if idx < 0 {
					t.Fatalf("no snapshot for %+v", k)
				}
				switch op {
				case 6, 7:
					if op == 6 {
						_, err := s.MarkFileMissing(ctx, k, now)
						must(t, err)
						ready = []domain.FileKey{k}
					} else {
						_, err := s.MarkFilesMissing(ctx, snapshots, now)
						must(t, err)
					}
					checked := now
					for _, key := range ready {
						f := m.files[key]
						f.AudioState, f.CheckedAt, f.UpdatedAt = domain.AudioMissing, &checked, now
						m.files[key] = f
					}
					return
				case 8:
					f.FileSize++
					must(t, s.UpdateFileSize(ctx, snapshots[idx], f.FileSize, now))
				case 9:
					f.Path, f.Codec, f.FileSize = f.Path+".flac", "flac", 80
					_, err := s.UpdateFileMigrated(ctx, snapshots[idx], "/music/"+f.Path, f.Codec, f.FileSize, now)
					must(t, err)
				}
				f.UpdatedAt = now
				m.files[k] = f
			})
		case 10:
			step("claim", func() {
				f := m.files[k]
				if f.Path == "" {
					f.Path = fmt.Sprintf("%s-%s-%s.m4a", k.OwnerKind, k.SongID, k.Slot)
				}
				must(t, s.ClaimPath(ctx, k, "/music/"+f.Path, "", now))
				f.AudioState, f.UpdatedAt = domain.AudioRunning, now
				m.files[k] = f
			})
		default:
			done(k)
		}
	}
	for _, kind := range []domain.ResourceKind{album, playlist} {
		step("delete", func() {
			_, err := s.DeleteRecord(ctx, kind, "r", now)
			must(t, err)
			if kind == album {
				clear(m.album)
			} else {
				clear(m.playlist)
			}
			for k := range m.files {
				if k.OwnerKind == kind {
					delete(m.files, k)
				}
			}
		})
	}
}

// One iteration is a full playlist, not a repeated update to one hot row.
func BenchmarkMarkFileDonePlaylist5000(b *testing.B) {
	s, ctx := openTemplateStoreWith(b, Options{}), b.Context()
	stamp := now()
	_, err := s.AddPlaylist(ctx, PlaylistAdd{ID: "p", Now: stamp, Source: domain.SourceManual})
	if err != nil {
		b.Fatal(err)
	}
	read := PlaylistRead{Playlist: domain.Playlist{ID: "p"}, Now: stamp}
	for i := range 5000 {
		read.Tracks = append(read.Tracks, domain.PlaylistTrack{SongID: strconv.Itoa(i)})
	}
	if err := s.ApplyPlaylistRead(ctx, read); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		for _, tr := range read.Tracks {
			key := mainSlot(domain.ResourcePlaylist, "p", tr.SongID)
			if err := s.MarkFileDone(ctx, key, FileOutcome{Path: tr.SongID + ".m4a", Codec: "alac", Now: stamp}); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		if p, err := s.GetPlaylist(ctx, "p"); err != nil || p.TracksDone != len(read.Tracks) || p.State != domain.RecordComplete {
			b.Fatalf("finished playlist: %+v, %v", p.Rollup, err)
		}
		if _, err := s.ResetFiles(ctx, FileReset{Kind: domain.ResourcePlaylist, ID: "p", Now: stamp}); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}
