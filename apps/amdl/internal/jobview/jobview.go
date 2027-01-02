// Package jobview holds the views of a job that the CLI and the MCP server
// print: the summary of one job, its compact row in a list, and the merge of
// stream events into a job's detail.
package jobview

import (
	"bytes"
	"encoding/json"
	"strings"

	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
	"amdl/internal/progress"
)

// Track is one item in the summary of a job.
type Track struct {
	Index                int                   `json:"index"`
	Title                string                `json:"title,omitempty"`
	Status               string                `json:"status"`
	Quality              string                `json:"quality,omitempty"`
	FileSize             int64                 `json:"file_size,omitempty"`
	ALACDamage           *domain.ALACDamage    `json:"alac_damage,omitempty"`
	ALACWarning          string                `json:"alac_warning,omitempty"`
	CodecFallback        *domain.CodecFallback `json:"codec_fallback,omitempty"`
	CodecFallbackWarning string                `json:"codec_fallback_warning,omitempty"`
	OutputPath           string                `json:"output_path,omitempty"`
	Error                string                `json:"error,omitempty"`
}

// AlbumProgress is how far a job is in its summary: of Total tracks, Finished
// have ended (saved, already on disk, failed or cancelled), Done of those have
// a file (saved or already on disk) and Failed failed, so a cancelled run can
// have Finished equal to Total and Done 0. Percent is the overall progress,
// stage-weighted and 100 once the job completes.
type AlbumProgress struct {
	Total    int `json:"total"`
	Finished int `json:"finished"`
	Done     int `json:"done"`
	Failed   int `json:"failed"`
	Percent  int `json:"percent"`
	// Embed the API record projection alongside the original run summary.
	*domain.AlbumProgress
}

// Summary is the default view of a job: the Job without its cover palettes,
// plus its album bar and one short entry per track, about half the size of the
// full detail. hooks_running is set while a finished job's post-download
// hooks still run. A track's quality is what it was saved in, so a track
// that did not finish has none: its codec is only the one it tried.
func Summary(d client.DownloadDetail) map[string]any {
	out := jobMap(d.Job)
	delete(out, "progress") // album_progress.percent says it
	for k := range out {
		if isPalette(k) {
			delete(out, k)
		}
	}
	if client.Terminal(d.Job.Status) && d.HooksRunning() {
		out["hooks_running"] = true
	}
	tracks := make([]Track, 0, len(d.Items))
	downgradedTracks := 0
	fallbackTracks := 0
	for _, it := range d.Items {
		t := Track{
			Index: it.Index, Title: it.Title, Status: string(it.Status),
			FileSize: it.FileSize, ALACDamage: it.ALACDamage, OutputPath: it.OutputPath, Error: it.Error,
		}
		if it.ALACDamage.HasDamage() {
			t.ALACWarning = it.ALACDamage.Summary(it.SampleRate)
		}
		if it.Status == domain.ItemCompleted && it.CodecFallback.HasFallback() {
			t.CodecFallback = it.CodecFallback
			t.CodecFallbackWarning = it.CodecFallback.Summary()
			fallbackTracks++
			if it.CodecFallback.IsLossyDowngrade() {
				downgradedTracks++
			}
		}
		if it.Finished() {
			t.Quality = format.Quality(it.Codec, it.BitDepth, it.SampleRate, it.Bitrate)
		}
		tracks = append(tracks, t)
	}
	if downgradedTracks > 0 {
		out["downgraded_tracks"] = downgradedTracks
	}
	if fallbackTracks > 0 {
		out["fallback_tracks"] = fallbackTracks
	}
	// The bar's drawing (runs, fill ends, ticks) is for the console; an
	// agent reads how far the job is.
	a := progress.AlbumProgress(d.Job.Status, d.Items)
	out["album_progress"] = AlbumProgress{Total: a.Total, Finished: a.Lit, Done: a.OnDisk, Failed: a.Failed, Percent: a.Percent, AlbumProgress: d.Job.AlbumProgress}
	out["tracks"] = tracks
	return out
}

// isPalette reports whether a key is one of the artwork colors of Apple's
// catalog or of a job: artwork_bg_color, artwork_text_color1 to 4.
func isPalette(key string) bool {
	return strings.Contains(key, "_bg_color") || strings.Contains(key, "_text_color")
}

// DropPalette removes the artwork color keys from raw JSON at any depth, and
// returns raw unchanged when it is not JSON.
func DropPalette(raw json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw
	}
	out, err := json.Marshal(dropPalette(v))
	if err != nil {
		return raw
	}
	return out
}

func dropPalette(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if isPalette(k) {
				delete(t, k)
				continue
			}
			t[k] = dropPalette(x)
		}
	case []any:
		for i, x := range t {
			t[i] = dropPalette(x)
		}
	}
	return v
}

// Row is a job cut down to what a list needs, built directly from j's fields
// without a json.Marshal->Unmarshal round-trip.
func Row(j domain.Job) map[string]any {
	out := make(map[string]any, 17)
	out["id"] = j.ID
	out["type"] = j.Type
	out["status"] = j.Status
	if j.Title != "" {
		out["title"] = j.Title
	}
	if j.ArtistName != "" {
		out["artist_name"] = j.ArtistName
	}
	if j.CuratorName != "" {
		out["curator_name"] = j.CuratorName
	}
	out["input"] = j.Input
	if j.ResourceID != "" {
		out["resource"] = domain.ResourceRef{Kind: j.ResourceKind, ID: j.ResourceID}
	}
	out["total_items"] = j.TotalItems
	out["completed_items"] = j.CompletedItems
	out["skipped_items"] = j.SkippedItems
	out["failed_items"] = j.FailedItems
	out["cancelled_items"] = j.CancelledItems
	if j.AlbumProgress != nil {
		out["album_progress"] = j.AlbumProgress
	}
	if j.Progress != nil {
		out["progress"] = *j.Progress
	}
	if j.Error != "" {
		out["error"] = j.Error
	}
	out["created_at"] = j.CreatedAt
	if j.FinishedAt != nil {
		out["finished_at"] = *j.FinishedAt
	}
	return out
}

func jobMap(j domain.Job) map[string]any {
	raw, _ := json.Marshal(j) // a domain.Job always marshals
	var out map[string]any
	_ = json.Unmarshal(raw, &out) // and decodes back into a map
	return out
}

// Apply merges a stream event's payload into a job's detail: lifecycle events
// carry the Job's fields, item events the JobItem's. index maps item ids to
// their place in d.Items and gains new items.
func Apply(d *client.DownloadDetail, index map[string]int, ev domain.Event) {
	if len(ev.Payload) == 0 {
		return
	}
	if ev.ItemID == "" {
		// Job-level events whose payload is the job's snapshot (lifecycle,
		// resolved_input) carry its id; the others carry none.
		var probe struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(ev.Payload, &probe) == nil && probe.ID == d.Job.ID {
			_ = json.Unmarshal(ev.Payload, &d.Job) // a malformed payload leaves the last snapshot
		}
		return
	}
	i, ok := index[ev.ItemID]
	if !ok {
		var it domain.JobItem
		if json.Unmarshal(ev.Payload, &it) != nil || it.ID == "" {
			return
		}
		index[it.ID] = len(d.Items)
		d.Items = append(d.Items, it)
		return
	}
	// Clear transient omitempty fields before merging the fresh snapshot so a
	// resumed or completed item whose payload omits wait_notice clears it.
	prev := d.Items[i]
	prev.WaitNotice = nil
	if json.Unmarshal(ev.Payload, &prev) == nil {
		d.Items[i] = prev
	}
}

// Index maps the items of a detail by id, for Apply.
func Index(d client.DownloadDetail) map[string]int {
	m := make(map[string]int, len(d.Items))
	for i, it := range d.Items {
		m[it.ID] = i
	}
	return m
}
