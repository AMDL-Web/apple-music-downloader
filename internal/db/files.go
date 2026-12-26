package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"amdl/internal/domain"
	"amdl/internal/pathformat"
)

// ErrFileNotFound is returned when a slot has no files row.
var ErrFileNotFound = errors.New("file slot not found")

const fileColumns = `owner_kind, owner_id, song_id, slot, audio_state, lyrics_state, quality_priority, codec, quality_label,
	bit_depth, sample_rate, bitrate, file_size, alac_damage, codec_fallback, path, failures, next_attempt_at, last_error, last_run_id, completed_at, checked_at, updated_at`

func scanFile(row jobScanner) (domain.File, error) {
	var (
		f                                                            domain.File
		ownerKind, audio, lyrics, alacDamage, codecFallback, updated string
		priority, next, completed, checked                           sql.NullString
	)
	if err := row.Scan(&ownerKind, &f.OwnerID, &f.SongID, &f.Slot, &audio, &lyrics, &priority, &f.Codec, &f.QualityLabel,
		&f.BitDepth, &f.SampleRate, &f.Bitrate, &f.FileSize, &alacDamage, &codecFallback, &f.Path, &f.Failures, &next, &f.LastError, &f.LastRunID, &completed, &checked, &updated); err != nil {
		return domain.File{}, err
	}
	f.ALACDamage = domain.ParseALACDamage(alacDamage)
	f.CodecFallback = domain.ParseCodecFallback(codecFallback)
	f.OwnerKind = domain.ResourceKind(ownerKind)
	f.AudioState = domain.AudioState(audio)
	f.LyricsState = domain.LyricsStatus(lyrics)
	if priority.Valid && priority.String != "" {
		if err := json.Unmarshal([]byte(priority.String), &f.QualityPriority); err != nil {
			return domain.File{}, fmt.Errorf("slot %s/%s/%s/%s: decode quality_priority: %w", ownerKind, f.OwnerID, f.SongID, f.Slot, err)
		}
	}
	f.NextAttemptAt, f.CompletedAt, f.CheckedAt = parseOptionalTime(next), parseOptionalTime(completed), parseOptionalTime(checked)
	f.UpdatedAt = parseTime(updated)
	return f, nil
}

const fileKeyWhere = `owner_kind = ? AND owner_id = ? AND song_id = ? AND slot = ?`

func fileKeyArgs(k domain.FileKey) []any {
	return []any{string(k.OwnerKind), k.OwnerID, k.SongID, k.Slot}
}

// GetFile returns one slot, or ErrFileNotFound.
func (s *Store) GetFile(ctx context.Context, key domain.FileKey) (domain.File, error) {
	f, err := scanFile(s.readDB.QueryRowContext(ctx, `SELECT `+fileColumns+` FROM files WHERE `+fileKeyWhere, fileKeyArgs(key)...))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.File{}, ErrFileNotFound
	}
	return f, err
}

// CompletedPaths finds every finished rendition, including copies owned by
// a different record. Bitrates are keyed by path: the first copy may be
// offline, so only the decoder knows which rendition actually played.
func (s *Store) CompletedPaths(ctx context.Context, ids []string) (map[string][]string, map[string]int, error) {
	out := make(map[string][]string)
	rates := make(map[string]int)
	dir := s.DownloadsDir()
	for len(ids) > 0 {
		n := min(len(ids), 500)
		args := make([]any, n)
		for i, id := range ids[:n] {
			args[i] = id
		}
		rows, err := s.readDB.QueryContext(ctx, `SELECT song_id, path, bitrate FROM files
			WHERE audio_state = 'done' AND path <> '' AND song_id IN (`+placeholders(n)+`)
			ORDER BY song_id, slot <> 'main', completed_at DESC, path`, args...)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id, path string
			var bitrate int
			if err := rows.Scan(&id, &path, &bitrate); err != nil {
				rows.Close()
				return nil, nil, err
			}
			path = domain.ResolveStoredPath(dir, path)
			out[id] = append(out[id], path)
			if bitrate > 0 {
				rates[path] = bitrate
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
		ids = ids[n:]
	}
	return out, rates, nil
}

// CompletedSongFiles returns every finished file row for songID in the exact
// same order as CompletedPaths, with resolved filesystem paths.
func (s *Store) CompletedSongFiles(ctx context.Context, songID string) ([]domain.File, error) {
	dir := s.DownloadsDir()
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+fileColumns+` FROM files
		WHERE audio_state = 'done' AND path <> '' AND song_id = ?
		ORDER BY slot <> 'main', completed_at DESC, path`, songID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.File
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		f.Path = domain.ResolveStoredPath(dir, f.Path)
		out = append(out, f)
	}
	return out, rows.Err()
}

// ListFiles returns a record's slots by song, main slot first.
func (s *Store) ListFiles(ctx context.Context, kind domain.ResourceKind, ownerID string) ([]domain.File, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+fileColumns+` FROM files WHERE owner_kind = ? AND owner_id = ?
		ORDER BY song_id, slot <> 'main', slot`, string(kind), ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.File{}
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// HasFailedFile reports whether any slot of record kind/ownerID is currently in
// audio_state = 'failed'.
func (s *Store) HasFailedFile(ctx context.Context, kind domain.ResourceKind, ownerID string) (bool, error) {
	var has bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM files WHERE owner_kind = ? AND owner_id = ? AND audio_state = 'failed')`,
		string(kind), ownerID).Scan(&has)
	return has, err
}

// dirFoldRange converts a candidate album directory into a half-open
// [lo, hi) UTF-8 byte range on files.path_fold covering every descendant file
// under dir (including disc subfolders) without matching sibling folders such
// as "dir 2" or "dir [123]". Because '/' is 0x2F and '0' is 0x30, SQLite serves
// this as a B-tree index range scan on idx_files_album_path_fold.
func (s *Store) dirFoldRange(dir string) (lo, hi string) {
	rel := storedPath(s.DownloadsDir(), dir)
	fold := pathformat.FoldPath(rel)
	if fold == "" {
		return "", ""
	}
	return fold + "/", fold + "0"
}

// FindAlbumDirOwner returns another album record's owner_id if any tracked
// album file with owner_id != excludeAlbumID lives under dir (including disc
// subfolders). Returns "" when no other album occupies dir.
func (s *Store) FindAlbumDirOwner(ctx context.Context, dir, excludeAlbumID string) (string, error) {
	lo, hi := s.dirFoldRange(dir)
	if lo == "" {
		return "", nil
	}
	var ownerID string
	err := s.readDB.QueryRowContext(ctx,
		`SELECT owner_id FROM files
		 WHERE owner_kind = 'album' AND path_fold <> ''
		   AND path_fold >= ? AND path_fold < ?
		   AND owner_id <> ?
		 LIMIT 1`,
		lo, hi, excludeAlbumID,
	).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return ownerID, err
}

// HasAlbumFilesInDir reports whether albumID already has at least one tracked
// file under dir (including disc subfolders).
func (s *Store) HasAlbumFilesInDir(ctx context.Context, albumID, dir string) (bool, error) {
	if albumID == "" {
		return false, nil
	}
	lo, hi := s.dirFoldRange(dir)
	if lo == "" {
		return false, nil
	}
	var has bool
	err := s.readDB.QueryRowContext(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM files
			WHERE owner_kind = 'album' AND owner_id = ? AND path_fold <> ''
			  AND path_fold >= ? AND path_fold < ?
		)`,
		albumID, lo, hi,
	).Scan(&has)
	return has, err
}

// AlbumExistingFilePath returns one resolved tracked file path belonging to
// albumID (preferring completed files), or "" if the album has no stored file
// paths yet. Used to keep covers and re-downloaded tracks pinned to an album's
// established directory when processing rules change.
func (s *Store) AlbumExistingFilePath(ctx context.Context, albumID string) (string, error) {
	if albumID == "" {
		return "", nil
	}
	var stored string
	err := s.readDB.QueryRowContext(ctx,
		`SELECT path FROM files
		 WHERE owner_kind = 'album' AND owner_id = ? AND path <> ''
		 ORDER BY audio_state = 'done' DESC, updated_at DESC
		 LIMIT 1`,
		albumID,
	).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if stored == "" {
		return "", nil
	}
	if filepath.IsAbs(stored) || s.DownloadsDir() == "" {
		return stored, nil
	}
	return filepath.Join(s.DownloadsDir(), filepath.FromSlash(stored)), nil
}

// FindFilePathOwner returns the catalog song/music-video ID that already owns
// path (case-insensitively via files.path_fold) when it differs from
// excludeSongID, or "" when no other catalog item holds path.
func (s *Store) FindFilePathOwner(ctx context.Context, path, excludeSongID string) (string, error) {
	rel := storedPath(s.DownloadsDir(), path)
	fold := pathformat.FoldPath(rel)
	if fold == "" {
		return "", nil
	}
	var songID string
	err := s.readDB.QueryRowContext(ctx,
		`SELECT song_id FROM files
		 WHERE path_fold <> '' AND path_fold = ?
		   AND song_id <> ?
		 LIMIT 1`,
		fold, excludeSongID,
	).Scan(&songID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return songID, err
}

const (
	metaFilesExtRevKey = "internal.files_ext_rev"
	metaFilesUpgRevKey = "internal.files_upg_rev"
)

func (s *Store) loadFilesVersions(ctx context.Context) error {
	for _, item := range []struct {
		key string
		dst *atomic.Uint64
	}{
		{metaFilesExtRevKey, &s.filesExtRev},
		{metaFilesUpgRevKey, &s.filesUpgRev},
	} {
		var raw string
		err := s.db.QueryRowContext(ctx, `SELECT value FROM config_meta WHERE key = ?`, item.key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("load %s: %w", item.key, err)
		}
		if v, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64); err == nil {
			item.dst.Store(v)
		}
	}
	return nil
}

func storeMaxUint64(dst *atomic.Uint64, v uint64) {
	for {
		cur := dst.Load()
		if v <= cur {
			return
		}
		if dst.CompareAndSwap(cur, v) {
			return
		}
	}
}

func bumpFilesRevTx(ctx context.Context, tx *sql.Tx, key string, now time.Time) (uint64, error) {
	var cur uint64
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT value FROM config_meta WHERE key = ?`, key).Scan(&raw)
	if err == nil {
		cur, _ = strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("read %s: %w", key, err)
	}
	next := cur + 1
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO config_meta (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, strconv.FormatUint(next, 10), formatTime(now),
	); err != nil {
		return 0, fmt.Errorf("bump %s: %w", key, err)
	}
	return next, nil
}

// FilesVersion returns monotonic revision counters for done-file mutations:
// external advances on downloads, resets, deletions, disk-check missing updates,
// and post-download hook file updates; upgrade advances on upgrade tool writes
// (faststart, ALAC->FLAC, ALAC repair). Both are O(1) atomic reads.
func (s *Store) FilesVersion() (external, upgrade uint64) {
	return s.filesExtRev.Load(), s.filesUpgRev.Load()
}

// FilesFingerprint returns a deterministic O(1) revision token over done-file
// mutations and the normalized downloads root so upgrade probe caches expire
// immediately on both file mutations and downloads_dir switches without
// full-table aggregation.
func (s *Store) FilesFingerprint(_ context.Context) (string, error) {
	ext, upg := s.FilesVersion()
	dir := strings.TrimSpace(s.DownloadsDir())
	if dir != "" {
		dir = filepath.Clean(domain.AbsolutePath(dir))
	}
	return fmt.Sprintf("v3:%d:%d:%s", ext, upg, dir), nil
}
