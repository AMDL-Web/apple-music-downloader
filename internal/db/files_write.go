package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"amdl/internal/domain"
	"amdl/internal/format"
	"amdl/internal/pathformat"
)

// ErrPathTaken matches every *PathTakenError.
var ErrPathTaken = errors.New("path_taken")

// ErrMainNotDone is returned by RequestSlot while the track's main slot is
// not done: another quality is always a second copy of a downloaded track.
var ErrMainNotDone = errors.New("main_not_done")

// ErrQualityPresent is returned by RequestSlot when the main slot already
// holds that codec, or holds a file whose codec is unknown.
var ErrQualityPresent = errors.New("quality_present")

// ErrOverwriteChanged is returned by ResetFiles / ResetFilesDetail when a
// caller provided an explicit ReplaceSlots confirmation set and at least one
// resetting slot now has an existing file outside that confirmed set.
var ErrOverwriteChanged = errors.New("overwrite_changed")

// PathTakenError reports that another slot already holds the output path.
type PathTakenError struct {
	Path  string
	Owner domain.FileKey
}

func (e *PathTakenError) Error() string {
	return fmt.Sprintf("path_taken: %s is held by %s %s song %s slot %s", e.Path, e.Owner.OwnerKind, e.Owner.OwnerID, e.Owner.SongID, e.Owner.Slot)
}

func (e *PathTakenError) Is(target error) bool { return target == ErrPathTaken }

// NonRetryable reports true: the other slot keeps the path until a template
// change or a reset, so a later run would only meet it again.
func (e *PathTakenError) NonRetryable() bool { return true }

// Retry backoff across runs: a slot that failed n times is due again
// retryBackoffBase × 4^(n−1) after the failure (30 min, then 2 h).
const retryBackoffBase = 30 * time.Minute

func retryBackoff(failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	return retryBackoffBase * time.Duration(math.Pow(4, float64(failures-1)))
}

// ClaimPath claims path for a slot before its download: in one transaction it
// fails with a *PathTakenError when another slot holds the path, else stores
// the path (relative to the downloads dir when under it), sets the slot
// running and names the run. The caller holds the pipeline's output lock.
func (s *Store) ClaimPath(ctx context.Context, key domain.FileKey, path, runID string, now time.Time) error {
	if path == "" {
		return fmt.Errorf("claim path for %s/%s: empty path", key.OwnerID, key.SongID)
	}
	stored := s.storedPath(path)
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		if err := checkPathFree(ctx, tx, key, stored); err != nil {
			return struct{}{}, err
		}
		var prevState, prevPath, completedAt string
		if err := tx.QueryRowContext(ctx, `SELECT audio_state, path, COALESCE(completed_at, '') FROM files WHERE `+fileKeyWhere, fileKeyArgs(key)...).Scan(&prevState, &prevPath, &completedAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return struct{}{}, ErrFileNotFound
			}
			return struct{}{}, err
		}
		// On a cross-extension Reset of an already-completed track (e.g. .m4a ->
		// .flac), keep the old completed path in SQLite until MarkFileDone
		// commits the replacement so a failed/cancelled attempt never loses the
		// old path on retry.
		claimPath := stored
		if completedAt != "" && prevPath != "" && prevPath != stored {
			claimPath = prevPath
		}
		// Pending and running contribute identically, the common claim path.
		counted := prevState != string(domain.AudioPending) && prevState != string(domain.AudioRunning)
		var change rollupChange
		if counted {
			var err error
			change, err = captureSong(ctx, tx, key)
			if err != nil {
				return struct{}{}, err
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE files SET path = ?, path_fold = ?, audio_state = 'running', last_run_id = ?, updated_at = ? WHERE `+fileKeyWhere,
			append([]any{claimPath, pathformat.FoldPath(claimPath), runID, formatTime(now)}, fileKeyArgs(key)...)...)
		if err := requireFileRow(res, err); err != nil {
			return struct{}{}, err
		}
		if counted {
			return struct{}{}, change.apply(ctx, tx, now)
		}
		return struct{}{}, nil
	})
	return err
}

// Include the partial index predicate explicitly; path = ? alone makes
// SQLite scan the entire files table for every claim and completion.
const pathHolderSQL = `SELECT owner_kind, owner_id, song_id, slot FROM files WHERE path <> '' AND path = ?
		AND NOT (` + fileKeyWhere + `)`

func checkPathFree(ctx context.Context, tx *sql.Tx, key domain.FileKey, stored string) error {
	var holder domain.FileKey
	var kind string
	err := tx.QueryRowContext(ctx, pathHolderSQL, append([]any{stored}, fileKeyArgs(key)...)...).Scan(&kind, &holder.OwnerID, &holder.SongID, &holder.Slot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	holder.OwnerKind = domain.ResourceKind(kind)
	return &PathTakenError{Path: stored, Owner: holder}
}

// FileOutcome is what landed for a slot.
type FileOutcome struct {
	// Path is where the file is. Empty keeps the claimed path; a new path is
	// claimed as ClaimPath does, so a file already at the target can be
	// adopted as done.
	Path          string
	Codec         string
	QualityLabel  string
	BitDepth      int
	SampleRate    int
	Bitrate       int
	FileSize      int64
	ALACDamage    *domain.ALACDamage
	CodecFallback *domain.CodecFallback
	LyricsState   domain.LyricsStatus
	RunID         string
	Now           time.Time
}

// MarkFileDone records a slot's file as done, clears its failures and
// updates the record's rollup, in one transaction.
func (s *Store) MarkFileDone(ctx context.Context, key domain.FileKey, out FileOutcome) error {
	stored := s.storedPath(out.Path)
	rev, err := withTx(ctx, s.db, func(tx *sql.Tx) (uint64, error) {
		if stored != "" {
			if err := checkPathFree(ctx, tx, key, stored); err != nil {
				return 0, err
			}
		}
		change, err := captureSong(ctx, tx, key)
		if err != nil {
			return 0, err
		}
		stamp := formatTime(out.Now)
		storedFold := pathformat.FoldPath(stored)
		res, err := tx.ExecContext(ctx, `UPDATE files SET audio_state = 'done', path = CASE WHEN ? <> '' THEN ? ELSE path END,
				path_fold = CASE WHEN ? <> '' THEN ? ELSE path_fold END,
				codec = ?, quality_label = ?, bit_depth = ?, sample_rate = ?, bitrate = ?, file_size = ?, alac_damage = ?, codec_fallback = ?, lyrics_state = ?,
				failures = 0, next_attempt_at = NULL, last_error = '', last_run_id = ?, completed_at = ?, updated_at = ?
			WHERE `+fileKeyWhere,
			append([]any{stored, stored, stored, storedFold, out.Codec, out.QualityLabel, out.BitDepth, out.SampleRate, out.Bitrate, out.FileSize, out.ALACDamage.MarshalColumn(), out.CodecFallback.MarshalColumn(), string(out.LyricsState),
				out.RunID, stamp, stamp}, fileKeyArgs(key)...)...)
		if err := requireFileRow(res, err); err != nil {
			return 0, err
		}
		if out.RunID != "" && out.QualityLabel != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE run_items SET quality_label = ? WHERE job_id = ? AND adam_id = ? AND slot = ?`,
				out.QualityLabel, out.RunID, key.SongID, itemSlot(key.Slot)); err != nil {
				return 0, err
			}
		}
		if err := change.apply(ctx, tx, out.Now); err != nil {
			return 0, err
		}
		return bumpFilesRevTx(ctx, tx, metaFilesExtRevKey, out.Now)
	})
	if err == nil && rev > 0 {
		storeMaxUint64(&s.filesExtRev, rev)
	}
	return err
}

// FileFailure is how a run ended a slot without a file.
type FileFailure struct {
	Error string
	RunID string
	Now   time.Time
	// GiveUpAfter is download.give_up_after_runs: the failure count at which
	// the slot is given up; 0 never gives up.
	GiveUpAfter int
	// NonRetryable gives up at once.
	NonRetryable bool
}

// MarkFileFailed counts a run's failure of a slot: failures + 1 and the next
// attempt after the backoff, or given_up when the count reaches GiveUpAfter
// or the error is not retryable. It returns the slot's new state.
func (s *Store) MarkFileFailed(ctx context.Context, key domain.FileKey, f FileFailure) (domain.AudioState, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) (domain.AudioState, error) {
		var failures int
		err := tx.QueryRowContext(ctx, `SELECT failures FROM files WHERE `+fileKeyWhere, fileKeyArgs(key)...).Scan(&failures)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrFileNotFound
		}
		if err != nil {
			return "", err
		}
		failures++
		state := domain.AudioFailed
		var next any = formatTime(f.Now.Add(retryBackoff(failures)))
		if f.NonRetryable || (f.GiveUpAfter > 0 && failures >= f.GiveUpAfter) {
			state, next = domain.AudioGivenUp, nil
		}
		change, err := captureSong(ctx, tx, key)
		if err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE files SET audio_state = ?, failures = ?, next_attempt_at = ?, last_error = ?, last_run_id = ?, updated_at = ?
			WHERE `+fileKeyWhere,
			append([]any{string(state), failures, next, f.Error, f.RunID, formatTime(f.Now)}, fileKeyArgs(key)...)...); err != nil {
			return "", err
		}
		return state, change.apply(ctx, tx, f.Now)
	})
}

// FailPendingOrRunningFiles fails every slot in keys that is currently pending
// or running in a single transaction, updating each affected record's rollup
// once at the end. Missing slots or slots already in another state are skipped.
func (s *Store) FailPendingOrRunningFiles(ctx context.Context, keys []domain.FileKey, f FileFailure) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	return withTx(ctx, s.db, func(tx *sql.Tx) (int, error) {
		sel, err := tx.PrepareContext(ctx, `SELECT audio_state, failures FROM files WHERE `+fileKeyWhere)
		if err != nil {
			return 0, err
		}
		defer sel.Close()
		upd, err := tx.PrepareContext(ctx, `UPDATE files SET audio_state = ?, failures = ?, next_attempt_at = ?, last_error = ?, last_run_id = ?, updated_at = ? WHERE `+fileKeyWhere)
		if err != nil {
			return 0, err
		}
		defer upd.Close()

		batch := rollupBatch{}
		for _, key := range keys {
			batch.add(key)
		}
		changes, err := batch.capture(ctx, tx)
		if err != nil {
			return 0, err
		}
		stamp := formatTime(f.Now)
		affected := map[domain.ResourceRef]bool{}
		count := 0
		for _, key := range keys {
			var (
				audioState string
				failures   int
			)
			err := sel.QueryRowContext(ctx, fileKeyArgs(key)...).Scan(&audioState, &failures)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return 0, err
			}
			if audioState != string(domain.AudioPending) && audioState != string(domain.AudioRunning) {
				continue
			}
			failures++
			state := domain.AudioFailed
			var next any = formatTime(f.Now.Add(retryBackoff(failures)))
			if f.NonRetryable || (f.GiveUpAfter > 0 && failures >= f.GiveUpAfter) {
				state, next = domain.AudioGivenUp, nil
			}
			args := append([]any{string(state), failures, next, f.Error, f.RunID, stamp}, fileKeyArgs(key)...)
			if _, err := upd.ExecContext(ctx, args...); err != nil {
				return 0, err
			}
			affected[domain.ResourceRef{Kind: key.OwnerKind, ID: key.OwnerID}] = true
			count++
		}
		for ref := range affected {
			if err := changes[ref].apply(ctx, tx, f.Now); err != nil {
				return 0, err
			}
		}
		return count, nil
	})
}

// MarkFileUnavailable records that the track does not offer the slot's codec.
// It is not retried and counts no failure.
func (s *Store) MarkFileUnavailable(ctx context.Context, key domain.FileKey, runID string, now time.Time) error {
	return s.setFileState(ctx, key, `audio_state = 'unavailable', next_attempt_at = NULL, last_run_id = ?`, []any{runID}, now)
}

// SetFileLyricsState records a lyrics refresh of a done slot. The audio
// state and the file are left as they are; rollups do not depend on
// lyrics_state, so no rollup recomputation is needed.
func (s *Store) SetFileLyricsState(ctx context.Context, key domain.FileKey, state domain.LyricsStatus, now time.Time) error {
	all := append([]any{string(state), formatTime(now)}, fileKeyArgs(key)...)
	res, err := s.db.ExecContext(ctx, `UPDATE files SET lyrics_state = ?, updated_at = ? WHERE `+fileKeyWhere, all...)
	return requireFileRow(res, err)
}

const doneFileWhere = fileKeyWhere + ` AND audio_state = 'done' AND path = ? AND COALESCE(completed_at, '') = ?`

func (f DoneFile) matchArgs() []any {
	return append(fileKeyArgs(f.Key), f.StoredPath, f.CompletedAt)
}

// MarkFileMissing marks the current slot missing as of now. Background
// checks must instead pass their original snapshot to MarkFilesMissing,
// even for a single file.
func (s *Store) MarkFileMissing(ctx context.Context, key domain.FileKey, now time.Time) (bool, error) {
	file := DoneFile{Key: key}
	err := s.readDB.QueryRowContext(ctx, `SELECT path, COALESCE(completed_at, '') FROM files WHERE `+fileKeyWhere+` AND audio_state = 'done' AND (completed_at IS NULL OR completed_at <= ?)`,
		append(fileKeyArgs(key), formatTime(now))...).Scan(&file.StoredPath, &file.CompletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	changed, err := s.MarkFilesMissing(ctx, []DoneFile{file}, now)
	return len(changed) != 0, err
}

// MarkFilesMissing skips slots changed since the scan. It returns only
// affected records, in deterministic order of first occurrence.
func (s *Store) MarkFilesMissing(ctx context.Context, files []DoneFile, now time.Time) ([]domain.ResourceRef, error) {
	if len(files) == 0 {
		return nil, nil
	}
	var rev uint64
	changed, err := withTx(ctx, s.db, func(tx *sql.Tx) ([]domain.ResourceRef, error) {
		stmt, err := tx.PrepareContext(ctx, `UPDATE files SET audio_state = 'missing', checked_at = ?, updated_at = ? WHERE `+doneFileWhere)
		if err != nil {
			return nil, err
		}
		defer stmt.Close()
		batch := rollupBatch{}
		for _, file := range files {
			batch.add(file.Key)
		}
		changes, err := batch.capture(ctx, tx)
		if err != nil {
			return nil, err
		}
		stamp := formatTime(now)
		seen := map[domain.ResourceRef]bool{}
		var changed []domain.ResourceRef
		for _, file := range files {
			res, err := stmt.ExecContext(ctx, append([]any{stamp, stamp}, file.matchArgs()...)...)
			if err != nil {
				return nil, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return nil, err
			}
			if n > 0 {
				ref := domain.ResourceRef{Kind: file.Key.OwnerKind, ID: file.Key.OwnerID}
				if !seen[ref] {
					seen[ref] = true
					changed = append(changed, ref)
				}
			}
		}
		for _, ref := range changed {
			if err := changes[ref].apply(ctx, tx, now); err != nil {
				return nil, err
			}
		}
		if len(changed) > 0 {
			if rev, err = bumpFilesRevTx(ctx, tx, metaFilesExtRevKey, now); err != nil {
				return nil, err
			}
		}
		return changed, nil
	})
	if err == nil && rev > 0 {
		storeMaxUint64(&s.filesExtRev, rev)
	}
	return changed, err
}

func (s *Store) setFileState(ctx context.Context, key domain.FileKey, set string, args []any, now time.Time) error {
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		change, err := captureSong(ctx, tx, key)
		if err != nil {
			return struct{}{}, err
		}
		all := append(append(args, formatTime(now)), fileKeyArgs(key)...)
		res, err := tx.ExecContext(ctx, `UPDATE files SET `+set+`, updated_at = ? WHERE `+fileKeyWhere, all...)
		if err := requireFileRow(res, err); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, change.apply(ctx, tx, now)
	})
	return err
}

func isMusicVideoTrackTx(ctx context.Context, tx *sql.Tx, kind domain.ResourceKind, ownerID, songID string) (bool, error) {
	var query string
	switch kind {
	case domain.ResourceAlbum:
		query = `SELECT COALESCE(kind, 'song') FROM tracks WHERE album_id = ? AND song_id = ?`
	case domain.ResourcePlaylist:
		query = `SELECT COALESCE(kind, 'song') FROM playlist_tracks WHERE playlist_id = ? AND song_id = ?`
	default:
		return false, nil
	}
	var trackKind string
	err := tx.QueryRowContext(ctx, query, ownerID, songID).Scan(&trackKind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return trackKind == string(domain.ResourceMusicVideo), nil
}

// RequestSlot adds another quality of a track, pending. key.Slot is a codec
// id. The main slot must be done (ErrMainNotDone) and hold another codec
// (ErrQualityPresent); a main slot whose codec is unknown counts as holding
// it. An existing slot is left as it is.
func (s *Store) RequestSlot(ctx context.Context, key domain.FileKey, now time.Time) error {
	if key.Slot == "" || key.Slot == domain.SlotMain {
		return fmt.Errorf("request slot: %q is not a codec", key.Slot)
	}
	if key.OwnerKind == domain.ResourceMusicVideo {
		return fmt.Errorf("request slot: additional audio quality slots are not supported for music videos")
	}
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		if isMV, err := isMusicVideoTrackTx(ctx, tx, key.OwnerKind, key.OwnerID, key.SongID); err != nil {
			return struct{}{}, err
		} else if isMV {
			return struct{}{}, ErrQualityPresent
		}
		main := key
		main.Slot = domain.SlotMain
		var state, codec string
		err := tx.QueryRowContext(ctx, `SELECT audio_state, codec FROM files WHERE `+fileKeyWhere, fileKeyArgs(main)...).Scan(&state, &codec)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && state != string(domain.AudioDone)) {
			return struct{}{}, ErrMainNotDone
		}
		if err != nil {
			return struct{}{}, err
		}
		// A done main slot with no codec holds a file whose quality amdl
		// does not know: one adopted at the track's path whose boxes could
		// not be read or name only the AAC kind
		// (internal/media#adoptedCodec), or a 1.x item that stored none. It
		// may be exactly the asked-for quality, and a second
		// slot would then download a byte-identical copy under a
		// quality-suffixed name, so it counts as the track's copy of every
		// quality until its codec is known.
		if codecSatisfiesSlot(codec, key.Slot) {
			return struct{}{}, ErrQualityPresent
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO files(owner_kind, owner_id, song_id, slot, audio_state, updated_at)
			VALUES(?, ?, ?, ?, 'pending', ?)`, string(key.OwnerKind), key.OwnerID, key.SongID, key.Slot, formatTime(now)); err != nil {
			return struct{}{}, err
		}
		// Adding a pending non-main slot never alters rollup counters
		// (done/failed/given_up/missing/unavailable), so no rollup scan is needed.
		return struct{}{}, nil
	})
	return err
}

// RequestSlots adds slot (a codec id) as a pending extra slot for each eligible
// track of record kind/ownerID in one transaction: every track in songIDs, or
// every track with a main slot when songIDs is empty. It matches RequestSlot's
// rules and returns an error only when no track took the slot (ErrMainNotDone
// or ErrQualityPresent).
func (s *Store) RequestSlots(ctx context.Context, kind domain.ResourceKind, ownerID string, songIDs []string, slot string, now time.Time) error {
	if slot == "" || slot == domain.SlotMain {
		return fmt.Errorf("request slot: %q is not a codec", slot)
	}
	if kind == domain.ResourceMusicVideo {
		return fmt.Errorf("request slot: additional audio quality slots are not supported for music videos")
	}
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		type mainInfo struct {
			state string
			codec string
		}
		mains := map[string]mainInfo{}
		var query string
		switch kind {
		case domain.ResourceAlbum:
			query = `SELECT f.song_id, f.audio_state, f.codec FROM files f
				LEFT JOIN tracks t ON t.album_id = f.owner_id AND t.song_id = f.song_id
				WHERE f.owner_kind = ? AND f.owner_id = ? AND f.slot = 'main'
				  AND COALESCE(t.kind, 'song') != 'music-video'`
		case domain.ResourcePlaylist:
			query = `SELECT f.song_id, f.audio_state, f.codec FROM files f
				LEFT JOIN playlist_tracks pt ON pt.playlist_id = f.owner_id AND pt.song_id = f.song_id
				WHERE f.owner_kind = ? AND f.owner_id = ? AND f.slot = 'main'
				  AND COALESCE(pt.kind, 'song') != 'music-video'`
		default:
			query = `SELECT song_id, audio_state, codec FROM files WHERE owner_kind = ? AND owner_id = ? AND slot = 'main'`
		}
		rows, err := tx.QueryContext(ctx, query, string(kind), ownerID)
		if err != nil {
			return struct{}{}, err
		}
		var allSongs []string
		for rows.Next() {
			var songID, state, codec string
			if err := rows.Scan(&songID, &state, &codec); err != nil {
				rows.Close()
				return struct{}{}, err
			}
			mains[songID] = mainInfo{state: state, codec: codec}
			allSongs = append(allSongs, songID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return struct{}{}, err
		}
		rows.Close()

		targets := songIDs
		if len(targets) == 0 {
			targets = allSongs
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO files(owner_kind, owner_id, song_id, slot, audio_state, updated_at)
			VALUES(?, ?, ?, ?, 'pending', ?)`)
		if err != nil {
			return struct{}{}, err
		}
		defer stmt.Close()

		stamp := formatTime(now)
		var firstErr error
		took := 0
		for _, songID := range targets {
			info, ok := mains[songID]
			if !ok || info.state != string(domain.AudioDone) {
				if firstErr == nil {
					firstErr = ErrMainNotDone
				}
				continue
			}
			if codecSatisfiesSlot(info.codec, slot) {
				if firstErr == nil {
					firstErr = ErrQualityPresent
				}
				continue
			}
			if _, err := stmt.ExecContext(ctx, string(kind), ownerID, songID, slot, stamp); err != nil {
				return struct{}{}, err
			}
			took++
		}
		if took == 0 {
			if firstErr == nil {
				return struct{}{}, ErrMainNotDone
			}
			return struct{}{}, firstErr
		}
		return struct{}{}, nil
	})
	return err
}

// FileReset selects the slots ResetFiles re-arms: every slot of the record,
// or only SongIDs, only Slot when set, and only slots in States when set.
type FileReset struct {
	Kind    domain.ResourceKind
	ID      string
	SongIDs []string
	Slot    string
	States  []domain.AudioState
	// QualityPriority, when set, becomes the main slots' codec order.
	QualityPriority []string
	// EffectivePriority and CodecAlternative supply the record's effective
	// codec policy (runtime config with record overrides applied) so implicit
	// resets reject ErrQualityPresent atomically before mutating SQLite.
	// Nil EffectivePriority skips the effective-policy check for direct callers
	// without config context.
	EffectivePriority []string
	CodecAlternative  *bool
	// ReplaceSlots, when non-nil, lists the "<song_id>:<slot>" keys whose
	// existing files the caller confirmed overwriting. Any resetting slot that
	// currently has an existing file outside this set aborts with
	// ErrOverwriteChanged before any write. Nil keeps legacy behavior.
	ReplaceSlots *[]string
	// SkipConflictingSecondary, when true on a joint reset (Slot == "" and
	// QualityPriority empty), leaves secondary quality slots that collide with
	// their track's active or resetting main slot untouched instead of aborting
	// the entire reset with ErrQualityPresent. Non-conflicting slots (including
	// the main slot and other secondary codecs) are still reset atomically.
	SkipConflictingSecondary bool
	Now                      time.Time
}

// FileResetResult reports the slots ResetFilesDetail re-armed and which of
// those slots already had an existing completed file before the reset.
type FileResetResult struct {
	Slots        int64
	ReplaceSlots []domain.FileKey
}

func matchesAudioStates(state domain.AudioState, filter []domain.AudioState) bool {
	return len(filter) == 0 || slices.Contains(filter, state)
}

func parseQualityPriority(raw string) []string {
	if raw == "" {
		return nil
	}
	var prio []string
	if json.Unmarshal([]byte(raw), &prio) != nil {
		return nil
	}
	return prio
}

// ResetFiles sets the selected slots pending with no failures, keeping their
// stored paths so a re-download replaces the file where it is. A record with
// a queued or running run is refused with ErrRunActive. It returns the number
// of slots reset.
func (s *Store) ResetFiles(ctx context.Context, r FileReset) (int64, error) {
	res, err := s.ResetFilesDetail(ctx, r)
	return res.Slots, err
}

// ResetFilesDetail is ResetFiles returning both the count of reset slots and
// the exact FileKeys that held an existing completed file before the reset.
func (s *Store) ResetFilesDetail(ctx context.Context, r FileReset) (FileResetResult, error) {
	if _, err := recordTable(r.Kind); err != nil {
		return FileResetResult{}, err
	}
	var rev uint64
	out, err := withTx(ctx, s.db, func(tx *sql.Tx) (FileResetResult, error) {
		if err := refuseActiveRun(ctx, tx, r.Kind, r.ID); err != nil {
			return FileResetResult{}, err
		}

		// Inspect every slot of every targeted track atomically so no reset
		// (main-only, secondary-only, or joint all-slot) can leave both the
		// main slot and a secondary quality slot active for the same codec,
		// exhaust main's effective candidates, or silently expand overwrite scope.
		type songSlot struct {
			songID string
			slot   string
		}
		scanWhere := `owner_kind = ? AND owner_id = ?`
		scanArgs := []any{string(r.Kind), r.ID}
		if len(r.SongIDs) > 0 {
			scanWhere += ` AND song_id IN (` + placeholders(len(r.SongIDs)) + `)`
			for _, id := range r.SongIDs {
				scanArgs = append(scanArgs, id)
			}
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT song_id, slot, audio_state, codec, COALESCE(quality_priority, ''), path, COALESCE(completed_at, '')
			 FROM files
			 WHERE `+scanWhere+`
			 ORDER BY song_id, slot`,
			scanArgs...)
		if err != nil {
			return FileResetResult{}, err
		}
		var songOrder []string
		bySong := make(map[string][]format.TrackSlot)
		for rows.Next() {
			var songID, slot, stateStr, codec, prioRaw, path, completedAt string
			if err := rows.Scan(&songID, &slot, &stateStr, &codec, &prioRaw, &path, &completedAt); err != nil {
				rows.Close()
				return FileResetResult{}, err
			}
			if _, seen := bySong[songID]; !seen {
				songOrder = append(songOrder, songID)
			}
			st := domain.AudioState(stateStr)
			willReset := (r.Slot == "" || r.Slot == slot) && matchesAudioStates(st, r.States)
			bySong[songID] = append(bySong[songID], format.TrackSlot{
				Slot:            slot,
				AudioState:      stateStr,
				Codec:           codec,
				Path:            path,
				HasCompleted:    completedAt != "",
				QualityPriority: parseQualityPriority(prioRaw),
				WillReset:       willReset,
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return FileResetResult{}, err
		}
		rows.Close()

		codecAlt := true
		if r.CodecAlternative != nil {
			codecAlt = *r.CodecAlternative
		}
		skipSecondary := make(map[songSlot]bool)
		allowSkip := r.SkipConflictingSecondary && r.Slot == "" && len(r.QualityPriority) == 0
		for _, songID := range songOrder {
			skip, conflict, mainTarget, conflictSlot := format.PlanTrackResetWithConfig(bySong[songID], r.QualityPriority, r.EffectivePriority, codecAlt, allowSkip)
			if conflict {
				return FileResetResult{}, fmt.Errorf("%w: track %s main slot (%q) conflicts with secondary quality slot %q", ErrQualityPresent, songID, mainTarget, conflictSlot)
			}
			for secSlot := range skip {
				skipSecondary[songSlot{songID: songID, slot: secSlot}] = true
			}
		}

		var confirmed map[songSlot]bool
		if r.ReplaceSlots != nil {
			confirmed = make(map[songSlot]bool, len(*r.ReplaceSlots))
			for _, raw := range *r.ReplaceSlots {
				if sid, sl, ok := format.ParseSlotKey(raw); ok {
					confirmed[songSlot{songID: sid, slot: sl}] = true
				}
			}
		}
		var replaceKeys []domain.FileKey
		for _, songID := range songOrder {
			for _, sl := range bySong[songID] {
				key := songSlot{songID: songID, slot: sl.Slot}
				if !sl.WillReset || skipSecondary[key] {
					continue
				}
				if !format.SlotHasExistingFile(sl) {
					continue
				}
				if confirmed != nil && !confirmed[key] {
					return FileResetResult{}, fmt.Errorf("%w: track %s slot %s has an unconfirmed existing file", ErrOverwriteChanged, songID, sl.Slot)
				}
				replaceKeys = append(replaceKeys, domain.FileKey{
					OwnerKind: r.Kind,
					OwnerID:   r.ID,
					SongID:    songID,
					Slot:      sl.Slot,
				})
			}
		}

		set := `audio_state = 'pending', failures = 0, next_attempt_at = NULL, last_error = '', updated_at = ?`
		args := []any{formatTime(r.Now)}
		if len(r.QualityPriority) > 0 {
			raw, err := json.Marshal(r.QualityPriority)
			if err != nil {
				return FileResetResult{}, err
			}
			set += `, quality_priority = CASE WHEN slot = 'main' THEN ? ELSE quality_priority END`
			args = append(args, string(raw))
		}
		change, err := captureRollup(ctx, tx, r.Kind, r.ID, r.SongIDs)
		if err != nil {
			return FileResetResult{}, err
		}
		var n int64
		if len(skipSecondary) == 0 {
			where := `owner_kind = ? AND owner_id = ?`
			args = append(args, string(r.Kind), r.ID)
			if len(r.SongIDs) > 0 {
				where += ` AND song_id IN (` + placeholders(len(r.SongIDs)) + `)`
				for _, id := range r.SongIDs {
					args = append(args, id)
				}
			}
			if r.Slot != "" {
				where += ` AND slot = ?`
				args = append(args, r.Slot)
			}
			if len(r.States) > 0 {
				where += ` AND audio_state IN (` + placeholders(len(r.States)) + `)`
				for _, state := range r.States {
					args = append(args, string(state))
				}
			}
			res, err := tx.ExecContext(ctx, `UPDATE files SET `+set+` WHERE `+where, args...)
			if err != nil {
				return FileResetResult{}, err
			}
			n, err = res.RowsAffected()
			if err != nil {
				return FileResetResult{}, err
			}
		} else {
			stmt, err := tx.PrepareContext(ctx,
				`UPDATE files SET `+set+` WHERE owner_kind = ? AND owner_id = ? AND song_id = ? AND slot = ?`)
			if err != nil {
				return FileResetResult{}, err
			}
			defer stmt.Close()
			for _, songID := range songOrder {
				for _, sl := range bySong[songID] {
					if !sl.WillReset || skipSecondary[songSlot{songID: songID, slot: sl.Slot}] {
						continue
					}
					rowArgs := append(append([]any(nil), args...), string(r.Kind), r.ID, songID, sl.Slot)
					res, err := stmt.ExecContext(ctx, rowArgs...)
					if err != nil {
						return FileResetResult{}, err
					}
					affected, err := res.RowsAffected()
					if err != nil {
						return FileResetResult{}, err
					}
					n += affected
				}
			}
		}
		if n == 0 {
			table, _ := recordTable(r.Kind)
			var exists int
			if err := tx.QueryRowContext(ctx, `SELECT 1 FROM `+table+` WHERE id = ?`, r.ID).Scan(&exists); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return FileResetResult{}, ErrRecordNotFound
				}
				return FileResetResult{}, err
			}
			return FileResetResult{}, nil
		}
		if err := change.apply(ctx, tx, r.Now); err != nil {
			return FileResetResult{}, err
		}
		if rev, err = bumpFilesRevTx(ctx, tx, metaFilesExtRevKey, r.Now); err != nil {
			return FileResetResult{}, err
		}
		return FileResetResult{Slots: n, ReplaceSlots: replaceKeys}, nil
	})
	if err == nil && rev > 0 {
		storeMaxUint64(&s.filesExtRev, rev)
	}
	return out, err
}

// RecoverRunningFiles sets every running slot back to pending, without
// counting a failure or changing any rollup flag. Startup runs it
// before recovering runs: a slot left running would never be picked again.
func (s *Store) RecoverRunningFiles(ctx context.Context, now time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE files SET audio_state = 'pending', updated_at = ? WHERE audio_state = 'running'`, formatTime(now))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// UpdateFileSize updates the recorded byte size of a done file slot (and its
// linked run_item row when last_run_id is set) after an in-place container
// migration (such as faststart M4A remuxing) without altering its completion
// state or download history. Stale snapshots are ignored.
func (s *Store) UpdateFileSize(ctx context.Context, file DoneFile, size int64, now time.Time) error {
	var rev uint64
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		var lastRunID string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(last_run_id, '') FROM files WHERE `+doneFileWhere, file.matchArgs()...).Scan(&lastRunID)
		if errors.Is(err, sql.ErrNoRows) {
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		stamp := formatTime(now)
		args := append([]any{size, stamp}, file.matchArgs()...)
		res, err := tx.ExecContext(ctx, `UPDATE files SET file_size = ?, updated_at = ? WHERE `+doneFileWhere, args...)
		if err != nil {
			return struct{}{}, err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return struct{}{}, err
		}
		if lastRunID != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE run_items SET file_size = ?, updated_at = ? WHERE job_id = ? AND owner_kind = ? AND owner_id = ? AND adam_id = ? AND slot = ?`,
				size, stamp, lastRunID, string(file.Key.OwnerKind), file.Key.OwnerID, file.Key.SongID, itemSlot(file.Key.Slot)); err != nil {
				return struct{}{}, err
			}
		}
		if rev, err = bumpFilesRevTx(ctx, tx, metaFilesUpgRevKey, now); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, nil
	})
	if err == nil && rev > 0 {
		storeMaxUint64(&s.filesUpgRev, rev)
	}
	return err
}

// UpdateFileMigrated atomically updates path, codec, and file_size of a done
// file slot (and its linked run_item row when last_run_id is set) after a
// lossless container conversion (such as ALAC .m4a -> FLAC .flac). False with
// no error means the source changed: do not remove it.
func (s *Store) UpdateFileMigrated(ctx context.Context, file DoneFile, newPath, codec string, size int64, now time.Time) (bool, error) {
	stored := s.storedPath(newPath)
	resolved := domain.ResolveStoredPath(s.DownloadsDir(), stored)
	var rev uint64
	updated, err := withTx(ctx, s.db, func(tx *sql.Tx) (bool, error) {
		// A stale conversion must not report a conflict with a new owner
		// of its destination, either.
		var lastRunID string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(last_run_id, '') FROM files WHERE `+doneFileWhere, file.matchArgs()...).Scan(&lastRunID)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if stored == "" {
			return false, fmt.Errorf("migrate file %s/%s: empty path", file.Key.OwnerID, file.Key.SongID)
		}
		if err := checkPathFree(ctx, tx, file.Key, stored); err != nil {
			return false, err
		}
		stamp := formatTime(now)
		args := append([]any{stored, pathformat.FoldPath(stored), codec, size, stamp}, file.matchArgs()...)
		res, err := tx.ExecContext(ctx, `UPDATE files SET path = ?, path_fold = ?, codec = ?, file_size = ?, updated_at = ? WHERE `+doneFileWhere, args...)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return false, err
		}
		if lastRunID != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE run_items SET codec = ?, file_size = ?, output_path = ?, updated_at = ? WHERE job_id = ? AND owner_kind = ? AND owner_id = ? AND adam_id = ? AND slot = ?`,
				codec, size, resolved, stamp, lastRunID, string(file.Key.OwnerKind), file.Key.OwnerID, file.Key.SongID, itemSlot(file.Key.Slot)); err != nil {
				return false, err
			}
		}
		if rev, err = bumpFilesRevTx(ctx, tx, metaFilesUpgRevKey, now); err != nil {
			return false, err
		}
		return true, nil
	})
	if err == nil && updated && rev > 0 {
		storeMaxUint64(&s.filesUpgRev, rev)
	}
	return updated, err
}

// GetDoneFile returns the current done snapshot for key (with exact SQLite
// StoredPath, raw CompletedAt, fresh ALACDamage, and SampleRate), or
// (zero, false, nil) when the slot does not exist, is not done, or has no path.
func (s *Store) GetDoneFile(ctx context.Context, key domain.FileKey) (DoneFile, bool, error) {
	var (
		f          DoneFile
		ownerKind  string
		alacDamage string
	)
	err := s.readDB.QueryRowContext(ctx,
		`SELECT owner_kind, owner_id, song_id, slot, path, COALESCE(completed_at, ''), alac_damage, sample_rate
		 FROM files WHERE `+fileKeyWhere+` AND audio_state = 'done' AND path <> ''`,
		fileKeyArgs(key)...,
	).Scan(&ownerKind, &f.Key.OwnerID, &f.Key.SongID, &f.Key.Slot, &f.StoredPath, &f.CompletedAt, &alacDamage, &f.SampleRate)
	if errors.Is(err, sql.ErrNoRows) {
		return DoneFile{}, false, nil
	}
	if err != nil {
		return DoneFile{}, false, err
	}
	f.Key.OwnerKind = domain.ResourceKind(ownerKind)
	f.Path = domain.ResolveStoredPath(s.DownloadsDir(), f.StoredPath)
	f.ALACDamage = domain.ParseALACDamage(alacDamage)
	return f, true, nil
}

// ClearFileALACDamage clears persisted alac_damage on a done file slot (and its
// corresponding run_item row when linked via last_run_id), updates file_size,
// and refreshes the owning record rollup in one transaction.
func (s *Store) ClearFileALACDamage(ctx context.Context, file DoneFile, newSize int64, now time.Time) (bool, error) {
	return s.UpdateFileALACDamage(ctx, file, nil, newSize, now)
}

// UpdateFileALACDamage replaces persisted alac_damage on a done file slot (and
// its corresponding run_item row when linked via last_run_id) with next (nil
// clears the column), updates file_size, and refreshes the owning record rollup
// in one transaction.
func (s *Store) UpdateFileALACDamage(ctx context.Context, file DoneFile, next *domain.ALACDamage, newSize int64, now time.Time) (bool, error) {
	encoded := next.MarshalColumn()
	var rev uint64
	updated, err := withTx(ctx, s.db, func(tx *sql.Tx) (bool, error) {
		var lastRunID string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(last_run_id, '') FROM files WHERE `+doneFileWhere, file.matchArgs()...).Scan(&lastRunID)
		if err != nil {
			if err == sql.ErrNoRows {
				return false, nil
			}
			return false, err
		}
		change, err := captureSong(ctx, tx, file.Key)
		if err != nil {
			return false, err
		}
		stamp := formatTime(now)
		args := append([]any{encoded, newSize, stamp}, file.matchArgs()...)
		res, err := tx.ExecContext(ctx, `UPDATE files SET alac_damage = ?, file_size = ?, updated_at = ? WHERE `+doneFileWhere, args...)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return false, err
		}
		if lastRunID != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE run_items SET alac_damage = ?, file_size = ?, updated_at = ? WHERE job_id = ? AND owner_kind = ? AND owner_id = ? AND adam_id = ? AND slot = ?`,
				encoded, newSize, stamp, lastRunID, string(file.Key.OwnerKind), file.Key.OwnerID, file.Key.SongID, itemSlot(file.Key.Slot)); err != nil {
				return false, err
			}
		}
		if err := change.apply(ctx, tx, now); err != nil {
			return false, err
		}
		if rev, err = bumpFilesRevTx(ctx, tx, metaFilesUpgRevKey, now); err != nil {
			return false, err
		}
		return true, nil
	})
	if err == nil && updated && rev > 0 {
		storeMaxUint64(&s.filesUpgRev, rev)
	}
	return updated, err
}

// ALACRepairStageEvent carries details for non-matched remote ALAC repair
// activity entries ("attempting", "failed", or "no_match") appended onto the
// run that last wrote a track.
type ALACRepairStageEvent struct {
	Stage      string
	Damage     *domain.ALACDamage
	Status     string
	Reason     string
	Error      string
	Via        string
	RequestID  string
	DurationMS int64
}

// RecordFileALACRepairStageEvent appends a remote ALAC repair lifecycle
// EventALACRepaired entry ("attempting", "failed", or "no_match") onto the run
// that last wrote file, so on-demand album/track repairs show live start and
// failure details in the Activity Log.
func (s *Store) RecordFileALACRepairStageEvent(ctx context.Context, file DoneFile, evData ALACRepairStageEvent, now time.Time) (domain.Event, bool, error) {
	stage := strings.TrimSpace(evData.Stage)
	if stage == "" {
		return domain.Event{}, false, nil
	}
	var lastRunID string
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(last_run_id, '') FROM files WHERE `+doneFileWhere, file.matchArgs()...).Scan(&lastRunID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Event{}, false, nil
		}
		return domain.Event{}, false, err
	}
	if lastRunID == "" {
		return domain.Event{}, false, nil
	}
	var itemID, title string
	var idx, sampleRate int
	_ = s.db.QueryRowContext(ctx,
		`SELECT id, idx, title, sample_rate FROM run_items WHERE job_id = ? AND owner_kind = ? AND owner_id = ? AND adam_id = ? AND slot = ? LIMIT 1`,
		lastRunID, string(file.Key.OwnerKind), file.Key.OwnerID, file.Key.SongID, itemSlot(file.Key.Slot),
	).Scan(&itemID, &idx, &title, &sampleRate)
	if sampleRate <= 0 {
		sampleRate = file.SampleRate
	}
	payloadMap := map[string]any{
		"index":        idx,
		"title":        title,
		"sample_rate":  sampleRate,
		"remote_stage": stage,
	}
	if evData.Damage != nil {
		if evData.Damage.DamagedEscapeFrames > 0 {
			payloadMap["damaged_escape_frames"] = evData.Damage.DamagedEscapeFrames
		}
		if len(evData.Damage.FrameIndices) > 0 {
			payloadMap["frame_indices"] = evData.Damage.FrameIndices
		}
		if evData.Damage.SamplesPerFrame > 0 {
			payloadMap["samples_per_frame"] = evData.Damage.SamplesPerFrame
		}
	}
	if evData.Status != "" {
		payloadMap["status"] = evData.Status
	}
	if evData.Reason != "" {
		payloadMap["reason"] = evData.Reason
	}
	if evData.Error != "" {
		payloadMap["error"] = evData.Error
	}
	if evData.Via != "" {
		payloadMap["via"] = evData.Via
	}
	if evData.RequestID != "" {
		payloadMap["request_id"] = evData.RequestID
	}
	if evData.DurationMS > 0 {
		payloadMap["duration_ms"] = evData.DurationMS
	}
	msg := "requesting remote lossless ALAC repair"
	switch stage {
	case "failed":
		if evData.Error != "" {
			msg = evData.Error
		} else if evData.Reason != "" {
			msg = evData.Reason
		} else {
			msg = "remote ALAC repair failed"
		}
	case "no_match":
		if evData.Reason != "" {
			msg = evData.Reason
		} else {
			msg = "remote ALAC repair returned no verified match"
		}
	}
	rawPayload, _ := json.Marshal(payloadMap)
	ev, err := addEvent(ctx, s.db, domain.Event{
		JobID:     lastRunID,
		ItemID:    itemID,
		Type:      domain.EventALACRepaired,
		Phase:     "alac",
		Message:   msg,
		Payload:   rawPayload,
		CreatedAt: now,
	})
	if err != nil {
		return domain.Event{}, false, err
	}
	return ev, true, nil
}

// RecordFileALACRepairEvent appends an EventALACRepaired activity entry onto
// the run that last wrote file (when linked via files.last_run_id), so post-hoc
// remote lossless repairs appear in the album/job Activity Log immediately.
func (s *Store) RecordFileALACRepairEvent(ctx context.Context, file DoneFile, dmg *domain.ALACDamage, requestID string, durMS int64, now time.Time) (domain.Event, bool, error) {
	if dmg == nil {
		return domain.Event{}, false, nil
	}
	var lastRunID string
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(last_run_id, '') FROM files WHERE `+doneFileWhere, file.matchArgs()...).Scan(&lastRunID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Event{}, false, nil
		}
		return domain.Event{}, false, err
	}
	if lastRunID == "" {
		return domain.Event{}, false, nil
	}
	var itemID, title string
	var idx, sampleRate int
	_ = s.db.QueryRowContext(ctx,
		`SELECT id, idx, title, sample_rate FROM run_items WHERE job_id = ? AND owner_kind = ? AND owner_id = ? AND adam_id = ? AND slot = ? LIMIT 1`,
		lastRunID, string(file.Key.OwnerKind), file.Key.OwnerID, file.Key.SongID, itemSlot(file.Key.Slot),
	).Scan(&itemID, &idx, &title, &sampleRate)
	if sampleRate <= 0 {
		sampleRate = file.SampleRate
	}
	cp := dmg.Clone()
	cp.Concealed = false
	cp.RemoteRepaired = true
	if cp.RepairedAt == "" {
		cp.RepairedAt = now.UTC().Format(time.RFC3339)
	}
	n := cp.AffectedFrames()
	payloadMap := map[string]any{
		"index":                 idx,
		"title":                 title,
		"sample_rate":           sampleRate,
		"remote_repaired":       true,
		"damaged_escape_frames": n,
		"duration_ms":           durMS,
	}
	if len(cp.FrameIndices) > 0 {
		payloadMap["frame_indices"] = cp.FrameIndices
	}
	if cp.SamplesPerFrame > 0 {
		payloadMap["samples_per_frame"] = cp.SamplesPerFrame
	}
	if requestID != "" {
		payloadMap["request_id"] = requestID
	}
	rawPayload, _ := json.Marshal(payloadMap)
	ev, err := addEvent(ctx, s.db, domain.Event{
		JobID:     lastRunID,
		ItemID:    itemID,
		Type:      domain.EventALACRepaired,
		Phase:     "alac",
		Message:   cp.Summary(sampleRate),
		Payload:   rawPayload,
		CreatedAt: now,
	})
	if err != nil {
		return domain.Event{}, false, err
	}
	return ev, true, nil
}

// ClearFileALACDamageByPath clears alac_damage on every done file slot whose
// stored path matches absPath (case/separator folded) and returns the affected
// owning records so callers can broadcast resource_updated events.
func (s *Store) ClearFileALACDamageByPath(ctx context.Context, absPath string, newSize int64, now time.Time) ([]domain.ResourceRef, error) {
	return s.UpdateFileALACDamageByPath(ctx, absPath, nil, newSize, now)
}

// UpdateFileALACDamageByPath updates alac_damage (nil clears) on every done
// file slot whose stored path matches absPath (case/separator folded) and
// returns the affected owning records.
func (s *Store) UpdateFileALACDamageByPath(ctx context.Context, absPath string, next *domain.ALACDamage, newSize int64, now time.Time) ([]domain.ResourceRef, error) {
	stored := s.storedPath(absPath)
	if stored == "" {
		return nil, nil
	}
	fold := pathformat.FoldPath(stored)
	encoded := next.MarshalColumn()
	var rev uint64
	refs, err := withTx(ctx, s.db, func(tx *sql.Tx) ([]domain.ResourceRef, error) {
		rows, err := tx.QueryContext(ctx,
			`SELECT owner_kind, owner_id, song_id, slot, COALESCE(last_run_id, '') FROM files WHERE audio_state = 'done' AND path_fold = ? AND (alac_damage <> '' OR ? <> '')`,
			fold, encoded)
		if err != nil {
			return nil, err
		}
		type target struct {
			key       domain.FileKey
			lastRunID string
		}
		var targets []target
		for rows.Next() {
			var t target
			var kind string
			if err := rows.Scan(&kind, &t.key.OwnerID, &t.key.SongID, &t.key.Slot, &t.lastRunID); err != nil {
				rows.Close()
				return nil, err
			}
			t.key.OwnerKind = domain.ResourceKind(kind)
			targets = append(targets, t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(targets) == 0 {
			return nil, nil
		}
		stamp := formatTime(now)
		seen := make(map[domain.ResourceRef]bool, len(targets))
		var refs []domain.ResourceRef
		for _, t := range targets {
			change, err := captureSong(ctx, tx, t.key)
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE files SET alac_damage = ?, file_size = ?, updated_at = ? WHERE `+fileKeyWhere,
				append([]any{encoded, newSize, stamp}, fileKeyArgs(t.key)...)...); err != nil {
				return nil, err
			}
			if t.lastRunID != "" {
				if _, err := tx.ExecContext(ctx,
					`UPDATE run_items SET alac_damage = ?, file_size = ?, updated_at = ? WHERE job_id = ? AND owner_kind = ? AND owner_id = ? AND adam_id = ? AND slot = ?`,
					encoded, newSize, stamp, t.lastRunID, string(t.key.OwnerKind), t.key.OwnerID, t.key.SongID, itemSlot(t.key.Slot)); err != nil {
					return nil, err
				}
			}
			if err := change.apply(ctx, tx, now); err != nil {
				return nil, err
			}
			ref := domain.ResourceRef{Kind: t.key.OwnerKind, ID: t.key.OwnerID}
			if !seen[ref] {
				seen[ref] = true
				refs = append(refs, ref)
			}
		}
		if len(refs) > 0 {
			if rev, err = bumpFilesRevTx(ctx, tx, metaFilesUpgRevKey, now); err != nil {
				return nil, err
			}
		}
		return refs, nil
	})
	if err == nil && rev > 0 {
		storeMaxUint64(&s.filesUpgRev, rev)
	}
	return refs, err
}

func codecSatisfiesSlot(existingCodec, requestedSlot string) bool {
	return format.CodecSatisfiesSlot(existingCodec, requestedSlot)
}

func requireFileRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrFileNotFound
	}
	return nil
}
