package demo

import (
	"amdl/internal/client"
	"amdl/internal/domain"
)

func (sel *selection) progress(a *album) domain.AlbumProgress {
	p := domain.AlbumProgress{WantedAll: sel.all, TracksWanted: len(sel.slots), ReleaseTrackCount: len(a.tracks)}
	for _, slot := range sel.slots {
		if slot.state == domain.AudioDone {
			p.TracksDone++
		}
	}
	return p
}

// albumMark reports the selection's rollup and the state of each catalog
// track. Unselected tracks have no slot.
func (b *Backend) albumMark(a *album) (*domain.ResourceMark, []domain.AudioState) {
	states := make([]domain.AudioState, len(a.tracks))
	sel := b.selections[a.id]
	if sel == nil {
		return nil, states
	}
	p := sel.progress(a)
	for i := range a.tracks {
		states[i] = sel.slots[songID(a, i)].state
	}
	m := &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: a.id, TracksDone: p.TracksDone, TracksWanted: p.TracksWanted, WantedAll: sel.all, State: domain.RecordPartial, Paused: b.paused[a.id]}
	switch {
	case p.TracksDone == p.TracksWanted:
		m.State = domain.RecordComplete
	case p.TracksDone == 0:
		m.State = domain.RecordNone
	}
	if j := b.activeRun(a); j != nil {
		m.ActiveJobID = j.ID
	}
	return m, states
}

// songMark is the mark of a song hit: its album's, with the song's state.
// The caller holds b.mu.
func (b *Backend) songMark(id string) *domain.ResourceMark {
	for _, a := range albums {
		for i := range a.tracks {
			if songID(a, i) != id {
				continue
			}
			m, states := b.albumMark(a)
			if m != nil {
				m.SongState = states[i]
			}
			return m
		}
	}
	return nil
}

// marked sets resource on a hit, as the backend's records do. The caller
// holds b.mu.
func (b *Backend) marked(h client.SearchHit) client.SearchHit {
	switch h.Type {
	case "album":
		if a := findAlbum(h.ID); a != nil {
			h.Resource, _ = b.albumMark(a)
		}
	case "song":
		h.Resource = b.songMark(h.ID)
	}
	return h
}
