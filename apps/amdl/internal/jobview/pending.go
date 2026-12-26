package jobview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// DefaultPendingPoll is the polling cadence while waiting for a pending_adds
// entry to resolve into library records and jobs.
const DefaultPendingPoll = 250 * time.Millisecond

const (
	maxPendingConcurrency = 8
	snapshotPollTimeout   = 10 * time.Second
)

// PendingTrack identifies a pending_adds row returned by POST /api/v1/downloads.
type PendingTrack struct {
	URL       string
	PendingID int64
}

// PendingOutcome is the deterministic resolution outcome of a pending add from
// GET /api/v1/library/pending/{pending_id}.
type PendingOutcome struct {
	PendingID         int64
	Kind              domain.PendingAddKind
	CatalogID         string
	Status            domain.PendingStatus
	JobID             string
	JobIDs            []string
	Resource          *domain.ResourceRef
	Resources         []domain.ResourceRef
	AlreadyDownloaded bool
	Failed            bool
	Removed           bool
	Error             string
	TimedOut          bool
}

// IsSongLink reports whether rawURL is a bare song or ISRC link that resolves
// to a single parent album record.
func IsSongLink(rawURL string) bool {
	if _, ok, err := applemusic.ParseISRC(strings.TrimSpace(rawURL)); ok && err == nil {
		return true
	}
	parsed, err := applemusic.ParseURL(strings.TrimSpace(rawURL), applemusic.AlbumTrackModeSong)
	return err == nil && parsed.Type == applemusic.TypeSong
}

// WaitPending waits for a single pending add using GET /api/v1/library/pending/{id}.
// See WaitPendingBatch for timeout, cancellation, and error semantics.
func WaitPending(parentCtx context.Context, c *client.Client, track PendingTrack, timeout, pollInterval time.Duration) (PendingOutcome, error) {
	outcomes, err := WaitPendingBatch(parentCtx, c, []PendingTrack{track}, timeout, pollInterval)
	if err != nil {
		return PendingOutcome{PendingID: track.PendingID}, err
	}
	if len(outcomes) == 0 {
		return PendingOutcome{PendingID: track.PendingID}, nil
	}
	return outcomes[0], nil
}

// WaitPendingBatch polls GET /api/v1/library/pending/{pending_id} concurrently
// across all tracks under ONE shared timeout budget derived from parentCtx.
//
// Semantics:
//   - When parentCtx is cancelled (e.g. SIGINT), returns parentCtx.Err() and
//     never marks TimedOut.
//   - When timeout <= 0, performs exactly one bounded snapshot check per track
//     so already-settled items return immediately and still-active items report
//     TimedOut=true.
//   - Any backend or transport failure (such as HTTP 500) is propagated rather
//     than masked as a timeout.
//   - When the shared timeout expires while one or more tracks are still
//     resolving or queued_for_picker, those tracks have TimedOut=true (keeping
//     any already-settled sibling outcomes) and err is nil.
func WaitPendingBatch(parentCtx context.Context, c *client.Client, tracks []PendingTrack, timeout, pollInterval time.Duration) ([]PendingOutcome, error) {
	if len(tracks) == 0 {
		return nil, nil
	}
	if err := parentCtx.Err(); err != nil {
		return nil, err
	}
	if pollInterval <= 0 {
		pollInterval = DefaultPendingPoll
	}

	lookOnce := timeout <= 0
	var (
		waitCtx    context.Context
		waitCancel context.CancelFunc
	)
	if lookOnce {
		waitCtx, waitCancel = context.WithTimeout(parentCtx, snapshotPollTimeout)
	} else {
		waitCtx, waitCancel = context.WithTimeout(parentCtx, timeout)
	}
	defer waitCancel()

	batchCtx, batchCancel := context.WithCancel(waitCtx)
	defer batchCancel()

	outcomes := make([]PendingOutcome, len(tracks))
	var (
		firstErr error
		errOnce  sync.Once
	)
	recordErr := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			batchCancel()
		})
	}

	sem := make(chan struct{}, min(len(tracks), maxPendingConcurrency))
	var wg sync.WaitGroup
	for i, tr := range tracks {
		wg.Add(1)
		go func(idx int, track PendingTrack) {
			defer wg.Done()
			out, err := waitOnePending(parentCtx, waitCtx, batchCtx, c, sem, track, lookOnce, pollInterval)
			if err != nil {
				recordErr(err)
				return
			}
			outcomes[idx] = out
		}(i, tr)
	}
	wg.Wait()

	if err := parentCtx.Err(); err != nil {
		return nil, err
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return outcomes, nil
}

func waitOnePending(parentCtx, waitCtx, batchCtx context.Context, c *client.Client, sem chan struct{}, track PendingTrack, lookOnce bool, pollInterval time.Duration) (PendingOutcome, error) {
	out := PendingOutcome{
		PendingID: track.PendingID,
		Status:    domain.PendingStatusResolving,
	}
	for {
		if err := parentCtx.Err(); err != nil {
			return out, err
		}
		// Acquire a concurrency token only for the duration of one HTTP call
		// so sleeping tracks never starve remaining tracks in batches > 8.
		select {
		case sem <- struct{}{}:
		case <-batchCtx.Done():
			if perr := parentCtx.Err(); perr != nil {
				return out, perr
			}
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				out.TimedOut = true
			}
			return out, nil
		}
		st, err := fetchPendingStatus(batchCtx, c, track.PendingID)
		<-sem
		if err != nil {
			if perr := parentCtx.Err(); perr != nil {
				return out, perr
			}
			if !lookOnce && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				out.TimedOut = true
				return out, nil
			}
			// If another track in the batch failed and cancelled batchCtx, stop quietly.
			if batchCtx.Err() != nil && waitCtx.Err() == nil {
				return out, nil
			}
			return out, err
		}

		out.Kind = st.Kind
		out.CatalogID = st.CatalogID
		out.Status = st.Status
		out.Resource = st.Resource
		out.Resources = slices.Clone(st.Resources)
		out.AlreadyDownloaded = st.AlreadyDownloaded
		out.Error = st.Error
		// A multi-album artist can have queued jobs before the picker has
		// admitted every record. Preserve those IDs even on timeout.
		out.JobIDs = dedupStrings(st.JobIDs)

		switch st.Status {
		case domain.PendingStatusJobCreated:
			if len(out.JobIDs) > 0 {
				out.JobID = out.JobIDs[0]
				return out, nil
			}
			// Defensive: job_created without job_ids is not settled; keep waiting until deadline.
		case domain.PendingStatusCompleted:
			return out, nil
		case domain.PendingStatusFailed:
			out.Failed = true
			if out.Error == "" {
				out.Error = "pending add could not be resolved"
			}
			return out, nil
		case domain.PendingStatusRemoved:
			out.Removed = true
			if out.Error == "" {
				out.Error = fmt.Sprintf("pending add #%d was removed before resolution", track.PendingID)
			}
			return out, nil
		case domain.PendingStatusResolving, domain.PendingStatusQueuedForPicker:
			// Still in progress; continue polling unless lookOnce or deadline reached.
		default:
			return out, fmt.Errorf("pending add #%d returned unknown status %q", track.PendingID, st.Status)
		}

		if lookOnce {
			out.TimedOut = true
			return out, nil
		}

		timer := time.NewTimer(pollInterval)
		select {
		case <-batchCtx.Done():
			timer.Stop()
			if perr := parentCtx.Err(); perr != nil {
				return out, perr
			}
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				out.TimedOut = true
			}
			return out, nil
		case <-timer.C:
		}
	}
}

func fetchPendingStatus(ctx context.Context, c *client.Client, id int64) (domain.PendingAddStatus, error) {
	path := "/api/v1/library/pending/" + strconv.FormatInt(id, 10)
	raw, err := c.Call(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && (apiErr.Status == http.StatusNotFound || apiErr.Code == "resource_not_found") {
			return domain.PendingAddStatus{
				PendingID: id,
				Status:    domain.PendingStatusRemoved,
				Error:     apiErr.Message,
			}, nil
		}
		return domain.PendingAddStatus{}, err
	}
	var st domain.PendingAddStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return domain.PendingAddStatus{}, fmt.Errorf("decode pending status #%d: %w", id, err)
	}
	if st.PendingID == 0 {
		st.PendingID = id
	}
	return st, nil
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
