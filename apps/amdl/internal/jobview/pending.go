package jobview

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// DefaultPendingPoll is the polling cadence while waiting for a pending_adds
// entry to resolve into library records and jobs.
const DefaultPendingPoll = 250 * time.Millisecond

// PendingTrack identifies a pending_adds row returned by POST /api/v1/downloads.
type PendingTrack struct {
	URL       string
	PendingID int64
	Since     time.Time
}

// PendingOutcome is the resolution outcome of a pending add.
type PendingOutcome struct {
	PendingID         int64
	Kind              domain.PendingAddKind
	CatalogID         string
	JobID             string
	JobIDs            []string
	Resource          *domain.ResourceRef
	AlreadyDownloaded bool
	Failed            bool
	Error             string
	TimedOut          bool
}

// IsSongLink reports whether rawURL is a bare song or ISRC link that resolves
// to a single parent album record.
func IsSongLink(rawURL string) bool {
	if _, ok, err := applemusic.ParseISRC(strings.TrimSpace(rawURL)); ok && err == nil {
		return true
	}
	parsed, err := applemusic.ParseURL(strings.TrimSpace(rawURL), applemusic.AlbumTrackModeSong)
	return err == nil && parsed.Type == applemusic.TypeSong
}

// WaitPending polls GET /api/v1/library/pending until track.PendingID either
// fails or resolves, then locates the resulting library record and job(s) so
// CLI --wait/--watch and MCP start_download can follow them deterministically.
func WaitPending(ctx context.Context, c *client.Client, track PendingTrack, pollInterval time.Duration) (PendingOutcome, error) {
	if pollInterval <= 0 {
		pollInterval = DefaultPendingPoll
	}
	out := PendingOutcome{PendingID: track.PendingID}
	if parsed, err := applemusic.ParseURL(strings.TrimSpace(track.URL), applemusic.AlbumTrackModeSong); err == nil {
		switch parsed.Type {
		case applemusic.TypeSong:
			out.Kind, out.CatalogID = domain.PendingSong, parsed.ID
		case applemusic.TypeArtist:
			out.Kind, out.CatalogID = domain.PendingArtist, parsed.ID
		}
	}

	for {
		items, err := c.PendingAdds(ctx)
		if err != nil {
			if ctx.Err() != nil {
				out.TimedOut = true
				return out, ctx.Err()
			}
			return out, err
		}
		var found *domain.PendingAdd
		for i := range items {
			if items[i].ID == track.PendingID {
				found = &items[i]
				break
			}
		}
		if found == nil {
			break
		}
		if found.Kind != "" {
			out.Kind = found.Kind
		}
		if found.CatalogID != "" {
			out.CatalogID = found.CatalogID
		}
		if found.State == domain.PendingAddFailed {
			out.Failed = true
			out.Error = found.LastError
			if out.Error == "" {
				out.Error = "pending add could not be resolved"
			}
			return out, nil
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			out.TimedOut = true
			return out, ctx.Err()
		case <-timer.C:
		}
	}

	if out.Kind == domain.PendingArtist {
		out.JobIDs = findArtistJobs(ctx, c, track.Since)
		return out, nil
	}
	findSongOutcome(ctx, c, track, &out)
	return out, nil
}

func findSongOutcome(ctx context.Context, c *client.Client, track PendingTrack, out *PendingOutcome) {
	// 1. Prefer pure local SQLite reads via recent library albums by activity.
	if out.CatalogID != "" {
		if albums, err := c.LibraryAlbums(ctx, client.RecordQuery{Sort: "activity", Limit: 20}); err == nil {
			for _, alb := range albums.Items {
				if jobID, alreadyDone, matched := matchAlbumSong(ctx, c, alb.ID, alb.ActiveJobID, out.CatalogID, track.Since); matched {
					out.Resource = &domain.ResourceRef{Kind: domain.ResourceAlbum, ID: alb.ID}
					out.JobID = jobID
					out.AlreadyDownloaded = alreadyDone
					return
				}
			}
		}
	}

	// 2. Fallback to POST /api/v1/lookup whose Resource comes from store.SongMarks
	// regardless of how many albums exist in the library (and works for ISRC).
	if l, err := c.Lookup(ctx, track.URL); err == nil && l.Resource != nil {
		ref := &domain.ResourceRef{Kind: l.Resource.Kind, ID: l.Resource.ID}
		out.Resource = ref
		if l.Resource.ActiveJobID != "" {
			out.JobID = l.Resource.ActiveJobID
			return
		}
		if jobID := recentResourceJob(ctx, c, *ref, track.Since); jobID != "" {
			out.JobID = jobID
			return
		}
		if l.Resource.SongState == domain.AudioDone {
			out.AlreadyDownloaded = true
			return
		}
	}

	// 3. Fallback to scanning recent jobs by item AdamID.
	if out.CatalogID != "" {
		if list, err := c.Downloads(ctx, client.ListQuery{Limit: 10}); err == nil {
			cutoff := track.Since.Add(-2 * time.Second)
			for _, j := range list.Downloads {
				if !track.Since.IsZero() && j.CreatedAt.Before(cutoff) && client.Terminal(j.Status) {
					continue
				}
				d, err := c.Download(ctx, j.ID)
				if err != nil {
					continue
				}
				for _, it := range d.Items {
					if it.AdamID == out.CatalogID {
						out.JobID = j.ID
						if j.ResourceID != "" {
							out.Resource = &domain.ResourceRef{Kind: j.ResourceKind, ID: j.ResourceID}
						}
						return
					}
				}
			}
		}
	}
}

func matchAlbumSong(ctx context.Context, c *client.Client, albumID, activeJobID, songID string, since time.Time) (jobID string, alreadyDone bool, matched bool) {
	raw, err := c.Call(ctx, http.MethodGet, "/api/v1/library/albums/"+url.PathEscape(albumID), nil, nil)
	if err != nil || len(raw) == 0 {
		return "", false, false
	}
	var detail struct {
		ActiveJobID string `json:"active_job_id"`
		Tracks      []struct {
			SongID string `json:"song_id"`
			Files  []struct {
				Slot       string            `json:"slot"`
				AudioState domain.AudioState `json:"audio_state"`
				LastJobID  string            `json:"last_job_id"`
			} `json:"files"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		return "", false, false
	}
	for _, tr := range detail.Tracks {
		if tr.SongID != songID {
			continue
		}
		if active := detail.ActiveJobID; active != "" {
			return active, false, true
		}
		if activeJobID != "" {
			return activeJobID, false, true
		}
		ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: albumID}
		if recent := recentResourceJob(ctx, c, ref, since); recent != "" {
			return recent, false, true
		}
		var mainDone bool
		var lastJobID string
		for _, f := range tr.Files {
			if f.Slot == domain.SlotMain {
				mainDone = f.AudioState == domain.AudioDone
				lastJobID = f.LastJobID
			}
		}
		if mainDone {
			return "", true, true
		}
		return lastJobID, false, true
	}
	return "", false, false
}

func recentResourceJob(ctx context.Context, c *client.Client, ref domain.ResourceRef, since time.Time) string {
	list, err := c.Downloads(ctx, client.ListQuery{Resource: ref, Limit: 5})
	if err != nil || len(list.Downloads) == 0 {
		return ""
	}
	cutoff := since.Add(-2 * time.Second)
	for _, j := range list.Downloads {
		if !client.Terminal(j.Status) {
			return j.ID
		}
		if since.IsZero() || !j.CreatedAt.Before(cutoff) {
			return j.ID
		}
	}
	return ""
}

func findArtistJobs(ctx context.Context, c *client.Client, since time.Time) []string {
	list, err := c.Downloads(ctx, client.ListQuery{Limit: 50})
	if err != nil {
		return nil
	}
	cutoff := since.Add(-2 * time.Second)
	var ids []string
	for _, j := range list.Downloads {
		if j.Trigger == domain.TriggerArtist && (since.IsZero() || !j.CreatedAt.Before(cutoff)) {
			ids = append(ids, j.ID)
		}
	}
	return ids
}
