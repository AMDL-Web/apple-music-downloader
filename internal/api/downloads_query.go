package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"amdl/internal/db"
	"amdl/internal/domain"
)

var allowedListTypes = map[string]struct{}{
	"song": {}, "album": {}, "playlist": {}, "artist": {}, "station": {}, "music-video": {},
}

func parseJobListFilter(r *http.Request) (db.JobListFilter, error) {
	q := r.URL.Query()
	filter := db.JobListFilter{
		Query: strings.TrimSpace(q.Get("q")),
		Sort:  strings.TrimSpace(q.Get("sort")),
		Order: strings.TrimSpace(strings.ToLower(q.Get("order"))),
	}

	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 200 {
			return filter, fmt.Errorf("limit must be an integer between 1 and 200")
		}
		filter.Limit = limit
	}
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		offset, err := strconv.Atoi(raw)
		if err != nil || offset < 0 {
			return filter, fmt.Errorf("offset must be a non-negative integer")
		}
		filter.Offset = offset
	}

	for _, st := range parseCSVQuery(q, "status") {
		js, ok := domain.ParseJobStatus(st)
		if !ok {
			return filter, fmt.Errorf("status %q is not supported; allowed: queued, running, completed, failed, cancelled", st)
		}
		filter.Statuses = append(filter.Statuses, js)
	}

	for _, t := range parseCSVQuery(q, "type") {
		if _, ok := allowedListTypes[t]; !ok {
			return filter, fmt.Errorf("type %q is not supported; allowed: song, album, playlist, artist, station, music-video", t)
		}
		filter.Types = append(filter.Types, t)
	}

	switch kind := domain.ResourceKind(q.Get("resource_kind")); kind {
	case "", domain.ResourceAlbum, domain.ResourcePlaylist, domain.ResourceMusicVideo, db.NoRecord:
		filter.ResourceKind = kind
	default:
		return filter, fmt.Errorf("resource_kind must be album, playlist, music-video or none")
	}
	filter.ResourceID = strings.TrimSpace(q.Get("resource_id"))
	for _, t := range parseCSVQuery(q, "trigger") {
		tr, ok := domain.ParseRunTrigger(t)
		if !ok {
			return filter, fmt.Errorf("trigger %q is not supported; allowed: manual, library_sync, artist, retry, reset, import_1x", t)
		}
		filter.Triggers = append(filter.Triggers, tr)
	}

	switch q.Get("current") {
	case "", "false":
	case "true":
		filter.Current = true
	default:
		return filter, fmt.Errorf("current must be true or false")
	}

	switch filter.Sort {
	case "", db.JobListSortCreatedAt, db.JobListSortUpdatedAt, db.JobListSortQueueOrder:
	default:
		return filter, fmt.Errorf("sort must be created_at, updated_at or queue_order")
	}
	if filter.Order != "" && filter.Order != db.JobListOrderAsc && filter.Order != db.JobListOrderDesc {
		return filter, fmt.Errorf("order must be asc or desc")
	}

	filter.Normalize()
	return filter, nil
}

// parseCSVQuery collects values for key from both repeated query params and
// comma-separated entries (status=a&status=b and status=a,b are equivalent).
func parseCSVQuery(q url.Values, key string) []string {
	raw := q[key]
	if len(raw) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0)
	for _, part := range raw {
		for _, item := range strings.Split(part, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if _, ok := seen[item]; ok {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}
