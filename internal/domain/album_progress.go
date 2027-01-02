package domain

// AlbumProgress describes the current record, even on an old run. InFlight
// is measured in tracks, not a percentage of the run or release.
type AlbumProgress struct {
	WantedAll         bool    `json:"wanted_all"`
	TracksDone        int     `json:"tracks_done"`
	TracksWanted      int     `json:"tracks_wanted"`
	ReleaseTrackCount int     `json:"release_track_count"`
	WithheldCount     int     `json:"withheld_count"`
	InFlight          float64 `json:"in_flight"`
}

// Total returns zero for unknown coverage. TracksWanted already excludes
// unavailable tracks, so only the catalog count needs adjusting.
func (p AlbumProgress) Total() int {
	if p.WantedAll {
		return p.TracksWanted
	}
	if p.ReleaseTrackCount <= 0 {
		return 0
	}
	return max(p.TracksWanted, p.TracksDone, p.ReleaseTrackCount-p.WithheldCount)
}

func (p AlbumProgress) CanExpand() bool {
	return !p.WantedAll && (p.Total() == 0 || p.TracksDone < p.Total())
}

func (p AlbumProgress) Fraction() float64 {
	if n := p.Total(); n > 0 {
		return min(1, (float64(p.TracksDone)+p.InFlight)/float64(n))
	}
	return 0
}
