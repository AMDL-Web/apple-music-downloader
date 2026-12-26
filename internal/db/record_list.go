package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"amdl/internal/domain"
)

// RecordFlag selects records by what their slots or flags say.
type RecordFlag string

const (
	// FlagFailed: a wanted track has a failed slot, or the catalog does not
	// have the record (catalog_state not ok): either way what was asked for
	// is not downloaded, and a manual download or reset tries again.
	FlagFailed RecordFlag = "failed"
	// FlagGivenUp: a wanted track has a given-up slot.
	FlagGivenUp RecordFlag = "given_up"
	// FlagMissing: a check found a done slot's file gone.
	FlagMissing RecordFlag = "missing"
	// FlagWaiting: a failed slot of a wanted track waits for its automatic
	// retry.
	FlagWaiting RecordFlag = "waiting"
	// FlagPaused: the record is paused.
	FlagPaused RecordFlag = "paused"
	// FlagUnresolved: no read has listed the record's tracks yet.
	FlagUnresolved RecordFlag = "unresolved"
)

// waitingSlotSQL is the condition that file w, of a record of kind, is a
// failed slot of a wanted, available track (a playlist's still listed)
// that waits for its retry; its one parameter is the time now. Only such a
// slot is ever retried: the picker plans only those tracks.
func waitingSlotSQL(kind domain.ResourceKind) string {
	listed := `EXISTS (SELECT 1 FROM tracks t WHERE t.album_id = w.owner_id AND t.song_id = w.song_id AND t.wanted = 1 AND t.availability = 'available')`
	switch kind {
	case domain.ResourcePlaylist:
		listed = `EXISTS (SELECT 1 FROM playlist_tracks t WHERE t.playlist_id = w.owner_id AND t.song_id = w.song_id
			AND t.removed_at IS NULL AND t.availability = 'available')`
	case domain.ResourceMusicVideo:
		listed = `EXISTS (SELECT 1 FROM music_videos m WHERE m.id = w.owner_id AND m.id = w.song_id)`
	}
	return `w.owner_kind = '` + string(kind) + `' AND w.audio_state = 'failed' AND w.next_attempt_at > ? AND ` + listed
}

// RecordFlags is every RecordFlag.
var RecordFlags = []RecordFlag{FlagFailed, FlagGivenUp, FlagMissing, FlagWaiting, FlagPaused, FlagUnresolved}

// RecordSort orders a record list.
type RecordSort string

const (
	SortAdded   RecordSort = "added"
	SortName    RecordSort = "name"
	SortArtist  RecordSort = "artist"
	SortRelease RecordSort = "release"
	// SortActivity is the newest activity first (RecordListItem.ActivityAt).
	SortActivity RecordSort = "activity"
)

// RecordFilter selects records of one kind. Empty fields select everything;
// several states or flags match any of them. Limit 0 means no limit.
type RecordFilter struct {
	States []domain.RecordState
	Flags  []RecordFlag
	Source domain.RecordSource
	Query  string
	Sort   RecordSort
	Limit  int
	Offset int
	// ExcludePausedIncomplete omits paused records whose state is not complete
	// (preserving paused partial/unstarted downloads during history clears).
	ExcludePausedIncomplete bool
	// Now is the clock of FlagWaiting.
	Now time.Time
}

// RecordListItem is a listed record with the id of its queued or running
// run, empty when it has none, and its last activity.
type RecordListItem[T any] struct {
	Record      T
	ActiveJobID string
	// ActivityAt is when one of the record's runs last changed, or when the
	// record was added while it has none.
	ActivityAt time.Time
}

// RecordActivity is the ActivityAt of record kind id.
func (s *Store) RecordActivity(ctx context.Context, kind domain.ResourceKind, id string) (time.Time, error) {
	table, err := recordTable(kind)
	if err != nil {
		return time.Time{}, err
	}
	var at string
	err = s.readDB.QueryRowContext(ctx, `SELECT r.activity_at FROM `+table+` r WHERE r.id = ?`, id).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrRecordNotFound
	}
	return parseTime(at), err
}

// ListAlbums returns the album records filter selects, with the total that
// matches before paging.
func (s *Store) ListAlbums(ctx context.Context, f RecordFilter) ([]RecordListItem[domain.Album], int, error) {
	return listRecords(ctx, s, domain.ResourceAlbum, albumColumns, f, scanAlbum)
}

// ListPlaylists is ListAlbums for playlist records.
func (s *Store) ListPlaylists(ctx context.Context, f RecordFilter) ([]RecordListItem[domain.Playlist], int, error) {
	return listRecords(ctx, s, domain.ResourcePlaylist, playlistColumns, f, scanPlaylist)
}

// ListMusicVideos is ListAlbums for music-video records.
func (s *Store) ListMusicVideos(ctx context.Context, f RecordFilter) ([]RecordListItem[domain.MusicVideo], int, error) {
	return listRecords(ctx, s, domain.ResourceMusicVideo, musicVideoColumns, f, scanMusicVideo)
}

// CorruptRecordsError reports per-record JSON decode failures (corrupt artwork
// or overrides columns) encountered during a batch lookup. The returned map
// still contains every healthy record found across all chunks; callers that
// can tolerate unreadable records (such as the SSE overview feed) may inspect
// Errors via errors.As while treating any other error as a genuine store/IO
// failure.
type CorruptRecordsError struct {
	Kind   domain.ResourceKind
	Errors map[string]error
}

func (e *CorruptRecordsError) Error() string {
	if e == nil || len(e.Errors) == 0 {
		return "corrupt records"
	}
	ids := make([]string, 0, len(e.Errors))
	for id := range e.Errors {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return fmt.Sprintf("corrupt %s records (%d): %v", e.Kind, len(ids), e.Errors[ids[0]])
}

// Unwrap exposes the per-record decode errors for errors.Is and errors.As.
func (e *CorruptRecordsError) Unwrap() []error {
	if e == nil || len(e.Errors) == 0 {
		return nil
	}
	ids := make([]string, 0, len(e.Errors))
	for id := range e.Errors {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	errs := make([]error, len(ids))
	for i, id := range ids {
		errs[i] = e.Errors[id]
	}
	return errs
}

// Has reports whether id existed in the batch query but failed JSON decoding.
func (e *CorruptRecordsError) Has(id string) bool {
	if e == nil {
		return false
	}
	_, ok := e.Errors[id]
	return ok
}

func isRecordDecodeErr(err error) bool {
	return errors.Is(err, ErrCorruptArtwork) || errors.Is(err, ErrCorruptOverrides)
}

// ListAlbumsByIDs returns the album records among ids with their ActiveJobID
// and ActivityAt, keyed by id; missing ids are omitted. Records whose artwork
// or overrides JSON fails to decode are skipped and reported together in a
// *CorruptRecordsError while healthy records across all chunks are still
// returned.
func (s *Store) ListAlbumsByIDs(ctx context.Context, ids []string) (map[string]RecordListItem[domain.Album], error) {
	return listRecordsByIDs(ctx, s, domain.ResourceAlbum, albumColumns, ids, scanAlbum, func(a domain.Album) string { return a.ID })
}

// ListPlaylistsByIDs is ListAlbumsByIDs for playlist records.
func (s *Store) ListPlaylistsByIDs(ctx context.Context, ids []string) (map[string]RecordListItem[domain.Playlist], error) {
	return listRecordsByIDs(ctx, s, domain.ResourcePlaylist, playlistColumns, ids, scanPlaylist, func(p domain.Playlist) string { return p.ID })
}

// ListMusicVideosByIDs is ListAlbumsByIDs for music-video records.
func (s *Store) ListMusicVideosByIDs(ctx context.Context, ids []string) (map[string]RecordListItem[domain.MusicVideo], error) {
	return listRecordsByIDs(ctx, s, domain.ResourceMusicVideo, musicVideoColumns, ids, scanMusicVideo, func(mv domain.MusicVideo) string { return mv.ID })
}

func listRecordsByIDs[T any](ctx context.Context, s *Store, kind domain.ResourceKind, columns string, ids []string,
	scan func(jobScanner) (T, error), idOf func(T) string) (map[string]RecordListItem[T], error) {
	ids = uniqueStrings(ids)
	out := make(map[string]RecordListItem[T], len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	table, err := recordTable(kind)
	if err != nil {
		return nil, err
	}
	projection, from := qualifyColumns("r.", columns), table+" r"
	if kind == domain.ResourceMusicVideo {
		projection += videoFileColumns
		from += videoFileJoin
	}
	selectPrefix := `SELECT ` + projection + `,
		COALESCE((SELECT j.id FROM runs j WHERE j.resource_kind = '` + string(kind) + `' AND j.resource_id = r.id AND j.status IN ('queued','running') LIMIT 1), ''),
		r.activity_at
		FROM ` + from + ` WHERE r.id IN (`
	var corrupt map[string]error
	const chunk = 500
	for start := 0; start < len(ids); start += chunk {
		batch := ids[start:min(start+chunk, len(ids))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := s.readDB.QueryContext(ctx, selectPrefix+placeholders(len(batch))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var item RecordListItem[T]
			var activity string
			item.Record, err = scan(scannerFunc(func(dest ...any) error {
				return rows.Scan(append(dest, &item.ActiveJobID, &activity)...)
			}))
			if err != nil {
				if isRecordDecodeErr(err) {
					if corrupt == nil {
						corrupt = make(map[string]error)
					}
					corrupt[idOf(item.Record)] = err
					continue
				}
				rows.Close()
				return nil, err
			}
			item.ActivityAt = parseTime(activity)
			out[idOf(item.Record)] = item
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if len(corrupt) > 0 {
		return out, &CorruptRecordsError{Kind: kind, Errors: corrupt}
	}
	return out, nil
}

// ListRecordIDs returns only the ids of records of kind matching f, skipping
// COUNT(*), ActiveJobID/ActivityAt subqueries and JSON artwork/override decoding.
func (s *Store) ListRecordIDs(ctx context.Context, kind domain.ResourceKind, f RecordFilter) ([]string, error) {
	table, err := recordTable(kind)
	if err != nil {
		return nil, err
	}
	where, args, err := recordWhere(kind, f)
	if err != nil {
		return nil, err
	}
	query := `SELECT r.id FROM ` + table + ` r` + where
	if f.Limit > 0 {
		query += ` LIMIT ? OFFSET ?`
		args = append(args, f.Limit, f.Offset)
	}
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func listRecords[T any](ctx context.Context, s *Store, kind domain.ResourceKind, columns string, f RecordFilter,
	scan func(jobScanner) (T, error)) ([]RecordListItem[T], int, error) {
	table, err := recordTable(kind)
	if err != nil {
		return nil, 0, err
	}
	where, args, err := recordWhere(kind, f)
	if err != nil {
		return nil, 0, err
	}
	tx, err := s.readTx(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` r`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	query, queryArgs, err := listRecordsQuery(kind, table, columns, f, where, args)
	if err != nil {
		return nil, 0, err
	}
	rows, err := tx.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []RecordListItem[T]{}
	for rows.Next() {
		var item RecordListItem[T]
		var activity string
		item.Record, err = scan(scannerFunc(func(dest ...any) error {
			return rows.Scan(append(dest, &item.ActiveJobID, &activity)...)
		}))
		if err != nil {
			return nil, 0, err
		}
		item.ActivityAt = parseTime(activity)
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func listRecordsQuery(kind domain.ResourceKind, table, columns string, f RecordFilter, where string, args []any) (string, []any, error) {
	order, err := recordOrder(kind, f.Sort)
	if err != nil {
		return "", nil, err
	}
	projection, from := qualifyColumns("r.", columns), table+" r"
	if kind == domain.ResourceMusicVideo {
		projection += videoFileColumns
		from += videoFileJoin
	}
	query := `SELECT ` + projection + `,
		COALESCE((SELECT j.id FROM runs j WHERE j.resource_kind = '` + string(kind) + `' AND j.resource_id = r.id AND j.status IN ('queued','running') LIMIT 1), ''),
		r.activity_at
		FROM ` + from + where + ` ORDER BY ` + order
	if f.Limit > 0 {
		query += ` LIMIT ? OFFSET ?`
		args = append(args, f.Limit, f.Offset)
	}
	return query, args, nil
}

// qualifyColumns qualifies each column of a comma-separated list.
func qualifyColumns(prefix, columns string) string {
	parts := strings.Split(columns, ",")
	for i, p := range parts {
		parts[i] = prefix + strings.TrimSpace(p)
	}
	return strings.Join(parts, ", ")
}

func recordWhere(kind domain.ResourceKind, f RecordFilter) (string, []any, error) {
	var conds []string
	var args []any
	if len(f.States) > 0 {
		conds = append(conds, `r.state IN (`+placeholders(len(f.States))+`)`)
		for _, st := range f.States {
			args = append(args, string(st))
		}
	}
	var flagConds []string
	for _, flag := range f.Flags {
		switch flag {
		case FlagFailed:
			flagConds = append(flagConds, `(r.tracks_failed > 0 OR r.catalog_state <> 'ok' OR `+allUnavailableRecordSQL(kind, "r.")+`)`)
		case FlagGivenUp:
			flagConds = append(flagConds, `r.tracks_given_up > 0`)
		case FlagMissing:
			flagConds = append(flagConds, `r.tracks_missing > 0`)
		case FlagPaused:
			flagConds = append(flagConds, `r.paused = 1`)
		case FlagUnresolved:
			flagConds = append(flagConds, `r.resolved_at IS NULL`)
		case FlagWaiting:
			flagConds = append(flagConds, `EXISTS (SELECT 1 FROM files w WHERE w.owner_id = r.id AND `+waitingSlotSQL(kind)+`)`)
			args = append(args, formatTime(f.Now))
		default:
			return "", nil, fmt.Errorf("unknown record flag %q", flag)
		}
	}
	if len(flagConds) > 0 {
		conds = append(conds, `(`+strings.Join(flagConds, ` OR `)+`)`)
	}
	if f.Source != "" {
		conds = append(conds, `EXISTS (SELECT 1 FROM resource_sources s WHERE s.resource_kind = '`+string(kind)+`' AND s.resource_id = r.id AND s.source = ?)`)
		args = append(args, string(f.Source))
	}
	if f.ExcludePausedIncomplete {
		conds = append(conds, `NOT (r.paused = 1 AND (r.state <> 'complete' OR EXISTS (SELECT 1 FROM `+unfinishedSlotJoinSQL(kind, "r.id")+`)))`)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + escapeLike(q) + "%"
		if kind == domain.ResourceAlbum || kind == domain.ResourceMusicVideo {
			conds = append(conds, `(r.name LIKE ? ESCAPE '\' OR r.artist_name LIKE ? ESCAPE '\' OR r.id = ?)`)
		} else {
			conds = append(conds, `(r.name LIKE ? ESCAPE '\' OR r.curator_name LIKE ? ESCAPE '\' OR r.id = ?)`)
		}
		args = append(args, like, like, q)
	}
	if len(conds) == 0 {
		return "", args, nil
	}
	return ` WHERE ` + strings.Join(conds, ` AND `), args, nil
}

func recordOrder(kind domain.ResourceKind, sort RecordSort) (string, error) {
	switch sort {
	case "", SortAdded:
		return `r.added_at DESC, r.id`, nil
	case SortName:
		return `r.name COLLATE NOCASE, r.id`, nil
	case SortArtist:
		if kind == domain.ResourcePlaylist {
			return `r.curator_name COLLATE NOCASE, r.name COLLATE NOCASE, r.id`, nil
		}
		return `r.artist_name COLLATE NOCASE, r.name COLLATE NOCASE, r.id`, nil
	case SortRelease:
		if kind == domain.ResourcePlaylist {
			return `r.last_modified DESC, r.id`, nil
		}
		return `r.release_date DESC, r.id`, nil
	case SortActivity:
		return `r.activity_at DESC, r.id`, nil
	}
	return "", fmt.Errorf("unknown record sort %q", sort)
}

// RecordCounts is how many records of one kind are in each state and carry
// each flag.
type RecordCounts struct {
	Total  int                        `json:"total"`
	States map[domain.RecordState]int `json:"states"`
	Flags  map[RecordFlag]int         `json:"flags"`
}

// CountRecords counts the records of kind per state and per flag.
func (s *Store) CountRecords(ctx context.Context, kind domain.ResourceKind, now time.Time) (RecordCounts, error) {
	table, err := recordTable(kind)
	if err != nil {
		return RecordCounts{}, err
	}
	out := RecordCounts{
		States: map[domain.RecordState]int{domain.RecordNone: 0, domain.RecordPartial: 0, domain.RecordComplete: 0},
		Flags:  map[RecordFlag]int{},
	}
	var none, partial, complete, failed, givenUp, missing, paused, unresolved, waiting int
	err = s.readDB.QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(state = 'none'), 0), COALESCE(SUM(state = 'partial'), 0), COALESCE(SUM(state = 'complete'), 0),
		COALESCE(SUM(tracks_failed > 0 OR catalog_state <> 'ok' OR `+allUnavailableRecordSQL(kind, "")+`), 0), COALESCE(SUM(tracks_given_up > 0), 0), COALESCE(SUM(tracks_missing > 0), 0),
		COALESCE(SUM(paused = 1), 0), COALESCE(SUM(resolved_at IS NULL), 0),
		(SELECT COUNT(DISTINCT w.owner_id) FROM files w WHERE `+waitingSlotSQL(kind)+`)
		FROM `+table, formatTime(now)).Scan(
		&out.Total, &none, &partial, &complete, &failed, &givenUp, &missing, &paused, &unresolved, &waiting)
	if err != nil {
		return RecordCounts{}, err
	}
	out.States[domain.RecordNone], out.States[domain.RecordPartial], out.States[domain.RecordComplete] = none, partial, complete
	out.Flags[FlagFailed], out.Flags[FlagGivenUp], out.Flags[FlagMissing] = failed, givenUp, missing
	out.Flags[FlagPaused], out.Flags[FlagUnresolved], out.Flags[FlagWaiting] = paused, unresolved, waiting
	return out, nil
}

// CountPending counts pending adds per state.
func (s *Store) CountPending(ctx context.Context) (map[domain.PendingAddState]int, error) {
	out := map[domain.PendingAddState]int{domain.PendingAddPending: 0, domain.PendingAddFailed: 0}
	rows, err := s.readDB.QueryContext(ctx, `SELECT state, COUNT(*) FROM pending_adds GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		out[domain.PendingAddState(state)] = n
	}
	return out, rows.Err()
}

// GetPending returns one pending add, or ErrPendingNotFound.
func (s *Store) GetPending(ctx context.Context, id int64) (domain.PendingAdd, error) {
	p, err := scanPending(s.readDB.QueryRowContext(ctx, `SELECT `+pendingColumns+` FROM pending_adds WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return domain.PendingAdd{}, ErrPendingNotFound
	}
	return p, err
}

// RecordMarks returns the marks of the records of kind among ids, keyed by
// id; an id without a record is absent.
func (s *Store) RecordMarks(ctx context.Context, kind domain.ResourceKind, ids []string) (map[string]domain.ResourceMark, error) {
	return recordMarks(ctx, s.readDB, kind, ids)
}

func recordMarks(ctx context.Context, q rowsQueryer, kind domain.ResourceKind, ids []string) (map[string]domain.ResourceMark, error) {
	out := map[string]domain.ResourceMark{}
	if len(ids) == 0 {
		return out, nil
	}
	table, err := recordTable(kind)
	if err != nil {
		return nil, err
	}
	withheld, wantedAll := `0`, `1`
	if kind == domain.ResourceAlbum {
		withheld, wantedAll = `r.withheld_count`, `r.wanted_all`
	}
	var extra, join string
	if kind == domain.ResourceMusicVideo {
		extra, join = videoFileColumns, videoFileJoin
	}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := q.QueryContext(ctx, `SELECT r.id, r.state, r.tracks_done, r.tracks_wanted, `+withheld+`, `+wantedAll+`, r.paused,
		COALESCE((SELECT j.id FROM runs j WHERE j.resource_kind = '`+string(kind)+`' AND j.resource_id = r.id AND j.status IN ('queued','running') LIMIT 1), '')
		`+extra+` FROM `+table+` r`+join+` WHERE r.id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		m := domain.ResourceMark{Kind: kind}
		var state string
		dest := []any{&m.ID, &state, &m.TracksDone, &m.TracksWanted, &m.WithheldCount, &m.WantedAll, &m.Paused, &m.ActiveJobID}
		var file videoFileRow
		if kind == domain.ResourceMusicVideo {
			dest = append(dest, &file.codec, &file.quality, &file.size, &file.run)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		m.File = file.spec()
		m.State = domain.RecordState(state)
		out[m.ID] = m
	}
	return out, rows.Err()
}

// SongMarks returns, for each of songIDs an album record holds, that record's
// mark with the song's main slot state. A song two album records hold is
// marked with the one that has it done, else the first by id.
func (s *Store) SongMarks(ctx context.Context, songIDs []string) (map[string]domain.ResourceMark, error) {
	out := map[string]domain.ResourceMark{}
	if len(songIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(songIDs))
	for _, id := range songIDs {
		args = append(args, id)
	}
	tx, err := s.readTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT t.song_id, t.album_id, COALESCE(f.audio_state, '') FROM tracks t
		LEFT JOIN files f ON f.owner_kind = 'album' AND f.owner_id = t.album_id AND f.song_id = t.song_id AND f.slot = 'main'
		WHERE t.song_id IN (`+placeholders(len(songIDs))+`) ORDER BY t.song_id, COALESCE(f.audio_state, '') <> 'done', t.album_id`, args...)
	if err != nil {
		return nil, err
	}
	type hold struct{ album, state string }
	first := map[string]hold{}
	var albums []string
	for rows.Next() {
		var song string
		var h hold
		if err := rows.Scan(&song, &h.album, &h.state); err != nil {
			rows.Close()
			return nil, err
		}
		if _, seen := first[song]; !seen {
			first[song] = h
			albums = append(albums, h.album)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	marks, err := recordMarks(ctx, tx, domain.ResourceAlbum, albums)
	if err != nil {
		return nil, err
	}
	for song, h := range first {
		if m, ok := marks[h.album]; ok {
			m.SongState = domain.AudioState(h.state)
			out[song] = m
		}
	}
	return out, nil
}

// AlbumTrackStates returns the main slot state of each track of an album
// record, keyed by song id.
func (s *Store) AlbumTrackStates(ctx context.Context, albumID string) (map[string]domain.AudioState, error) {
	return s.RecordTrackStates(ctx, domain.ResourceAlbum, albumID)
}

// RecordTrackStates returns the main slot state of each track of a record
// of kind, keyed by song id.
func (s *Store) RecordTrackStates(ctx context.Context, kind domain.ResourceKind, id string) (map[string]domain.AudioState, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT song_id, audio_state FROM files WHERE owner_kind = ? AND owner_id = ? AND slot = 'main'`, string(kind), id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]domain.AudioState{}
	for rows.Next() {
		var song, state string
		if err := rows.Scan(&song, &state); err != nil {
			return nil, err
		}
		out[song] = domain.AudioState(state)
	}
	return out, rows.Err()
}

// unfinishedSlotJoinSQL returns the FROM+WHERE fragment matching any wanted/
// available slot (including secondary quality slots) that still has unfinished
// work for the record identified by ownerExpr.
func unfinishedSlotJoinSQL(kind domain.ResourceKind, ownerExpr string) string {
	switch kind {
	case domain.ResourceAlbum:
		return `files f JOIN tracks t ON t.album_id = f.owner_id AND t.song_id = f.song_id WHERE f.owner_kind = 'album' AND f.owner_id = ` + ownerExpr + ` AND t.wanted = 1 AND t.availability = 'available' AND f.audio_state IN ('pending', 'running', 'failed', 'missing')`
	case domain.ResourcePlaylist:
		return `files f JOIN playlist_tracks t ON t.playlist_id = f.owner_id AND t.song_id = f.song_id WHERE f.owner_kind = 'playlist' AND f.owner_id = ` + ownerExpr + ` AND t.removed_at IS NULL AND t.availability = 'available' AND f.audio_state IN ('pending', 'running', 'failed', 'missing')`
	default:
		return `files f WHERE f.owner_kind = '` + string(kind) + `' AND f.owner_id = ` + ownerExpr + ` AND f.audio_state IN ('pending', 'running', 'failed', 'missing')`
	}
}

// allUnavailableRecordSQL matches a resolved record whose wanted tracks all
// ended unavailable (so rollup reports state='none' and tracks_wanted=0).
func allUnavailableRecordSQL(kind domain.ResourceKind, prefix string) string {
	return `(` + prefix + `resolved_at IS NOT NULL AND ` + prefix + `state = 'none' AND ` + prefix + `tracks_wanted = 0 AND EXISTS (SELECT 1 FROM files u WHERE u.owner_kind = '` + string(kind) + `' AND u.owner_id = ` + prefix + `id AND u.slot = 'main' AND u.audio_state = 'unavailable'))`
}
