package store

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"strings"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

// CloudDialogMode selects which focused cloud dialog is currently open.
type CloudDialogMode uint8

const (
	CloudModeNone CloudDialogMode = iota
	CloudModeUpload
	CloudModeTransfer
	CloudModeTracks
)

// CloudActivity holds live background cloud uploads/transfers for the sidebar
// activity card, independent of whether any cloud dialog is open.
type CloudActivity struct {
	Active          []domain.CloudJobSummary
	Failed          *domain.CloudJobSummary
	CompletedEvent  *domain.CloudJobSummary
	CompletedSeq    uint64
	Pending         map[string]bool
	seenActive      map[string]domain.CloudJobSummary
	dismissedFailed map[string]bool
	loading, dirty  bool
	primed          bool
	gen             uint64
}

func (a *CloudActivity) reset() {
	gen := a.gen + 1
	*a = CloudActivity{gen: gen}
}

// CloudLibrary belongs to one focused open dialog and one explicit target
// account. Replacing the pointer retires all outstanding reads, even after
// switching A -> B -> A.
type CloudLibrary struct {
	Mode                       CloudDialogMode
	AccountID                  string
	ExcludeAccountID           string
	Check                      *domain.CloudUploadCheckResponse
	CheckErr                   string
	CheckingDuplicate          bool
	checkSeq                   uint64
	Tracks                     *domain.CloudTracksResponse
	TracksErr                  string
	LoadingTracks, tracksDirty bool
	Preview                    *domain.CloudTransferPreview
	PreviewURL, PreviewErr     string
	PreviewQuality             domain.CloudQualityMode
	PreviewLocalCopy           domain.CloudLocalCopyPolicy
	UploadEligible             bool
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

// CloudTargetAccounts returns eligible cloud accounts excluding excludeID
// (used by cross-region transfer so an account can never transfer to itself).
func (s *Store) CloudTargetAccounts(excludeID string) []client.Account {
	excludeID = strings.TrimSpace(excludeID)
	var accounts []client.Account
	for _, a := range s.Server.Accounts {
		if eligibleCloudAccount(a) && (excludeID == "" || a.ID != excludeID) {
			accounts = append(accounts, a)
		}
	}
	return accounts
}

func (s *Store) CloudAccountEligible(id string) bool {
	a := s.account(id)
	return a != nil && eligibleCloudAccount(*a)
}

func (s *Store) CloudNotice(text string, failed bool) {
	s.setNotice(text, failed)
}

func (s *Store) OpenCloudDialog(mode CloudDialogMode, accountID, excludeAccountID string) {
	if mode == CloudModeNone || !s.CloudAccountEligible(accountID) || (excludeAccountID != "" && accountID == excludeAccountID) {
		return
	}
	s.Cloud = &CloudLibrary{
		Mode:             mode,
		AccountID:        accountID,
		ExcludeAccountID: excludeAccountID,
		Pending:          make(map[string]bool),
	}
	s.markDirty(DirtyCloudLibrary)
	if mode == CloudModeTracks {
		s.LoadCloudTracks()
	}
}

func (s *Store) SwitchCloudAccount(id string) {
	if s.Cloud == nil || s.Cloud.AccountID == id || s.Cloud.Pending["submit"] {
		return
	}
	s.OpenCloudDialog(s.Cloud.Mode, id, s.Cloud.ExcludeAccountID)
}

func (s *Store) CloseCloudDialog() {
	if s.Cloud == nil {
		return
	}
	s.Cloud = nil
	s.markDirty(DirtyCloudLibrary)
}

// PrimeCloudActivity triggers the initial background activity fetch once per
// connection after eligible cloud accounts appear.
func (s *Store) PrimeCloudActivity() {
	if s == nil || s.CloudActivity.primed || s.client == nil || len(s.CloudAccounts()) == 0 {
		return
	}
	s.CloudActivity.primed = true
	s.LoadCloudActivity()
}

// LoadCloudActivity refreshes live background cloud jobs for the sidebar slot.
// Coalesces bursts of SSE invalidations into one trailing read.
func (s *Store) LoadCloudActivity() {
	c, ctx := s.client, s.ctx
	if c == nil || len(s.CloudAccounts()) == 0 {
		return
	}
	a := &s.CloudActivity
	if a.loading {
		a.dirty = true
		return
	}
	a.loading = true
	gen := a.gen
	go func() {
		page, err := c.ListCloudLibraryJobs(ctx, domain.CloudJobListFilter{Limit: 50})
		s.postIf(ctx, func() {
			if a.gen != gen {
				return
			}
			a.loading = false
			if err == nil {
				s.applyCloudActivity(page.Jobs)
			}
			if a.dirty {
				a.dirty = false
				s.LoadCloudActivity()
			}
		})
	}()
}

func (s *Store) applyCloudActivity(jobs []domain.CloudJobSummary) {
	a := &s.CloudActivity
	if a.seenActive == nil {
		a.seenActive = make(map[string]domain.CloudJobSummary)
	}
	if a.dismissedFailed == nil {
		a.dismissedFailed = make(map[string]bool)
	}
	var active []domain.CloudJobSummary
	nextSeen := make(map[string]domain.CloudJobSummary)
	byID := make(map[string]domain.CloudJobSummary, len(jobs))
	for _, j := range jobs {
		byID[j.ID] = j
		if j.Status == domain.CloudJobRunning || j.Status == domain.CloudJobQueued {
			active = append(active, j)
			nextSeen[j.ID] = j
		}
	}
	// Running jobs first, then queued.
	for i := 0; i < len(active); i++ {
		if active[i].Status == domain.CloudJobRunning {
			continue
		}
		for k := i + 1; k < len(active); k++ {
			if active[k].Status == domain.CloudJobRunning {
				active[i], active[k] = active[k], active[i]
				break
			}
		}
	}
	var failed *domain.CloudJobSummary
	var completed *domain.CloudJobSummary
	for id := range a.seenActive {
		if j, ok := byID[id]; ok {
			switch j.Status {
			case domain.CloudJobCompleted:
				copyJob := j
				completed = &copyJob
			case domain.CloudJobFailed:
				if !a.dismissedFailed[j.ID] {
					copyJob := j
					failed = &copyJob
				}
			}
		}
	}
	// Preserve a previously shown un-dismissed failure if still failed.
	if failed == nil && a.Failed != nil && !a.dismissedFailed[a.Failed.ID] {
		if cur, ok := byID[a.Failed.ID]; ok && cur.Status == domain.CloudJobFailed {
			copyJob := cur
			failed = &copyJob
		}
	}
	a.Active = active
	a.Failed = failed
	a.seenActive = nextSeen
	if completed != nil {
		a.CompletedEvent = completed
		a.CompletedSeq++
	}
	s.markDirty(DirtyCloudLibrary)
}

func (s *Store) DismissFailedCloudJob(id string) {
	a := &s.CloudActivity
	if a.dismissedFailed == nil {
		a.dismissedFailed = make(map[string]bool)
	}
	a.dismissedFailed[id] = true
	if a.Failed != nil && a.Failed.ID == id {
		a.Failed = nil
	}
	s.markDirty(DirtyCloudLibrary)
	// Best-effort remove finished failure record on server so it stays tidy.
	if c, ctx := s.client, s.ctx; c != nil {
		go func() {
			_ = c.DeleteCloudLibraryJob(ctx, id)
		}()
	}
}

func (s *Store) cloudActivityAction(jobID string, call func(context.Context, *client.Client) error) {
	c, ctx := s.client, s.ctx
	if c == nil || jobID == "" {
		return
	}
	a := &s.CloudActivity
	if a.Pending == nil {
		a.Pending = make(map[string]bool)
	}
	key := "job:" + jobID
	if a.Pending[key] {
		return
	}
	a.Pending[key] = true
	gen := a.gen
	s.markDirty(DirtyCloudLibrary)
	go func() {
		err := call(ctx, c)
		s.postIf(ctx, func() {
			if a.gen != gen {
				return
			}
			delete(a.Pending, key)
			if err != nil {
				s.setNotice(Reason(err), true)
			}
			s.markDirty(DirtyCloudLibrary)
			s.LoadCloudActivity()
		})
	}()
}

func (s *Store) CancelCloudJob(jobID string) {
	s.cloudActivityAction(jobID, func(ctx context.Context, c *client.Client) error {
		_, err := c.CancelCloudLibraryJob(ctx, jobID)
		return err
	})
}

func (s *Store) RetryCloudJob(jobID string) {
	if s.CloudActivity.dismissedFailed != nil {
		delete(s.CloudActivity.dismissedFailed, jobID)
	}
	s.cloudActivityAction(jobID, func(ctx context.Context, c *client.Client) error {
		_, err := c.RetryCloudLibraryJob(ctx, jobID)
		return err
	})
}

func (s *Store) ClearCloudActionErr() {
	if s.Cloud == nil || s.Cloud.ActionErr == "" {
		return
	}
	s.Cloud.ActionErr = ""
	s.markDirty(DirtyCloudLibrary)
}

func (s *Store) ClearCloudUploadCheck() {
	b := s.Cloud
	if b == nil {
		return
	}
	b.checkSeq++
	if b.Check == nil && b.CheckErr == "" && !b.CheckingDuplicate {
		return
	}
	b.Check, b.CheckErr, b.CheckingDuplicate = nil, "", false
	s.markDirty(DirtyCloudLibrary)
}

func (s *Store) CheckCloudUpload(req domain.CloudUploadCheckRequest) {
	b, c, ctx := s.Cloud, s.client, s.ctx
	if b == nil || c == nil || req.AccountID != b.AccountID || !s.CloudAccountEligible(req.AccountID) {
		return
	}
	b.checkSeq++
	seq := b.checkSeq
	b.Check, b.CheckErr, b.CheckingDuplicate = nil, "", true
	s.markDirty(DirtyCloudLibrary)
	go func() {
		res, err := c.CheckCloudLibraryUpload(ctx, req)
		s.postIf(ctx, func() {
			if b != s.Cloud || seq != b.checkSeq {
				return
			}
			b.CheckingDuplicate = false
			if err != nil {
				b.CheckErr = Reason(err)
			} else {
				b.Check = &res
			}
			s.markDirty(DirtyCloudLibrary)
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
	b.TracksErr = ""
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
	if b == nil || c == nil || b.Pending["submit"] || req.AccountID != b.AccountID || !s.CloudAccountEligible(req.AccountID) || req.URL == "" {
		return
	}
	req.Quality = cmp.Or(req.Quality, domain.CloudQualityStrictAAC)
	req.LocalCopy = cmp.Or(req.LocalCopy, domain.CloudLocalCopyTempOnly)
	if b.PreviewURL != req.URL {
		b.UploadEligible = false
	}
	b.previewSeq++
	seq := b.previewSeq
	b.Preview, b.PreviewErr, b.Checking = nil, "", true
	b.PreviewURL, b.PreviewQuality, b.PreviewLocalCopy = req.URL, req.Quality, req.LocalCopy
	b.ActionErr = ""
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
				if p.SourceAccountID == "" {
					b.UploadEligible = false
				} else if p.Summary.Upload > 0 || p.Summary.ReuseExisting > 0 {
					b.UploadEligible = true
				}
			}
			s.markDirty(DirtyCloudLibrary)
		})
	}()
}

func (b *CloudLibrary) CanTransfer(url string) bool {
	p := b.Preview
	if b.Checking || b.PreviewErr != "" || p == nil || p.AccountID != b.AccountID || b.PreviewURL != url {
		return false
	}
	if p.Summary.CatalogAdd+p.Summary.Upload == 0 {
		return false
	}
	// Backend StartTransfer requires an active source account for the source
	// storefront even when all actionable tracks are target-catalog additions.
	return p.SourceAccountID != ""
}

// CanTransferRequest reports whether the current completed preview matches req
// across target account, URL, quality, and local copy mode.
func (b *CloudLibrary) CanTransferRequest(req domain.CloudTransferRequest) bool {
	if !b.CanTransfer(req.URL) || req.AccountID != b.AccountID {
		return false
	}
	q, lc := cmp.Or(req.Quality, domain.CloudQualityStrictAAC), cmp.Or(req.LocalCopy, domain.CloudLocalCopyTempOnly)
	if b.PreviewQuality != "" && b.PreviewQuality != q {
		return false
	}
	if b.PreviewLocalCopy != "" && b.PreviewLocalCopy != lc {
		return false
	}
	if p := b.Preview; p != nil {
		if p.Quality != "" && p.Quality != q {
			return false
		}
		if p.LocalCopy != "" && p.LocalCopy != lc {
			return false
		}
	}
	return true
}

// ShowUploadOptions keeps quality/local-copy controls mounted whenever the
// transfer involves upload-eligible or already-uploaded restricted tracks,
// including during option re-checks or errors, so users can always switch back.
func (b *CloudLibrary) ShowUploadOptions(url string) bool {
	if b == nil || b.PreviewURL != url {
		return false
	}
	if p := b.Preview; p != nil && b.PreviewErr == "" {
		if p.SourceAccountID == "" {
			return false
		}
		if p.Summary.Upload > 0 || p.Summary.ReuseExisting > 0 {
			return true
		}
		return b.UploadEligible && (b.PreviewQuality != domain.CloudQualityStrictAAC || b.PreviewLocalCopy != domain.CloudLocalCopyTempOnly)
	}
	return b.UploadEligible
}

func (s *Store) cloudAction(key string, call func(context.Context, *client.Client, string) (domain.CloudJobSummary, error), trackOp bool, done func()) {
	b, c, ctx := s.Cloud, s.client, s.ctx
	if b == nil || c == nil || b.Pending[key] {
		return
	}
	if !s.AccountsConfirmed() {
		s.WatchAccounts()
		return
	}
	if !s.CloudAccountEligible(b.AccountID) {
		return
	}
	b.Pending[key] = true
	b.ActionErr = ""
	s.markDirty(DirtyCloudLibrary)
	go func() {
		job, err := call(ctx, c, b.AccountID)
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
			if trackOp {
				s.LoadCloudTracks()
			} else {
				if job.ID != "" {
					if s.CloudActivity.seenActive == nil {
						s.CloudActivity.seenActive = make(map[string]domain.CloudJobSummary)
					}
					s.CloudActivity.seenActive[job.ID] = job
				}
				s.LoadCloudActivity()
			}
			if done != nil {
				done()
			}
		})
	}()
}

func (s *Store) UploadCloudFile(name string, data []byte, opts client.CloudLibraryFileOptions, done func()) {
	s.cloudAction("submit", func(ctx context.Context, c *client.Client, id string) (domain.CloudJobSummary, error) {
		j, err := c.WithTimeout(10*time.Minute).UploadCloudLibraryFileWith(ctx, id, name, bytes.NewReader(data), opts)
		return j.JobSummary, err
	}, false, done)
}

func (s *Store) UploadCloudFileReader(name string, open func() (io.ReadCloser, error), opts client.CloudLibraryFileOptions, done func()) {
	s.cloudAction("submit", func(ctx context.Context, c *client.Client, id string) (domain.CloudJobSummary, error) {
		rc, err := open()
		if err != nil {
			return domain.CloudJobSummary{}, err
		}
		defer rc.Close()
		j, err := c.WithTimeout(10*time.Minute).UploadCloudLibraryFileWith(ctx, id, name, rc, opts)
		return j.JobSummary, err
	}, false, done)
}

func (s *Store) UploadCloudBatch(files []client.CloudLibraryBatchFile, opts client.CloudLibraryBatchOptions, done func()) {
	s.cloudAction("submit", func(ctx context.Context, c *client.Client, id string) (domain.CloudJobSummary, error) {
		j, err := c.WithTimeout(30*time.Minute).UploadCloudLibraryBatch(ctx, id, files, opts)
		return j.JobSummary, err
	}, false, done)
}

func (s *Store) UploadCloudRecord(ref domain.ResourceRef, duplicate bool, done func()) {
	if !ref.Valid() || ref.Kind == domain.ResourceMusicVideo {
		return
	}
	s.cloudAction("submit", func(ctx context.Context, c *client.Client, id string) (domain.CloudJobSummary, error) {
		j, err := c.CreateCloudLibraryUpload(ctx, domain.CloudUploadRequest{
			AccountID: id, AllowDuplicate: duplicate,
			Library: &domain.CloudLibraryUploadSource{Kind: ref.Kind.Plural(), ID: ref.ID},
		})
		return j.JobSummary, err
	}, false, done)
}

func (s *Store) StartCloudTransfer(req domain.CloudTransferRequest, done func()) {
	if s.Cloud == nil || s.Cloud.Pending["submit"] || !s.Cloud.CanTransferRequest(req) {
		return
	}
	s.cloudAction("submit", func(ctx context.Context, c *client.Client, _ string) (domain.CloudJobSummary, error) {
		j, err := c.WithTimeout(3*time.Minute).CreateCloudLibraryTransfer(ctx, req)
		return j.JobSummary, err
	}, false, done)
}

func (s *Store) EditCloudTrack(edit domain.CloudTrackEdit, done func()) {
	s.cloudAction("track", func(ctx context.Context, c *client.Client, id string) (domain.CloudJobSummary, error) {
		_, err := c.EditCloudLibraryTracks(ctx, domain.CloudEditTracksRequest{AccountID: id, Edits: []domain.CloudTrackEdit{edit}})
		return domain.CloudJobSummary{}, err
	}, true, done)
}

func (s *Store) DeleteCloudTracks(tracks []uint32, done func()) {
	s.cloudAction("track", func(ctx context.Context, c *client.Client, id string) (domain.CloudJobSummary, error) {
		_, err := c.DeleteCloudLibraryTracks(ctx, domain.CloudDeleteTracksRequest{AccountID: id, CloudIDs: tracks, Mode: "everywhere"})
		return domain.CloudJobSummary{}, err
	}, true, done)
}
