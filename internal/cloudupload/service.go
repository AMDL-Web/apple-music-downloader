package cloudupload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"amdl/internal/domain"
	"amdl/internal/usertoken"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

type Service struct {
	deps Deps
	// Only the dispatcher owns a running job. mu serializes its transitions
	// with cancel/retry/delete, never the network or media work.
	mu       sync.Mutex
	stop     context.CancelFunc
	wg       sync.WaitGroup
	wake     chan struct{}
	running  string
	cancel   context.CancelFunc
	finished chan struct{}
	accounts sync.Map // exact account ID -> semaphore, shared with track operations
}

func New(deps Deps) *Service {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	return &Service{deps: deps, wake: make(chan struct{}, 1)}
}

func (s *Service) lock(ctx context.Context, account string) (func(), error) {
	if _, err := s.account(ctx, account); err != nil {
		return nil, err
	}
	v, _ := s.accounts.LoadOrStore(account, make(chan struct{}, 1))
	sem := v.(chan struct{})
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func active(a domain.Account) bool {
	return a.ID != "" && a.Enabled && a.State == domain.AccountActive && !a.Locked && !a.NeedsLogin && !a.DeviceLimitReached
}

func (s *Service) account(ctx context.Context, id string) (domain.Account, error) {
	if strings.TrimSpace(id) == "" {
		return domain.Account{}, ErrInvalidRequest
	}
	list, err := s.deps.Accounts.List(ctx)
	if err != nil {
		return domain.Account{}, err
	}
	for _, a := range list {
		if a.ID == id {
			if !active(a) {
				return domain.Account{}, ErrAccountUnavailable
			}
			return a, nil
		}
	}
	return domain.Account{}, ErrAccountNotFound
}

func (s *Service) token(ctx context.Context, id string) (string, error) {
	if s.deps.Tokens == nil {
		return "", ErrAccountUnavailable
	}
	tok, err := s.deps.Tokens.NativeAccountToken(ctx, id)
	if err != nil {
		return "", err
	}
	if tok.Source == usertoken.SourceManual {
		return "", ErrManualTokenForbidden
	}
	if tok.Value == "" || tok.Source != usertoken.SourceWrapper || tok.Account != id {
		return "", ErrAccountUnavailable
	}
	return tok.Value, nil
}

func (s *Service) client(ctx context.Context, id string) (CloudClient, uint32, error) {
	if s.deps.CloudClients == nil {
		return nil, 0, ErrAccountUnavailable
	}
	lib, rev, err := s.deps.Store.CloudIdentity(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	cl, err := s.deps.CloudClients.CloudLibrary(id, lib)
	return cl, rev, err
}

func (s *Service) invalidate() {
	if s.deps.Hub != nil {
		s.deps.Hub.Invalidate(domain.StateCloudLibrary)
	}
}

func (s *Service) refresh(ctx context.Context, id string) {
	s.invalidate()
	if s.deps.AppleLibrary != nil {
		s.deps.AppleLibrary.TriggerIncremental(context.WithoutCancel(ctx), id)
	}
}

func (s *Service) ListTracks(ctx context.Context, id string, uploadedOnly bool) (TracksResponse, error) {
	out := TracksResponse{AccountID: id, Tracks: []CloudTrack{}}
	unlock, err := s.lock(ctx, id)
	if err != nil {
		return out, err
	}
	defer unlock()
	cl, _, err := s.client(ctx, id)
	if err != nil {
		return out, err
	}
	tracks, rev, err := cl.ListTracks(ctx)
	if err != nil {
		return out, err
	}
	out.Revision = rev
	for _, t := range tracks {
		if uploadedOnly && t.MatchStatus != 3 {
			continue
		}
		out.Tracks = append(out.Tracks, CloudTrack{
			CloudID: t.CloudID, UniversalID: t.UniversalID, Title: t.Title, Artist: t.Artist, Album: t.Album,
			AlbumArtist: t.AlbumArtist, Genre: t.Genre, Composer: t.Composer, Comment: t.Comment,
			Year: t.Year, TrackNumber: t.TrackNumber, TrackCount: t.TrackCount,
			DiscNumber: t.DiscNumber, DiscCount: t.DiscCount, Compilation: t.Compilation, Rating: t.Rating,
			DurationMS: t.DurationMS, FileSize: t.FileSize, Format: t.Format, SampleRate: t.SampleRate,
			BitRateKbps: t.BitRateKbps, MatchStatus: t.MatchStatus, Available: t.Available,
			ArtworkToken: t.ArtworkToken, AlbumCloudID: t.AlbumCloudID,
		})
	}
	return out, nil
}

// CheckUpload inspects whether candidate local files (by SHA-256 hex digest)
// or a local library record already exist in the target account's cloud ledger.
func (s *Service) CheckUpload(ctx context.Context, r UploadCheckRequest) (UploadCheckResponse, error) {
	out := UploadCheckResponse{AccountID: r.AccountID, Duplicates: []UploadDuplicate{}}
	if _, err := s.account(ctx, r.AccountID); err != nil {
		return out, err
	}
	if (len(r.FileSHA256) == 0) == (r.Library == nil) {
		return out, ErrInvalidRequest
	}
	if r.Library != nil {
		items, err := s.libraryItems(ctx, *r.Library)
		if err != nil {
			return out, err
		}
		if len(items) == 0 {
			return out, ErrInvalidRequest
		}
		out.Total = len(items)
		for _, item := range items {
			digest, err := fileSHA256Hex(item.LocalPath)
			if err != nil {
				return out, err
			}
			hit, ok, err := s.deps.Store.CloudUpload(ctx, r.AccountID, "file:"+digest)
			if err != nil {
				return out, err
			}
			if ok {
				out.Duplicates = append(out.Duplicates, UploadDuplicate{
					Key: item.SourceRef, CloudID: hit.CloudID, UniversalID: hit.UniversalID,
					Title: hit.Title, Artist: hit.ArtistName, Album: hit.AlbumName,
				})
			}
		}
		return out, nil
	}
	if len(r.FileSHA256) > 500 {
		return out, ErrInvalidRequest
	}
	out.Total = len(r.FileSHA256)
	for _, raw := range r.FileSHA256 {
		digest := strings.ToLower(strings.TrimSpace(raw))
		if len(digest) != 64 {
			return out, ErrInvalidRequest
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return out, ErrInvalidRequest
		}
		hit, ok, err := s.deps.Store.CloudUpload(ctx, r.AccountID, "file:"+digest)
		if err != nil {
			return out, err
		}
		if ok {
			out.Duplicates = append(out.Duplicates, UploadDuplicate{
				Key: digest, CloudID: hit.CloudID, UniversalID: hit.UniversalID,
				Title: hit.Title, Artist: hit.ArtistName, Album: hit.AlbumName,
			})
		}
	}
	return out, nil
}

func fileSHA256Hex(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", ErrInvalidRequest
	}
	if info.Size() > MaxUploadFileBytes {
		return "", ErrFileTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, MaxUploadFileBytes+1)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Service) EditTracks(ctx context.Context, r EditTracksRequest) (EditTracksResponse, error) {
	var out EditTracksResponse
	if len(r.Edits) == 0 {
		return out, ErrInvalidRequest
	}
	edits := make([]cloudlibrary.TrackEdit, len(r.Edits))
	for i, e := range r.Edits {
		if e.CloudID == 0 || e == (TrackEdit{CloudID: e.CloudID}) {
			return out, ErrInvalidRequest
		}
		edits[i] = cloudlibrary.TrackEdit(e)
	}
	unlock, err := s.lock(ctx, r.AccountID)
	if err != nil {
		return out, err
	}
	defer unlock()
	cl, _, err := s.client(ctx, r.AccountID)
	if err != nil {
		return out, err
	}
	rev, err := cl.EditTracks(ctx, edits)
	if err != nil {
		return out, err
	}
	s.refresh(ctx, r.AccountID)
	return EditTracksResponse{AccountID: r.AccountID, Revision: rev, Updated: len(edits)}, nil
}

func (s *Service) DeleteTracks(ctx context.Context, r DeleteTracksRequest) (DeleteTracksResponse, error) {
	var out DeleteTracksResponse
	mode := map[string]cloudlibrary.DeleteMode{"everywhere": cloudlibrary.DeleteEverywhere, "honor_user_setting": cloudlibrary.DeleteHonorUserSetting}[r.Mode]
	if mode == 0 || len(r.CloudIDs) == 0 {
		return out, ErrInvalidRequest
	}
	for _, id := range r.CloudIDs {
		if id == 0 {
			return out, ErrInvalidRequest
		}
	}
	unlock, err := s.lock(ctx, r.AccountID)
	if err != nil {
		return out, err
	}
	defer unlock()
	cl, _, err := s.client(ctx, r.AccountID)
	if err != nil {
		return out, err
	}
	rev, err := cl.DeleteTracks(ctx, r.CloudIDs, mode)
	if err != nil {
		return out, err
	}
	defer s.refresh(ctx, r.AccountID)
	err = s.deps.Store.ReconcileCloudUploads(context.WithoutCancel(ctx), r.AccountID, nil, r.CloudIDs, nil)
	return DeleteTracksResponse{AccountID: r.AccountID, Revision: rev, Deleted: len(r.CloudIDs)}, err
}

func (s *Service) reconcile(ctx context.Context, cl CloudClient, id string, rev uint32) (cloudlibrary.TrackDelta, error) {
	delta, err := cl.ListTracksDelta(ctx, rev)
	if err != nil {
		return delta, err
	}
	var snapshot map[uint32]bool
	if !delta.IsDelta {
		snapshot = make(map[uint32]bool, len(delta.Tracks))
		for _, t := range delta.Tracks {
			snapshot[t.CloudID] = true
		}
	}
	err = s.deps.Store.ReconcileCloudUploads(ctx, id, &delta.Revision, delta.DeletedIDs, snapshot)
	return delta, err
}

func validateFile(path string, strict *bool) error {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".m4a", ".mp4":
	case ".flac", ".mp3":
		if strict != nil && *strict {
			return ErrInvalidRequest
		}
	default:
		return ErrUnsupportedFormat
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return ErrInvalidRequest
	}
	if info.Size() > MaxUploadFileBytes {
		return ErrFileTooLarge
	}
	if ext == ".m4a" || ext == ".mp4" {
		f, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
		}
		defer f.Close()
		_, err = supportedMP4(f, info.Size())
		return err
	}
	return nil
}
