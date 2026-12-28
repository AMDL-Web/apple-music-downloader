package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"amdl/internal/domain"
)

// AppleLibraryQuery selects a page of one kind of one account's cached Apple
// library. Sort is "added", "name" or "artist"; Q filters by a substring of
// the name, artist or album name (case-insensitive for ASCII letters).
type AppleLibraryQuery struct {
	AccountID string
	Kind      string
	Sort      string
	Desc      bool
	Q         string
	Limit     int
	Offset    int
}

// AppleLibraryUpsert reports what UpsertAppleLibraryItems changed.
type AppleLibraryUpsert struct {
	Added   int
	Changed int
}

// AppleLibraryPlaylistState is what the sync needs to decide whether a cached
// playlist's track list is stale.
type AppleLibraryPlaylistState struct {
	ID            string
	Version       string
	TracksVersion string
	TracksReadAt  string
}

const appleLibraryColumns = `kind,item_id,catalog_id,url,name,artist_name,album_name,artwork_url,description,
	genre,release_date,track_count,duration_ms,track_number,disc_number,date_added,last_modified,version_hash,
	playlist_kind,add_order,uploaded`

func scanAppleLibraryItem(rows interface{ Scan(...any) error }) (domain.AppleLibraryItem, error) {
	var it domain.AppleLibraryItem
	var uploaded int
	err := rows.Scan(&it.Kind, &it.ID, &it.CatalogID, &it.URL, &it.Name, &it.ArtistName, &it.AlbumName, &it.ArtworkURL,
		&it.Description, &it.Genre, &it.ReleaseDate, &it.TrackCount, &it.DurationMS, &it.TrackNumber, &it.DiscNumber,
		&it.DateAdded, &it.LastModified, &it.VersionHash, &it.PlaylistKind, &it.AddOrder, &uploaded)
	it.Uploaded = uploaded != 0
	return it, err
}

// appleLibraryFingerprint is a digest of every field a client shows, so an
// upsert can tell a changed row from an unchanged one. An artwork link without
// the {w}x{h} template (an own playlist's) is pre-signed and differs on every
// read, so it is left out; the row still stores the latest one.
func appleLibraryFingerprint(it domain.AppleLibraryItem) string {
	artwork := it.ArtworkURL
	if !strings.Contains(artwork, "{w}") {
		artwork = ""
	}
	h := sha256.New()
	uploaded := "0"
	if it.Uploaded {
		uploaded = "1"
	}
	for _, v := range []string{it.CatalogID, it.URL, it.Name, it.ArtistName, it.AlbumName, artwork, it.Description,
		it.Genre, it.ReleaseDate, strconv.Itoa(it.TrackCount), strconv.Itoa(it.DurationMS), strconv.Itoa(it.TrackNumber),
		strconv.Itoa(it.DiscNumber), it.DateAdded, it.LastModified, it.VersionHash, it.PlaylistKind, uploaded} {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// UpsertAppleLibraryItems writes items of one kind of an account's library in
// one transaction, marking each as seen by runID. setOrder writes each item's
// AddOrder; otherwise an existing row keeps its order and a new row takes the
// item's.
func (s *Store) UpsertAppleLibraryItems(ctx context.Context, accountID, kind string, items []domain.AppleLibraryItem, runID string, setOrder bool) (AppleLibraryUpsert, error) {
	var out AppleLibraryUpsert
	if len(items) == 0 {
		return out, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()

	type existingRow struct {
		fp         string
		addOrder   int64
		artworkURL string
	}
	existing := make(map[string]existingRow, len(items))
	uniqueIDs := make([]string, 0, len(items))
	seenLookup := make(map[string]struct{}, len(items))
	for _, it := range items {
		if _, dup := seenLookup[it.ID]; dup {
			continue
		}
		seenLookup[it.ID] = struct{}{}
		uniqueIDs = append(uniqueIDs, it.ID)
	}
	for start := 0; start < len(uniqueIDs); start += 500 {
		chunk := uniqueIDs[start:min(start+500, len(uniqueIDs))]
		args := make([]any, 0, len(chunk)+2)
		args = append(args, accountID, kind)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT item_id, fingerprint, add_order, artwork_url FROM apple_library_items WHERE account_id=? AND kind=? AND item_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`,
			args...)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var id string
			var row existingRow
			if err := rows.Scan(&id, &row.fp, &row.addOrder, &row.artworkURL); err != nil {
				rows.Close()
				return out, err
			}
			existing[id] = row
		}
		if err := rows.Close(); err != nil {
			return out, err
		}
	}

	type upsertEntry struct {
		item domain.AppleLibraryItem
		fp   string
	}
	var seenOnlyIDs []string
	var toUpsert []upsertEntry
	seenOnlySet := make(map[string]struct{}, len(items))
	for _, it := range items {
		fp := appleLibraryFingerprint(it)
		old, exists := existing[it.ID]
		if !exists {
			out.Added++
			existing[it.ID] = existingRow{fp: fp, addOrder: it.AddOrder, artworkURL: it.ArtworkURL}
			toUpsert = append(toUpsert, upsertEntry{item: it, fp: fp})
			continue
		}
		if old.fp != fp {
			out.Changed++
			nextOrder := old.addOrder
			if setOrder {
				nextOrder = it.AddOrder
			}
			existing[it.ID] = existingRow{fp: fp, addOrder: nextOrder, artworkURL: it.ArtworkURL}
			toUpsert = append(toUpsert, upsertEntry{item: it, fp: fp})
			continue
		}
		if (setOrder && old.addOrder != it.AddOrder) || old.artworkURL != it.ArtworkURL {
			nextOrder := old.addOrder
			if setOrder {
				nextOrder = it.AddOrder
			}
			existing[it.ID] = existingRow{fp: fp, addOrder: nextOrder, artworkURL: it.ArtworkURL}
			toUpsert = append(toUpsert, upsertEntry{item: it, fp: fp})
			continue
		}
		if _, dup := seenOnlySet[it.ID]; !dup {
			seenOnlySet[it.ID] = struct{}{}
			seenOnlyIDs = append(seenOnlyIDs, it.ID)
		}
	}

	// Bulk-touch seen_run on completely unchanged rows in chunked IN statements
	// so steady-state full syncs avoid rewriting every column and index.
	for start := 0; start < len(seenOnlyIDs); start += 500 {
		chunk := seenOnlyIDs[start:min(start+500, len(seenOnlyIDs))]
		args := make([]any, 0, len(chunk)+3)
		args = append(args, runID, accountID, kind)
		for _, id := range chunk {
			args = append(args, id)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE apple_library_items SET seen_run=? WHERE account_id=? AND kind=? AND item_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`,
			args...); err != nil {
			return out, err
		}
	}

	if len(toUpsert) > 0 {
		stamp := formatTime(now())
		orderUpdate := `add_order`
		if setOrder {
			orderUpdate = `excluded.add_order`
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO apple_library_items (account_id,`+appleLibraryColumns+`,fingerprint,seen_run,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(account_id,kind,item_id) DO UPDATE SET catalog_id=excluded.catalog_id, url=excluded.url, name=excluded.name,
				artist_name=excluded.artist_name, album_name=excluded.album_name, artwork_url=excluded.artwork_url,
				description=excluded.description, genre=excluded.genre, release_date=excluded.release_date,
				track_count=excluded.track_count, duration_ms=excluded.duration_ms, track_number=excluded.track_number,
				disc_number=excluded.disc_number, date_added=excluded.date_added, last_modified=excluded.last_modified,
				version_hash=excluded.version_hash, playlist_kind=excluded.playlist_kind, add_order=`+orderUpdate+`,
				uploaded=excluded.uploaded, fingerprint=excluded.fingerprint, seen_run=excluded.seen_run,
				updated_at=CASE WHEN fingerprint=excluded.fingerprint THEN updated_at ELSE excluded.updated_at END`)
		if err != nil {
			return out, err
		}
		defer stmt.Close()
		for _, entry := range toUpsert {
			it := entry.item
			uploaded := 0
			if it.Uploaded {
				uploaded = 1
			}
			if _, err := stmt.ExecContext(ctx,
				accountID, kind, it.ID, it.CatalogID, it.URL, it.Name, it.ArtistName, it.AlbumName, it.ArtworkURL, it.Description,
				it.Genre, it.ReleaseDate, it.TrackCount, it.DurationMS, it.TrackNumber, it.DiscNumber, it.DateAdded,
				it.LastModified, it.VersionHash, it.PlaylistKind, it.AddOrder, uploaded, entry.fp, runID, stamp); err != nil {
				return out, err
			}
		}
	}
	return out, tx.Commit()
}

// DeleteAppleLibraryUnseen removes the rows of an account's kind that runID
// did not see, with the track lists of removed playlists, and reports how
// many rows went. The sync calls it only after a complete, consistent read of
// the kind.
func (s *Store) DeleteAppleLibraryUnseen(ctx context.Context, accountID, kind, runID string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if kind == "playlists" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM apple_library_playlist_tracks WHERE account_id=? AND playlist_id IN
			(SELECT item_id FROM apple_library_items WHERE account_id=? AND kind='playlists' AND seen_run<>?)`, accountID, accountID, runID); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM apple_library_items WHERE account_id=? AND kind=? AND seen_run<>?`, accountID, kind, runID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// AppleLibraryKnownIDs reports which of ids are cached for an account's kind.
func (s *Store) AppleLibraryKnownIDs(ctx context.Context, accountID, kind string, ids []string) (map[string]bool, error) {
	return s.appleLibraryLookup(ctx, `SELECT item_id FROM apple_library_items WHERE account_id=? AND kind=? AND item_id IN `, accountID, kind, ids)
}

// AppleLibraryMembership reports which of the catalog ids are in an
// account's cached library of kind.
func (s *Store) AppleLibraryMembership(ctx context.Context, accountID, kind string, catalogIDs []string) (map[string]bool, error) {
	return s.appleLibraryLookup(ctx, `SELECT catalog_id FROM apple_library_items WHERE account_id=? AND kind=? AND catalog_id IN `, accountID, kind, catalogIDs)
}

func (s *Store) appleLibraryLookup(ctx context.Context, query, accountID, kind string, ids []string) (map[string]bool, error) {
	var q rowsQueryer = s.readDB
	if len(ids) > 500 {
		tx, err := s.readTx(ctx)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		q = tx
	}
	out := make(map[string]bool, len(ids))
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		args := make([]any, 0, len(chunk)+2)
		args = append(args, accountID, kind)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := q.QueryContext(ctx, query+"("+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// AppleLibraryMaxOrder returns the highest add_order of an account's kind, 0
// when empty.
func (s *Store) AppleLibraryMaxOrder(ctx context.Context, accountID, kind string) (int64, error) {
	var n sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(add_order) FROM apple_library_items WHERE account_id=? AND kind=?`, accountID, kind).Scan(&n)
	return n.Int64, err
}

// AppleLibraryCounts returns the number of an account's cached rows per kind.
func (s *Store) AppleLibraryCounts(ctx context.Context, accountID string) (map[string]int, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT kind, COUNT(*) FROM apple_library_items WHERE account_id=? GROUP BY kind`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			return nil, err
		}
		out[kind] = n
	}
	return out, rows.Err()
}

// ListAppleLibrary returns one page of a kind and the number of rows matching
// the query.
func (s *Store) ListAppleLibrary(ctx context.Context, q AppleLibraryQuery) ([]domain.AppleLibraryItem, int, error) {
	tx, err := s.readTx(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	where := `account_id=? AND kind=?`
	args := []any{q.AccountID, q.Kind}
	if q.Q != "" {
		pattern := "%" + escapeLike(q.Q) + "%"
		where += ` AND (name LIKE ? ESCAPE '\' OR artist_name LIKE ? ESCAPE '\' OR album_name LIKE ? ESCAPE '\')`
		args = append(args, pattern, pattern, pattern)
	}
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM apple_library_items WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	dir := "ASC"
	if q.Desc {
		dir = "DESC"
	}
	var order string
	switch q.Sort {
	case "added":
		order = `add_order ` + dir + `, name COLLATE NOCASE ASC`
	case "artist":
		order = `artist_name COLLATE NOCASE ` + dir + `, name COLLATE NOCASE ` + dir
	case "name":
		order = `name COLLATE NOCASE ` + dir
	default:
		return nil, 0, fmt.Errorf("unknown sort %q", q.Sort)
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+appleLibraryColumns+` FROM apple_library_items WHERE `+where+
		` ORDER BY `+order+`, item_id ASC LIMIT ? OFFSET ?`, append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []domain.AppleLibraryItem{}
	for rows.Next() {
		it, err := scanAppleLibraryItem(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, it)
	}
	return items, total, rows.Err()
}

const appleLibraryScanQuery = `SELECT item_id, catalog_id, url, name, artist_name, album_name, uploaded
	FROM apple_library_items
	WHERE account_id=? AND kind=?
	ORDER BY add_order DESC, name COLLATE NOCASE ASC, item_id ASC`

// ScanAppleLibrary streams all cached rows for an account's kind in a single
// read transaction ordered by add_order DESC, name COLLATE NOCASE ASC, item_id
// ASC, projecting only the columns needed for bulk download filtering and
// submission. Callers must not issue nested Store queries from fn so 1-conn
// SQLite pools (in-memory or non-WAL builds) cannot deadlock.
func (s *Store) ScanAppleLibrary(ctx context.Context, accountID, kind string, fn func(domain.AppleLibraryItem) error) error {
	tx, err := s.readTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, appleLibraryScanQuery, accountID, kind)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		it := domain.AppleLibraryItem{Kind: kind}
		var uploaded int
		if err := rows.Scan(&it.ID, &it.CatalogID, &it.URL, &it.Name, &it.ArtistName, &it.AlbumName, &uploaded); err != nil {
			return err
		}
		it.Uploaded = uploaded != 0
		if err := fn(it); err != nil {
			return err
		}
	}
	return rows.Err()
}

// AppleLibraryPlaylistStates returns the track-list bookkeeping of every
// playlist cached for an account.
func (s *Store) AppleLibraryPlaylistStates(ctx context.Context, accountID string) ([]AppleLibraryPlaylistState, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT item_id, last_modified||'|'||version_hash, tracks_version, tracks_read_at
		FROM apple_library_items WHERE account_id=? AND kind='playlists' ORDER BY item_id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppleLibraryPlaylistState
	for rows.Next() {
		var st AppleLibraryPlaylistState
		if err := rows.Scan(&st.ID, &st.Version, &st.TracksVersion, &st.TracksReadAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// AppleLibraryPlaylistVersion is the value AppleLibraryPlaylistStates reports
// as Version for a playlist item.
func AppleLibraryPlaylistVersion(it domain.AppleLibraryItem) string {
	return it.LastModified + "|" + it.VersionHash
}

// ReplaceAppleLibraryPlaylistTracks swaps the whole track list of a playlist
// cached for an account and records the playlist version it was read at. It
// does nothing when the playlist is no longer cached.
func (s *Store) ReplaceAppleLibraryPlaylistTracks(ctx context.Context, accountID, playlistID, version string, tracks []domain.AppleLibraryTrack) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE apple_library_items SET tracks_version=?, tracks_read_at=? WHERE account_id=? AND kind='playlists' AND item_id=?`,
		version, formatTime(now()), accountID, playlistID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM apple_library_playlist_tracks WHERE account_id=? AND playlist_id=?`, accountID, playlistID); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO apple_library_playlist_tracks
		(account_id,playlist_id,position,song_id,catalog_id,url,name,artist_name,album_name,duration_ms,artwork_url,uploaded) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, t := range tracks {
		uploaded := 0
		if t.Uploaded {
			uploaded = 1
		}
		if _, err := stmt.ExecContext(ctx, accountID, playlistID, t.Position, t.SongID, t.CatalogID, t.URL, t.Name, t.ArtistName,
			t.AlbumName, t.DurationMS, t.ArtworkURL, uploaded); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AppleLibraryPlaylistTracks returns the tracks of a playlist cached for an
// account, in order. found is false when no such playlist is cached; a cached
// playlist whose tracks were never read returns found and no tracks, with
// readAt empty.
func (s *Store) AppleLibraryPlaylistTracks(ctx context.Context, accountID, playlistID string) (tracks []domain.AppleLibraryTrack, readAt string, found bool, err error) {
	tx, err := s.readTx(ctx)
	if err != nil {
		return nil, "", false, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT tracks_read_at FROM apple_library_items WHERE account_id=? AND kind='playlists' AND item_id=?`, accountID, playlistID).Scan(&readAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT position,song_id,catalog_id,url,name,artist_name,album_name,duration_ms,artwork_url,uploaded
		FROM apple_library_playlist_tracks WHERE account_id=? AND playlist_id=? ORDER BY position`, accountID, playlistID)
	if err != nil {
		return nil, "", false, err
	}
	defer rows.Close()
	tracks = []domain.AppleLibraryTrack{}
	for rows.Next() {
		var t domain.AppleLibraryTrack
		var uploaded int
		if err := rows.Scan(&t.Position, &t.SongID, &t.CatalogID, &t.URL, &t.Name, &t.ArtistName, &t.AlbumName, &t.DurationMS, &t.ArtworkURL, &uploaded); err != nil {
			return nil, "", false, err
		}
		t.Uploaded = uploaded != 0
		tracks = append(tracks, t)
	}
	return tracks, readAt, true, rows.Err()
}

// AppleLibraryMeta reads one bookkeeping value of an account's Apple library
// sync; "" when unset.
func (s *Store) AppleLibraryMeta(ctx context.Context, accountID, key string) (string, error) {
	var v string
	err := s.readDB.QueryRowContext(ctx, `SELECT value FROM apple_library_meta WHERE account_id=? AND key=?`, accountID, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetAppleLibraryMeta writes one bookkeeping value of an account's Apple
// library sync.
func (s *Store) SetAppleLibraryMeta(ctx context.Context, accountID, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO apple_library_meta(account_id,key,value) VALUES(?,?,?)
		ON CONFLICT(account_id,key) DO UPDATE SET value=excluded.value`, accountID, key, value)
	return err
}

// AppleLibraryPlaylistOwner returns the account whose cached library holds
// the library playlist playlistID; found is false when none does. A library
// playlist id (p.…) belongs to one account, so the first match is the one.
func (s *Store) AppleLibraryPlaylistOwner(ctx context.Context, playlistID string) (accountID string, found bool, err error) {
	return s.AppleLibraryItemOwner(ctx, "playlists", playlistID)
}

// AppleLibraryItemOwner reports the account whose cached Apple library holds
// the item (kind, itemID), e.g. ("albums", "l.*") or ("songs", "i.*").
func (s *Store) AppleLibraryItemOwner(ctx context.Context, kind, itemID string) (accountID string, found bool, err error) {
	err = s.readDB.QueryRowContext(ctx, `SELECT account_id FROM apple_library_items WHERE kind=? AND item_id=?
		ORDER BY account_id LIMIT 1`, kind, itemID).Scan(&accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return accountID, err == nil, err
}

// AppleLibraryPreviewMetadata returns authoritative Apple Music display
// metadata already cached in apple_library_items for kind and id, preferring an
// account whose region matches storefront. It uses indexed point lookups on
// (account_id, kind, item_id) or (account_id, kind, catalog_id) without
// scanning the table when accounts are configured.
func (s *Store) AppleLibraryPreviewMetadata(ctx context.Context, kind domain.ResourceKind, id, storefront string) (JobPreviewMetadata, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return JobPreviewMetadata{}, false, nil
	}
	var (
		libKind   string
		byItemID  bool
		fallback  bool
	)
	switch kind {
	case domain.ResourceAlbum:
		libKind = "albums"
		byItemID = strings.HasPrefix(id, "l.")
	case domain.ResourcePlaylist:
		libKind = "playlists"
		byItemID = strings.HasPrefix(id, "p.")
	case domain.ResourceMusicVideo:
		libKind = "music-videos"
		fallback = true
	default:
		return JobPreviewMetadata{}, false, nil
	}

	tx, err := s.readTx(ctx)
	if err != nil {
		return JobPreviewMetadata{}, false, err
	}
	defer tx.Rollback()

	storefront = strings.ToLower(strings.TrimSpace(storefront))
	type accountCand struct {
		id     string
		region string
	}
	var accounts []accountCand
	arows, err := tx.QueryContext(ctx, `SELECT id, region FROM accounts
		ORDER BY CASE WHEN ? <> '' AND LOWER(region) = ? THEN 0 ELSE 1 END, position ASC, id ASC`,
		storefront, storefront)
	if err != nil {
		return JobPreviewMetadata{}, false, err
	}
	for arows.Next() {
		var c accountCand
		if err := arows.Scan(&c.id, &c.region); err != nil {
			arows.Close()
			return JobPreviewMetadata{}, false, err
		}
		accounts = append(accounts, c)
	}
	if err := arows.Err(); err != nil {
		arows.Close()
		return JobPreviewMetadata{}, false, err
	}
	if err := arows.Close(); err != nil {
		return JobPreviewMetadata{}, false, err
	}

	toPreview := func(name, artist, album, art, releaseDate, genre string, trackCount, durationMS int, region string) (JobPreviewMetadata, bool) {
		meta := JobPreviewMetadata{
			Storefront: strings.ToLower(strings.TrimSpace(region)),
			Title:      strings.TrimSpace(name),
			ArtworkURL: strings.TrimSpace(art),
		}
		if meta.Storefront == "" {
			meta.Storefront = storefront
		}
		switch kind {
		case domain.ResourceAlbum:
			meta.ArtistName = strings.TrimSpace(artist)
			meta.ReleaseDate = strings.TrimSpace(releaseDate)
			meta.Genre = strings.TrimSpace(genre)
			meta.ReleaseTrackCount = trackCount
		case domain.ResourcePlaylist:
			meta.CuratorName = strings.TrimSpace(artist)
		case domain.ResourceMusicVideo:
			meta.ArtistName = strings.TrimSpace(artist)
			meta.AlbumName = strings.TrimSpace(album)
			meta.ReleaseDate = strings.TrimSpace(releaseDate)
			meta.Genre = strings.TrimSpace(genre)
			meta.DurationMS = durationMS
		}
		return meta, meta.Title != "" || meta.ArtworkURL != ""
	}

	queryAccount := func(accountID, region string) (JobPreviewMetadata, bool, error) {
		const cols = `name, artist_name, album_name, artwork_url, release_date, genre, track_count, duration_ms`
		var (
			name, artist, album, art, releaseDate, genre string
			trackCount, durationMS                       int
		)
		scanRow := func(q string, args ...any) (bool, error) {
			err := tx.QueryRowContext(ctx, q, args...).Scan(
				&name, &artist, &album, &art, &releaseDate, &genre, &trackCount, &durationMS,
			)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			return true, nil
		}
		if byItemID {
			found, err := scanRow(
				`SELECT `+cols+` FROM apple_library_items WHERE account_id=? AND kind=? AND item_id=? LIMIT 1`,
				accountID, libKind, id,
			)
			if err != nil || !found {
				return JobPreviewMetadata{}, false, err
			}
		} else {
			found, err := scanRow(
				`SELECT `+cols+` FROM apple_library_items WHERE account_id=? AND kind=? AND catalog_id=?
				 ORDER BY CASE WHEN artwork_url <> '' THEN 0 ELSE 1 END, item_id ASC LIMIT 1`,
				accountID, libKind, id,
			)
			if err != nil {
				return JobPreviewMetadata{}, false, err
			}
			if !found && fallback {
				found, err = scanRow(
					`SELECT `+cols+` FROM apple_library_items WHERE account_id=? AND kind=? AND item_id=? LIMIT 1`,
					accountID, libKind, id,
				)
				if err != nil || !found {
					return JobPreviewMetadata{}, false, err
				}
			} else if !found {
				return JobPreviewMetadata{}, false, nil
			}
		}
		meta, ok := toPreview(name, artist, album, art, releaseDate, genre, trackCount, durationMS, region)
		return meta, ok, nil
	}

	if len(accounts) > 0 {
		accounts = append(accounts, accountCand{id: "", region: storefront})
		var titleOnly JobPreviewMetadata
		var haveTitleOnly bool
		for _, cand := range accounts {
			meta, ok, err := queryAccount(cand.id, cand.region)
			if err != nil {
				return JobPreviewMetadata{}, false, err
			}
			if !ok {
				continue
			}
			if meta.ArtworkURL != "" {
				return meta, true, nil
			}
			if !haveTitleOnly {
				titleOnly, haveTitleOnly = meta, true
			}
		}
		return titleOnly, haveTitleOnly, nil
	}

	// No accounts configured (e.g. standalone DB unit tests): query by item_id or catalog_id directly.
	const cols = `name, artist_name, album_name, artwork_url, release_date, genre, track_count, duration_ms`
	var (
		name, artist, album, art, releaseDate, genre string
		trackCount, durationMS                       int
		q                                            string
		args                                         []any
	)
	if byItemID {
		q = `SELECT ` + cols + ` FROM apple_library_items WHERE kind=? AND item_id=?
			ORDER BY CASE WHEN artwork_url <> '' THEN 0 ELSE 1 END, account_id ASC LIMIT 1`
		args = []any{libKind, id}
	} else if fallback {
		q = `SELECT ` + cols + ` FROM apple_library_items WHERE kind=? AND (catalog_id=? OR item_id=?)
			ORDER BY CASE WHEN artwork_url <> '' THEN 0 ELSE 1 END, account_id ASC LIMIT 1`
		args = []any{libKind, id, id}
	} else {
		q = `SELECT ` + cols + ` FROM apple_library_items WHERE kind=? AND catalog_id=?
			ORDER BY CASE WHEN artwork_url <> '' THEN 0 ELSE 1 END, account_id ASC LIMIT 1`
		args = []any{libKind, id}
	}
	err = tx.QueryRowContext(ctx, q, args...).Scan(
		&name, &artist, &album, &art, &releaseDate, &genre, &trackCount, &durationMS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return JobPreviewMetadata{}, false, nil
	}
	if err != nil {
		return JobPreviewMetadata{}, false, err
	}
	meta, ok := toPreview(name, artist, album, art, releaseDate, genre, trackCount, durationMS, storefront)
	return meta, ok, nil
}
