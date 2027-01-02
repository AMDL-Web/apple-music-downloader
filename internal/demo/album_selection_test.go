package demo

import (
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestAlbumSelectionExtendsOneRunAndKeepsDoneFiles(t *testing.T) {
	t.Parallel()
	b, c, clk := newDemo(t)
	a := albums[3]
	second, fifth := songID(a, 1), songID(a, 4)
	res, err := c.Submit(t.Context(), []string{a.url() + "?i=" + fifth, a.url() + "?i=" + second}, nil)
	if err != nil || res.Accepted != 2 || res.Results[0].Job.ID != res.Results[1].Job.ID {
		t.Fatalf("extend: %+v, %v", res, err)
	}
	id := res.Results[0].Job.ID
	d, err := c.Download(t.Context(), id)
	if err != nil || len(d.Items) != 2 || d.Job.TotalItems != 2 || d.Job.AlbumProgress.TracksWanted != 2 {
		t.Fatalf("items: %+v, %v", d, err)
	}
	run(b, clk, 10*time.Minute)
	res, err = c.Submit(t.Context(), []string{a.url()}, nil)
	if err != nil || res.Accepted != 1 {
		t.Fatal(res, err)
	}
	d, err = c.Download(t.Context(), res.Results[0].Job.ID)
	if err != nil || d.Job.AlbumProgress.TracksDone != 2 {
		t.Fatal(d, err)
	}
	for _, it := range d.Items {
		if it.AdamID == second || it.AdamID == fifth || it.Slot != domain.SlotMain {
			t.Fatalf("unexpected item %+v", it)
		}
	}
}

func TestFailedTrackResetKeepsSuccessfulMainSlots(t *testing.T) {
	t.Parallel()
	_, c, _ := newDemo(t)
	a := albums[1]
	j, err := c.ResetRecord(t.Context(), domain.ResourceAlbum, a.id, client.RecordReset{What: "audio", States: []domain.AudioState{domain.AudioFailed}})
	if err != nil || j == nil || j.TotalItems != len(a.tracks)-8 || j.AlbumProgress == nil || j.AlbumProgress.TracksDone != 8 {
		t.Fatalf("reset failed slots: %+v, %v", j, err)
	}
}

func TestAlbumTrackURLModeLeavesBareSongSelectionsNarrow(t *testing.T) {
	t.Parallel()
	b, c, _ := newDemo(t)
	b.mu.Lock()
	b.config["catalog"] = map[string]any{"album_track_url_mode": "album"}
	b.mu.Unlock()
	a := albums[3]
	id := songID(a, 3)
	res, err := c.Submit(t.Context(), []string{"https://music.apple.com/us/song/" + id}, nil)
	if err != nil || len(res.Results) != 1 || res.Results[0].Job == nil || res.Results[0].Job.TotalItems != 1 || res.Results[0].Job.AlbumProgress.WantedAll {
		t.Fatalf("bare song in album mode: %+v, %v", res, err)
	}
	first := res.Results[0].Job
	res, err = c.Submit(t.Context(), []string{a.url() + "?i=" + id}, nil)
	if err != nil || len(res.Results) != 1 || res.Results[0].Job == nil || res.Results[0].Job.ID != first.ID || res.Results[0].Job.TotalItems != len(a.tracks) || !res.Results[0].Job.AlbumProgress.WantedAll {
		t.Fatalf("album link in album mode: %+v, %v", res, err)
	}
}
