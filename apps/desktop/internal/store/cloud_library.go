package store

import (
	"bytes"
	"context"
	"strings"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

// A CloudLibrary belongs to one open panel and one explicit target. Replacing
// the pointer retires all outstanding reads, even after switching A → B → A.
type CloudLibrary struct {
	AccountID                  string
	Jobs                       []domain.CloudJobSummary
	JobsErr                    string
	LoadingJobs, jobsDirty     bool
	Tracks                     *domain.CloudTracksResponse
	TracksErr                  string
	LoadingTracks, tracksDirty bool
	Preview                    *domain.CloudTransferPreview
	PreviewURL, PreviewErr     string
	Checking                   bool
	previewSeq                 uint64
	Pending                    map[string]bool
	ActionErr                  string
}

func eligibleCloudAccount(a client.Account) bool {
	return strings.TrimSpace(a.ID) != "" && a.State == client.AccountActive && a.Enabled && !a.Locked && !a.NeedsLogin && !a.DeviceLimitReached
}

func (s *Store) CloudAccounts() []client.Account {
	var accounts []client.Account
	for _, a := range s.Server.Accounts {
		if eligibleCloudAccount(a) {
			accounts = append(accounts, a)
		}
	}
	return accounts
}

func (s *Store) CloudAccountEligible(id string) bool {
	a := s.account(id)
	return a != nil && eligibleCloudAccount(*a)
}

func (s *Store) OpenCloudLibrary(id string) {
	if !s.CloudAccountEligible(id) {
		return
	}
	s.Cloud = &CloudLibrary{AccountID: id, Pending: make(map[string]bool)}
	s.markDirty(DirtyCloudLibrary)
	s.LoadCloudJobs()
}

func (s *Store) CloseCloudLibrary() {
	s.Cloud = nil
	s.markDirty(DirtyCloudLibrary)
}

// Coalesce bursts of SSE invalidations during a read into one trailing read.
func (s *Store) LoadCloudJobs() {
	b, c, ctx := s.Cloud, s.client, s.ctx
	if b == nil || c == nil || !s.CloudAccountEligible(b.AccountID) {
		return
	}
	if b.LoadingJobs {
		b.jobsDirty = true
		return
	}
	b.LoadingJobs = true
	s.markDirty(DirtyCloudLibrary)
	go func() {
		page, err := c.ListCloudLibraryJobs(ctx, domain.CloudJobListFilter{AccountID: b.AccountID, Limit: 200})
		s.postIf(ctx, func() {
			if b != s.Cloud {
				return
			}
			b.LoadingJobs = false
			b.JobsErr = ""
			if err != nil {
				b.JobsErr = Reason(err)
			} else {
				b.Jobs = page.Jobs
			}
			s.markDirty(DirtyCloudLibrary)
			if b.jobsDirty {
				b.jobsDirty = false
				s.LoadCloudJobs()
			}
		})
	}()
}

func (s *Store) LoadCloudTracks() {
	b, c, ctx := s.Cloud, s.client, s.ctx
	if b == nil || c == nil || !s.CloudAccountEligible(b.AccountID) {
		return
	}
	if b.LoadingTracks {
		b.tracksDirty = true
		return
	}
	b.LoadingTracks = true
	s.markDirty(DirtyCloudLibrary)
	go func() {
		resp, err := c.WithTimeout(3*time.Minute).ListCloudLibraryTracks(ctx, b.AccountID, true)
		s.postIf(ctx, func() {
			if b != s.Cloud {
				return
			}
			b.LoadingTracks = false
			b.TracksErr = ""
			if err != nil {
				b.TracksErr = Reason(err)
			} else {
				b.Tracks = &resp
			}
			s.markDirty(DirtyCloudLibrary)
			if b.tracksDirty {
				b.tracksDirty = false
				s.LoadCloudTracks()
			}
		})
	}()
}

func (s *Store) PreviewCloudTransfer(req domain.CloudTransferRequest) {
	b, c, ctx := s.Cloud, s.client, s.ctx
	if b == nil || c == nil || req.AccountID != b.AccountID || !s.CloudAccountEligible(req.AccountID) || req.URL == "" {
		return
	}
	b.previewSeq++
	seq := b.previewSeq
	b.Preview, b.PreviewErr, b.Checking, b.PreviewURL = nil, "", true, req.URL
	s.markDirty(DirtyCloudLibrary)
	go func() {
		p, err := c.WithTimeout(3*time.Minute).PreviewCloudLibraryTransfer(ctx, req)
		s.postIf(ctx, func() {
			if b != s.Cloud || seq != b.previewSeq {
				return
			}
			b.Checking = false
			if err != nil {
				b.PreviewErr = Reason(err)
			} else {
				b.Preview = &p
			}
			s.markDirty(DirtyCloudLibrary)
		})
	}()
}

func (b *CloudLibrary) CanTransfer(url string) bool {
	p := b.Preview
	return p != nil && p.AccountID == b.AccountID && p.SourceAccountID != "" && b.PreviewURL == url &&
		p.Summary.CatalogAdd+p.Summary.Upload > 0
}

// Independent job actions can run concurrently. A submission or a track edit
// stays bound to the account and row that initiated it.
func (s *Store) cloudAction(key string, call func(context.Context, *client.Client, string) error, done func()) {
	b, c, ctx := s.Cloud, s.client, s.ctx
	if b == nil || c == nil || b.Pending[key] || !s.CloudAccountEligible(b.AccountID) {
		return
	}
	b.Pending[key] = true
	b.ActionErr = ""
	s.markDirty(DirtyCloudLibrary)
	go func() {
		err := call(ctx, c, b.AccountID)
		s.postIf(ctx, func() {
			if b != s.Cloud {
				return
			}
			delete(b.Pending, key)
			s.markDirty(DirtyCloudLibrary)
			if err != nil {
				b.ActionErr = Reason(err)
				return
			}
			if key == "track" {
				s.LoadCloudTracks()
			} else {
				s.LoadCloudJobs()
			}
			if done != nil {
				done()
			}
		})
	}()
}

func (s *Store) UploadCloudFile(name string, data []byte, duplicate bool, done func()) {
	s.cloudAction("submit", func(ctx context.Context, c *client.Client, id string) error {
		_, err := c.WithTimeout(10*time.Minute).UploadCloudLibraryFileWith(ctx, id, name, bytes.NewReader(data), client.CloudLibraryFileOptions{AllowDuplicate: duplicate})
		return err
	}, done)
}

func (s *Store) UploadCloudRecord(ref domain.ResourceRef, duplicate bool, done func()) {
	if !ref.Valid() || ref.Kind == domain.ResourceMusicVideo {
		return
	}
	s.cloudAction("submit", func(ctx context.Context, c *client.Client, id string) error {
		_, err := c.CreateCloudLibraryUpload(ctx, domain.CloudUploadRequest{
			AccountID: id, AllowDuplicate: duplicate,
			Library: &domain.CloudLibraryUploadSource{Kind: ref.Kind.Plural(), ID: ref.ID},
		})
		return err
	}, done)
}

func (s *Store) StartCloudTransfer(req domain.CloudTransferRequest, done func()) {
	if s.Cloud == nil || req.AccountID != s.Cloud.AccountID || !s.Cloud.CanTransfer(req.URL) {
		return
	}
	s.cloudAction("submit", func(ctx context.Context, c *client.Client, _ string) error {
		_, err := c.WithTimeout(3*time.Minute).CreateCloudLibraryTransfer(ctx, req)
		return err
	}, done)
}

func (s *Store) CancelCloudJob(job string) {
	s.cloudAction("job:"+job, func(ctx context.Context, c *client.Client, _ string) error {
		_, err := c.CancelCloudLibraryJob(ctx, job)
		return err
	}, nil)
}

func (s *Store) RetryCloudJob(job string) {
	s.cloudAction("job:"+job, func(ctx context.Context, c *client.Client, _ string) error {
		_, err := c.RetryCloudLibraryJob(ctx, job)
		return err
	}, nil)
}

func (s *Store) DeleteCloudJob(job string) {
	s.cloudAction("job:"+job, func(ctx context.Context, c *client.Client, _ string) error {
		return c.DeleteCloudLibraryJob(ctx, job)
	}, nil)
}

func (s *Store) RenameCloudTrack(track uint32, title string, done func()) {
	s.cloudAction("track", func(ctx context.Context, c *client.Client, id string) error {
		_, err := c.EditCloudLibraryTracks(ctx, domain.CloudEditTracksRequest{AccountID: id, Edits: []domain.CloudTrackEdit{{CloudID: track, Title: &title}}})
		return err
	}, done)
}

func (s *Store) DeleteCloudTracks(tracks []uint32, done func()) {
	s.cloudAction("track", func(ctx context.Context, c *client.Client, id string) error {
		_, err := c.DeleteCloudLibraryTracks(ctx, domain.CloudDeleteTracksRequest{AccountID: id, CloudIDs: tracks, Mode: "everywhere"})
		return err
	}, done)
}
