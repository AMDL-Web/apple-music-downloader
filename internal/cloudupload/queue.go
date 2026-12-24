package cloudupload

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/db"
)

// Inputs required after restart are private and never include tokens.
type jobInput struct {
	Songs           []applemusic.Song
	Metadata        *MetadataOverride
	ItemMetadata    []*MetadataOverride
	ArtworkPath     string
	ArtworkFallback bool
	Cleanup         bool
}

func (s *Service) notify() {
	s.invalidate()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) enqueue(ctx context.Context, j JobDetail, in jobInput) (JobDetail, error) {
	if len(j.Items) == 0 {
		return JobDetail{}, ErrInvalidRequest
	}
	data, err := json.Marshal(in)
	if err != nil {
		return JobDetail{}, err
	}
	now := time.Now().UTC()
	j.ID, j.Status, j.CreatedAt, j.UpdatedAt, j.TotalItems = rand.Text(), JobQueued, now, now, len(j.Items)
	for k := range j.Items {
		i := &j.Items[k]
		i.ID, i.JobID, i.Position, i.UpdatedAt = rand.Text(), j.ID, k+1, now
		if i.Status == "" {
			i.Status = ItemQueued
		}
		if i.Status == ItemSkipped {
			j.SkippedItems++
		}
	}
	if err = s.deps.Store.CreateCloudJob(ctx, j, data); err != nil {
		return JobDetail{}, err
	}
	s.notify()
	return j, nil
}

func (s *Service) ListJobs(ctx context.Context, f JobListFilter) (JobListPage, error) {
	if f.Limit == 0 {
		f.Limit = 50
	}
	if f.Limit < 1 || f.Limit > 200 || f.Offset < 0 {
		return JobListPage{}, ErrInvalidRequest
	}
	switch f.Status {
	case "", JobQueued, JobRunning, JobCompleted, JobFailed, JobCancelled:
	default:
		return JobListPage{}, ErrInvalidRequest
	}
	switch f.Kind {
	case "", JobKindUploadFiles, JobKindUploadLibrary, JobKindTransfer:
	default:
		return JobListPage{}, ErrInvalidRequest
	}
	return s.deps.Store.ListCloudJobs(ctx, f)
}

func (s *Service) GetJob(ctx context.Context, id string) (JobDetail, error) {
	j, err := s.deps.Store.CloudJob(ctx, id)
	if errors.Is(err, db.ErrJobNotFound) {
		err = ErrJobNotFound
	}
	return j, err
}

func (s *Service) Start(parent context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		return
	}
	ctx, stop := context.WithCancel(parent)
	s.stop = stop
	if err := s.recoverJobs(ctx); err != nil && ctx.Err() == nil {
		s.deps.Logger.Error("recover cloud jobs", "err", err)
	}
	s.wg.Go(func() {
		for ctx.Err() == nil {
			ran, err := s.dispatch(ctx)
			if err != nil && ctx.Err() == nil {
				s.deps.Logger.Error("dispatch cloud job", "err", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			} else if !ran {
				select {
				case <-ctx.Done():
					return
				case <-s.wake:
				}
			}
		}
	})
}

func (s *Service) Close() error {
	s.mu.Lock()
	if s.stop != nil {
		s.stop()
	}
	s.mu.Unlock()
	s.wg.Wait()
	return nil
}

// recoverJobs runs under mu before the dispatcher starts.
func (s *Service) recoverJobs(ctx context.Context) error {
	for {
		page, err := s.ListJobs(ctx, JobListFilter{Status: JobRunning})
		if err != nil || len(page.Jobs) == 0 {
			return err
		}
		for _, j := range page.Jobs {
			if err := s.finish(ctx, j, JobFailed, errors.New("cloud job interrupted by shutdown")); err != nil {
				return err
			}
		}
	}
}

func (s *Service) finish(ctx context.Context, j JobSummary, status JobStatus, cause error) error {
	now := time.Now().UTC()
	j.Status, j.FinishedAt, j.UpdatedAt = status, &now, now
	if cause != nil {
		j.Error = cause.Error()
	}
	if err := s.deps.Store.SetCloudJob(ctx, j); err != nil {
		return err
	}
	s.invalidate()
	return nil
}

func (s *Service) claim(ctx context.Context) (JobDetail, context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := s.deps.Store.NextCloudJob(ctx)
	if err != nil || id == "" {
		return JobDetail{}, nil, err
	}
	j, err := s.GetJob(ctx, id)
	if err != nil {
		return JobDetail{}, nil, err
	}
	now := time.Now().UTC()
	j.Status, j.StartedAt, j.UpdatedAt = JobRunning, &now, now
	if err = s.deps.Store.SetCloudJob(ctx, j.JobSummary); err != nil {
		return JobDetail{}, nil, err
	}
	var jobCtx context.Context
	jobCtx, s.cancel = context.WithCancel(ctx)
	s.running, s.finished = id, make(chan struct{})
	s.invalidate()
	return j, jobCtx, nil
}

func (s *Service) dispatch(parent context.Context) (bool, error) {
	j, ctx, err := s.claim(parent)
	if err != nil || ctx == nil {
		return false, err
	}
	var in jobInput
	if err = s.deps.Store.CloudJobInput(ctx, j.ID, &in); err == nil {
		err = s.execute(ctx, &j, in)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(s.finished)
	defer s.cancel()
	s.running = ""
	status := JobCompleted
	if ctx.Err() != nil {
		status, err = JobCancelled, ctx.Err()
	} else if err != nil {
		status = JobFailed
	}
	if in.Cleanup && status == JobCompleted {
		s.cleanup(j, in.ArtworkPath)
	}
	return true, s.finish(context.WithoutCancel(ctx), j.JobSummary, status, err)
}

func (s *Service) cleanup(j JobDetail, artworkPath string) {
	remove := func(path string) {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.deps.Logger.Warn("remove staged cloud upload", "err", err)
		}
	}
	for _, i := range j.Items {
		if i.SourceKind == "local_file" {
			remove(i.LocalPath)
		}
	}
	if artworkPath != "" {
		remove(artworkPath)
	}
}

func (s *Service) CancelJob(ctx context.Context, id string) (JobDetail, error) {
	s.mu.Lock()
	if id != "" && s.running == id {
		s.cancel()
		done := s.finished
		s.mu.Unlock()
		select {
		case <-done:
			return s.GetJob(ctx, id)
		case <-ctx.Done():
			return JobDetail{}, ctx.Err()
		}
	}
	defer s.mu.Unlock()
	j, err := s.GetJob(ctx, id)
	if err != nil {
		return JobDetail{}, err
	}
	if j.Status != JobQueued {
		return JobDetail{}, ErrJobNotCancellable
	}
	if err = s.finish(ctx, j.JobSummary, JobCancelled, context.Canceled); err != nil {
		return JobDetail{}, err
	}
	return s.GetJob(ctx, id)
}

func (s *Service) RetryJob(ctx context.Context, id string) (JobDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.GetJob(ctx, id)
	if err != nil {
		return JobDetail{}, err
	}
	if j.Status != JobFailed && j.Status != JobCancelled {
		return JobDetail{}, ErrJobNotRetryable
	}
	j.Status, j.Error, j.UpdatedAt, j.StartedAt, j.FinishedAt = JobQueued, "", time.Now().UTC(), nil, nil
	if err = s.deps.Store.SetCloudJob(ctx, j.JobSummary); err != nil {
		return JobDetail{}, err
	}
	s.notify()
	return s.GetJob(ctx, id)
}

func (s *Service) DeleteJob(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.GetJob(ctx, id)
	if err != nil {
		return err
	}
	if j.Status == JobRunning || j.Status == JobQueued {
		return ErrJobActive
	}
	var in jobInput
	if err = s.deps.Store.CloudJobInput(ctx, id, &in); err != nil {
		return err
	}
	if err = s.deps.Store.DeleteCloudJob(ctx, id); err != nil {
		return err
	}
	if in.Cleanup && j.Status != JobCompleted {
		s.cleanup(j, in.ArtworkPath)
	}
	s.invalidate()
	return nil
}
