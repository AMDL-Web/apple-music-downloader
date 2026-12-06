package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"amdl/internal/db"
	"amdl/internal/domain"
)

// streamTrackAudio answers GET /api/v1/library/{kind}/{id}/tracks/{song_id}/audio.
// It serves a completed track file directly from downloads_dir with HTTP Range
// support via http.ServeContent, strictly verifying that the file row belongs
// to the record and resolves inside downloads_dir.
func (s *Server) streamTrackAudio(w http.ResponseWriter, r *http.Request) {
	kind, id, ok := recordRef(w, r)
	if !ok {
		return
	}
	songID := strings.TrimSpace(r.PathValue("song_id"))
	if songID == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id is required")
		return
	}
	slot := strings.TrimSpace(r.URL.Query().Get("slot"))
	if slot == "" {
		slot = domain.SlotMain
	}
	file, err := s.store.GetFile(r.Context(), domain.FileKey{
		OwnerKind: kind,
		OwnerID:   id,
		SongID:    songID,
		Slot:      slot,
	})
	if errors.Is(err, db.ErrFileNotFound) {
		writeError(w, http.StatusNotFound, CodeResourceNotFound, fmt.Sprintf("no %s file for %s/%s/%s", slot, kind, id, songID))
		return
	}
	if err != nil {
		writeStoreError(w, "read file slot", err)
		return
	}
	if file.AudioState != domain.AudioDone || strings.TrimSpace(file.Path) == "" {
		writeError(w, http.StatusNotFound, CodeResourceNotFound, fmt.Sprintf("track %s slot %s is not downloaded", songID, slot))
		return
	}

	dir := s.store.DownloadsDir()
	resolved := domain.ResolveStoredPath(dir, file.Path)
	if !pathWithinDir(dir, resolved) {
		writeError(w, http.StatusNotFound, CodeResourceNotFound, "track file path is outside downloads_dir")
		return
	}

	f, err := os.Open(resolved)
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, CodeResourceNotFound, "track file is missing on disk")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, CodeInternalError, "open track file: "+err.Error())
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		writeError(w, http.StatusNotFound, CodeResourceNotFound, "track file is unavailable")
		return
	}

	w.Header().Set("Content-Type", audioContentType(resolved))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, filepath.Base(resolved), info.ModTime(), f)
}

// pathWithinDir reports whether target resolves inside baseDir after cleaning
// and absolute resolution.
func pathWithinDir(baseDir, target string) bool {
	if strings.TrimSpace(baseDir) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func audioContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".m4a", ".mp4", ".m4b":
		return "audio/mp4"
	case ".flac":
		return "audio/flac"
	case ".mp3":
		return "audio/mpeg"
	case ".aac":
		return "audio/aac"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".wav":
		return "audio/wav"
	default:
		return "application/octet-stream"
	}
}
