package db

import (
	"context"
	"slices"

	"amdl/internal/domain"
)

// AlbumCoverage reads the rollup and eligible main item IDs together. A
// concurrent file commit therefore moves a track from live to done exactly
// once, even if its item snapshot lags the record.
type AlbumCoverage struct {
	Progress  domain.AlbumProgress
	MainSongs map[string]string // run item ID -> song ID
}

func (s *Store) AlbumCoverage(ctx context.Context, jobs []domain.Job) (map[string]*AlbumCoverage, error) {
	var ids []any
	for _, j := range jobs {
		if j.ResourceKind == domain.ResourceAlbum && j.ResourceID != "" {
			ids = append(ids, j.ID)
		}
	}
	out := make(map[string]*AlbumCoverage, len(ids))
	for batch := range slices.Chunk(ids, 500) {
		rows, err := s.readDB.QueryContext(ctx, `
SELECT r.id, a.wanted_all, a.tracks_done, a.tracks_wanted, a.release_track_count, a.withheld_count,
       COALESCE(i.id,''), COALESCE(i.adam_id,'')
  FROM runs r
  JOIN albums a ON a.id=r.resource_id AND r.resource_kind='album'
  LEFT JOIN run_items i ON i.job_id=r.id AND r.status IN ('queued','running') AND r.scope=''
       AND i.slot='main' AND i.owner_kind='album' AND i.owner_id=a.id
       AND EXISTS (
           SELECT 1 FROM tracks t
           JOIN files f ON f.owner_kind='album' AND f.owner_id=t.album_id AND f.song_id=t.song_id AND f.slot='main'
           WHERE t.album_id=a.id AND t.song_id=i.adam_id AND t.wanted=1 AND t.availability='available'
             AND f.audio_state NOT IN ('done','unavailable')
       )
 WHERE r.id IN (`+placeholders(len(batch))+`)`, batch...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, item, song string
			var p domain.AlbumProgress
			if err := rows.Scan(&id, &p.WantedAll, &p.TracksDone, &p.TracksWanted, &p.ReleaseTrackCount, &p.WithheldCount, &item, &song); err != nil {
				rows.Close()
				return nil, err
			}
			if out[id] == nil {
				out[id] = &AlbumCoverage{Progress: p}
			}
			if item != "" {
				if out[id].MainSongs == nil {
					out[id].MainSongs = make(map[string]string)
				}
				out[id].MainSongs[item] = song
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}
