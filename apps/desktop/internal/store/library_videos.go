package store

import (
	"context"
	"strings"

	"amdl/internal/client"
	"amdl/internal/domain"
)

const videoPage = 60

// VideoLibrary holds only completed local records. Filtering and ordering
// happen on the server, so they also cover pages not yet scrolled into view.
type VideoLibrary struct {
	Selected    bool
	Query, Sort string
	// Keep each mounted card's identity stable as further pages append.
	Items  []*Record
	Total  int
	Status SearchStatus
	Err    string
	Stale  bool
	offset int
	byID   map[string]int
}

func (v *VideoLibrary) clearResults() {
	*v = VideoLibrary{Selected: v.Selected, Query: v.Query, Sort: v.Sort}
}

func (v *VideoLibrary) Find(id string) *Record {
	if i, ok := v.byID[id]; ok && !v.Stale {
		return v.Items[i]
	}
	return nil
}

func (v *VideoLibrary) HasMore() bool { return v.offset < v.Total }

func (s *Store) FilterVideos(query, order string) {
	l := &s.Library
	v := &l.Videos
	query = strings.TrimSpace(query)
	if !v.Selected || v.Query == query && v.Sort == order {
		return
	}
	v.Query, v.Sort = query, order
	v.clearResults()
	s.markDirty(DirtyLibrary)
	l.refresh(s)
}

// MoreVideos also handles a retry, or a coalesced refresh after an SSE
// record change. Keep the previous viewport mounted until a refresh succeeds.
func (s *Store) MoreVideos() {
	l := &s.Library
	v := &l.Videos
	if !l.open || !v.Selected || s.client == nil || v.Status == SearchLoading {
		return
	}
	if v.Stale || v.offset == 0 {
		l.refresh(s)
	} else if v.HasMore() {
		l.readVideos(s, v.offset)
	}
}

func (l *Library) readVideos(s *Store, offset int) {
	l.stopRead()
	v := &l.Videos
	c := s.client
	ctx, cancel := context.WithCancel(s.ctx)
	l.cancelRead = cancel
	v.Status, v.Err, v.Stale = SearchLoading, "", false
	s.markDirty(DirtyLibrary)
	// Refresh the already-visible prefix, not just page one. A short
	// server page can still have a continuation.
	want := max(videoPage, v.offset-offset)
	q := client.RecordQuery{State: []string{FilterComplete}, Sort: v.Sort, Query: v.Query, Offset: offset}
	go func() {
		var rows []Record
		var total int
		var err error
		for len(rows) < want {
			q.Limit = min(appleMarkPerPage, want-len(rows))
			var page []Record
			page, total, err = readRecords(ctx, c, domain.ResourceMusicVideo, q)
			if err != nil || len(page) == 0 {
				break
			}
			if len(rows) == 0 {
				rows = page
			} else {
				rows = append(rows, page...)
			}
			q.Offset += len(page)
			if q.Offset >= total || offset > 0 || want == videoPage {
				break
			}
		}
		s.postIf(ctx, func() {
			l.stopRead()
			s.markDirty(DirtyLibrary)
			if err != nil {
				v.Status, v.Err = SearchFailed, Reason(err)
				v.Stale = offset == 0
				return
			}
			if offset == 0 {
				v.Items = nil
				v.byID = make(map[string]int, len(rows))
			}
			for idx := range rows {
				r := &rows[idx]
				if i, ok := v.byID[r.Ref.ID]; ok {
					v.Items[i] = r
					continue
				}
				v.byID[r.Ref.ID] = len(v.Items)
				v.Items = append(v.Items, r)
			}
			v.Status, v.offset, v.Total = SearchReady, offset+len(rows), total
			if len(rows) == 0 {
				v.Total = v.offset
			}
		})
	}()
}
