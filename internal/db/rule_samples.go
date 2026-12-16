package db

import "context"

// RuleSampleRow contains only stored catalog data and primary audio properties.
// Track-level fields not persisted in SQLite (such as track content_rating) are
// omitted rather than inferred from album-level columns.
type RuleSampleRow struct {
	AlbumID, SongID, ArtistID                             string
	SongNumber, TrackNumber, TrackCount, AlbumTrackCount  int
	DiscNumber, DiscCount                                 int
	Title, Artist, Album, AlbumArtist, Genre, ReleaseDate string
	UPC, ISRC                                             string
	HasLyrics                                             bool
	Codec, Quality                                        string
	BitDepth, SampleRate                                  int
}

// ListRuleSamples selects catalogued tracks, including those without a file.
// Calculate disc totals across the full current track list, before pagination.
// Withheld tracks leave those totals unknown.
func (s *Store) ListRuleSamples(ctx context.Context, albumID string, limit int) ([]RuleSampleRow, error) {
	if limit <= 0 {
		limit = 20
	}
	const query = `WITH selected AS (
		SELECT a.id, a.updated_at, t.song_id, t.song_number, t.disc_number, t.track_number
		FROM albums a JOIN tracks t ON t.album_id = a.id
		WHERE (? = '' OR a.id = ?) AND t.availability = 'available' AND t.name <> ''
		ORDER BY a.updated_at DESC, a.id, t.song_number, t.disc_number, t.track_number, t.song_id
		LIMIT ?
	), discs AS (
		SELECT album_id, disc_number, count(*) AS track_count,
			max(disc_number) OVER (PARTITION BY album_id) AS disc_count
		FROM tracks WHERE album_id IN (SELECT id FROM selected)
			AND availability = 'available' AND disc_number > 0
		GROUP BY album_id, disc_number
	)
	SELECT a.id, t.song_id, a.artist_id, t.song_number, t.track_number,
		coalesce(d.track_count, 0), a.release_track_count, t.disc_number, coalesce(d.disc_count, 0),
		t.name, t.artist_name, a.name, a.artist_name, a.genre, a.release_date, a.upc, t.isrc,
		t.has_lyrics, coalesce(f.codec, ''), coalesce(f.quality_label, ''),
		coalesce(f.bit_depth, 0), coalesce(f.sample_rate, 0)
	FROM selected x JOIN albums a ON a.id = x.id
	JOIN tracks t ON t.album_id = x.id AND t.song_id = x.song_id
	LEFT JOIN discs d ON d.album_id = a.id AND d.disc_number = t.disc_number AND a.withheld_count = 0
	LEFT JOIN files f ON f.owner_kind = 'album' AND f.owner_id = a.id AND f.song_id = t.song_id AND f.slot = 'main'
	ORDER BY x.updated_at DESC, x.id, x.song_number, x.disc_number, x.track_number, x.song_id`
	rows, err := s.readDB.QueryContext(ctx, query, albumID, albumID, min(limit, 50))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RuleSampleRow
	for rows.Next() {
		var r RuleSampleRow
		if err := rows.Scan(&r.AlbumID, &r.SongID, &r.ArtistID, &r.SongNumber, &r.TrackNumber,
			&r.TrackCount, &r.AlbumTrackCount, &r.DiscNumber, &r.DiscCount,
			&r.Title, &r.Artist, &r.Album, &r.AlbumArtist, &r.Genre, &r.ReleaseDate, &r.UPC, &r.ISRC,
			&r.HasLyrics, &r.Codec, &r.Quality, &r.BitDepth, &r.SampleRate); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
