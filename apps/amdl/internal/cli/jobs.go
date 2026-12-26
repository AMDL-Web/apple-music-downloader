package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"amdl/apps/amdl/internal/jobview"
	"amdl/internal/capability"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
	"amdl/internal/progress"
)

var (
	summary     = jobview.Summary
	pendingPoll = jobview.DefaultPendingPoll
)

func jobsGetCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	view := fs.String("view", "summary", "summary (the job, its album progress and short tracks) or full (the API's DownloadDetail)")
	return func(e *env, args []string) error {
		if len(args) != 1 {
			return usageErr("usage: amdl jobs get <job_id>")
		}
		if *view != "summary" && *view != "full" {
			return usageErr("--view must be summary or full")
		}
		d, err := e.c.Download(e.ctx, args[0])
		if err != nil {
			return err
		}
		if *view == "full" {
			return e.out.result(d)
		}
		return e.out.result(summary(d))
	}
}

// jobsDelete deletes a job as the desktop app and the console do: with
// record=true, a record's run deletes its record.
func jobsDelete(e *env, args []string) error {
	if len(args) != 1 {
		return usageErr("usage: amdl jobs delete <job_id>")
	}
	req, err := capability.Lookup("deleteDownload").Build(map[string]any{"job_id": args[0], "record": true})
	if err != nil {
		return err
	}
	return e.send(req, nil)
}

func downloadCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	codecs := fs.String("codec", "", "codec order for this download, such as alac,aac (download.quality_priority)")
	var fallback *bool
	fs.BoolFunc("codec-fallback", "fall back to the next codec when one is unavailable (download.codec_alternative)", func(s string) error {
		b, err := strconv.ParseBool(s)
		if err != nil {
			return err
		}
		fallback = &b
		return nil
	})
	sampleRate := fs.Int("max-sample-rate", 0, "highest ALAC sample rate in Hz (download.alac_max_sample_rate)")
	bitDepth := fs.Int("max-bit-depth", 0, "highest ALAC bit depth (download.alac_max_bit_depth)")
	videoQuality := fs.String("video-quality", "", "maximum music video resolution: 2160p, 1080p, 720p, 480p or sd (download.music_video_quality)")
	include := fs.String("include", "", "an artist link's releases: all (default), albums, singles, live, compilations, appears_on, music_videos or raw")
	wait := fs.Bool("wait", false, "wait until every job finishes and print them")
	watch := fs.Bool("watch", false, "stream the jobs' events as NDJSON until they finish")
	timeout := fs.Duration("timeout", 2*time.Hour, "how long --wait or --watch waits for all the jobs together, as a duration such as 90s, 20m or 2h (default 2h); 0 only looks once")
	interval := fs.Duration("progress-interval", 2*time.Second, "with --watch, the least time between two item_progress lines of one track; 0 prints all")
	return func(e *env, args []string) error {
		urls, err := readURLs(e, args)
		if err != nil {
			return err
		}
		if !domain.ValidArtistInclude(*include) {
			return usageErr("--include must be all, albums, singles, live, compilations, appears_on, music_videos or raw")
		}
		overrides := map[string]any{}
		if *codecs != "" {
			overrides["quality_priority"] = splitList(*codecs)
		}
		if fallback != nil {
			overrides["codec_alternative"] = *fallback
		}
		if *sampleRate > 0 {
			overrides["alac_max_sample_rate"] = *sampleRate
		}
		if *bitDepth > 0 {
			overrides["alac_max_bit_depth"] = *bitDepth
		}
		if *videoQuality != "" {
			overrides["music_video_quality"] = *videoQuality
		}
		body := map[string]any{"urls": urls}
		if len(overrides) > 0 {
			body["overrides"] = overrides
		}
		if *include != "" {
			body["include"] = *include
		}
		req := capability.Request{Method: http.MethodPost, Path: "/api/v1/downloads", Body: body}
		if e.dry {
			return e.send(req, nil)
		}
		raw, err := e.c.Call(e.ctx, req.Method, req.Path, nil, body)
		var batch domain.BatchSubmitResponse
		if err != nil {
			var api *client.APIError
			if !errors.As(err, &api) || api.Code != "no_urls_accepted" || json.Unmarshal(api.Details, &batch) != nil || !batch.AllDuplicates() {
				return err
			}
			// Every link is already downloading: the request's goal holds.
			raw = api.Details
		} else if err := json.Unmarshal(raw, &batch); err != nil {
			return err
		}
		hint := alreadyHaveHint(batch, *codecs)
		if hint != "" {
			e.note("%s", hint)
			if raw, err = withHint(raw, hint); err != nil {
				return err
			}
		}
		ids := jobIDs(batch)
		if e.running != nil && !*wait && !*watch {
			// The backend lives only as long as this command.
			e.note("waiting: the embedded backend stops when amdl exits")
			*wait = true
		}
		if !*wait && !*watch {
			return e.out.result(raw)
		}
		e.note("%d accepted, %d rejected", batch.Accepted, batch.Rejected)
		trackable, untracked := splitPending(batch)
		if len(untracked) > 0 {
			e.note("not waiting for %d link(s) read into records first, with no job yet (amdl library pending list): %s",
				len(untracked), strings.Join(untracked, " "))
			if e.running != nil {
				e.note("the embedded backend reads them on its next start")
			}
		}
		if len(ids) == 0 && len(trackable) == 0 {
			// No link has a job or trackable pending add to follow: print the submit answer.
			return e.out.result(raw)
		}
		deadline := time.Now().Add(*timeout)
		var pendingFailed []string
		var pendingTimedOut []pendingTimeoutItem
		seenTimedOut := map[int64]bool{}
		var firstFailedPendingID int64
		var resolvedCompleted bool
		var unexpectedPendingErr error
		outcomeByPendingID := map[int64]jobview.PendingOutcome{}
		if len(trackable) > 0 {
			tracks := make([]jobview.PendingTrack, len(trackable))
			for i, p := range trackable {
				e.note("resolving %s (pending #%d)...", p.URL, p.PendingID)
				tracks[i] = jobview.PendingTrack{URL: p.URL, PendingID: p.PendingID}
			}
			outcomes, perr := jobview.WaitPendingBatch(e.ctx, e.c, tracks, *timeout, pendingPoll)
			if perr != nil {
				return perr
			}
			for i, outcome := range outcomes {
				p := trackable[i]
				outcomeByPendingID[p.PendingID] = outcome
				switch {
				case outcome.TimedOut:
					ids = append(ids, outcome.JobIDs...)
					if !seenTimedOut[p.PendingID] {
						seenTimedOut[p.PendingID] = true
						statusWord := outcome.Status
						if statusWord == "" {
							statusWord = domain.PendingStatusResolving
						}
						pendingTimedOut = append(pendingTimedOut, pendingTimeoutItem{
							pendingID: p.PendingID,
							status:    statusWord,
						})
					}
				case outcome.Failed:
					if firstFailedPendingID == 0 {
						firstFailedPendingID = p.PendingID
					}
					pendingFailed = append(pendingFailed, fmt.Sprintf("pending #%d (%s): %s", p.PendingID, p.URL, outcome.Error))
				case outcome.Removed:
					pendingFailed = append(pendingFailed, fmt.Sprintf("pending #%d (%s): %s", p.PendingID, p.URL, outcome.Error))
				case outcome.Status == domain.PendingStatusJobCreated && len(outcome.JobIDs) > 0:
					ids = append(ids, outcome.JobIDs...)
				case outcome.Status == domain.PendingStatusCompleted:
					resolvedCompleted = true
					for j := range batch.Results {
						if batch.Results[j].PendingID == p.PendingID {
							batch.Results[j].Resource = outcome.Resource
							if outcome.AlreadyDownloaded {
								batch.Results[j].Status = domain.SubmitAlreadyDownloaded
							} else {
								batch.Results[j].Status = domain.SubmitAccepted
							}
						}
					}
				default:
					if unexpectedPendingErr == nil {
						unexpectedPendingErr = &cliError{
							Code:    "internal_error",
							exit:    exitInternal,
							Message: fmt.Sprintf("pending add #%d ended in unexpected state %q", p.PendingID, outcome.Status),
							Hint:    fmt.Sprintf("amdl library pending get %d", p.PendingID),
						}
					}
				}
			}
		}
		ids = dedupIDs(ids)
		if len(pendingTimedOut) > 0 {
			_ = e.out.result(buildPendingTimeoutResponse(batch, hint, ids, outcomeByPendingID))
			msgs := make([]string, 0, len(pendingTimedOut))
			for _, item := range pendingTimedOut {
				msgs = append(msgs, fmt.Sprintf("pending add #%d is still %s", item.pendingID, item.status))
			}
			timeoutHint := fmt.Sprintf("amdl library pending get %d", pendingTimedOut[0].pendingID)
			if len(ids) > 0 {
				timeoutHint += "; amdl jobs wait " + ids[0]
			}
			return &cliError{
				Code:    "wait_timeout",
				exit:    exitWaitTimeout,
				Message: strings.Join(msgs, "; "),
				Hint:    timeoutHint,
			}
		}
		if unexpectedPendingErr != nil {
			return unexpectedPendingErr
		}
		if len(ids) == 0 {
			if len(pendingFailed) > 0 {
				hint := "amdl library pending list"
				if firstFailedPendingID > 0 {
					hint = fmt.Sprintf("amdl library pending retry %d", firstFailedPendingID)
				}
				return &cliError{Code: "job_failed", exit: exitJobFailed,
					Message: strings.Join(pendingFailed, "; "), Hint: hint}
			}
			if resolvedCompleted {
				return e.out.result(batch)
			}
			return &cliError{
				Code:    "internal_error",
				exit:    exitInternal,
				Message: "pending add resolved with no jobs or completed outcome",
				Hint:    "amdl library pending list",
			}
		}
		rem := time.Duration(0)
		if *timeout > 0 {
			rem = max(0, time.Until(deadline))
		}
		ctx, cancel := context.WithTimeout(e.ctx, rem)
		defer cancel()
		var finals []map[string]any
		var failed []client.DownloadDetail
		for i, id := range ids {
			d, err := e.follow(ctx, id, *watch, watchOpts{interval: *interval, stopAtTerminal: !*watch})
			if err != nil {
				return e.waitErr(err, id, d, finals, ids[i+1:])
			}
			s := summary(d)
			if *watch {
				if err := e.out.line(map[string]any{"type": "job_snapshot", "job": s}); err != nil {
					return err
				}
			} else {
				finals = append(finals, s)
			}
			if d.Job.Status != domain.JobCompleted {
				failed = append(failed, d)
			}
		}
		if !*watch {
			if len(finals) == 1 {
				if err := e.out.result(finals[0]); err != nil {
					return err
				}
			} else if err := e.out.result(finals); err != nil {
				return err
			}
		}
		if len(failed) > 0 || len(pendingFailed) > 0 {
			hint := "amdl jobs list --status failed,cancelled"
			if len(failed) == 1 && len(pendingFailed) == 0 {
				_, hint = e.endedHint(failed[0])
			} else if len(failed) == 0 && firstFailedPendingID > 0 {
				hint = fmt.Sprintf("amdl library pending retry %d", firstFailedPendingID)
			}
			msg := fmt.Sprintf("%d of %d jobs did not complete", len(failed), len(ids))
			if len(pendingFailed) > 0 {
				if len(failed) == 0 {
					msg = strings.Join(pendingFailed, "; ")
				} else {
					msg += "; " + strings.Join(pendingFailed, "; ")
				}
			}
			return &cliError{Code: "job_failed", exit: exitJobFailed, Message: msg, Hint: hint}
		}
		return nil
	}
}

// recordArgs are the kind and id arguments of the library commands for the
// record a link or job belongs to, such as "albums 1463409338".
func recordArgs(kind domain.ResourceKind, id string) string {
	return string(kind) + "s " + id
}

// alreadyHaveHint says how to get another quality when --codec was given and
// a link answered already_downloaded: download ignores the codec then, and
// library download adds it as a second file. "" when nothing applies.
func alreadyHaveHint(b domain.BatchSubmitResponse, codecs string) string {
	order := splitList(codecs)
	if len(order) == 0 {
		return ""
	}
	var cmds []string
	for _, r := range b.Results {
		if r.Status == domain.SubmitAlreadyDownloaded && r.Resource != nil {
			cmds = append(cmds, fmt.Sprintf("amdl library download %s --codec %s", recordArgs(r.Resource.Kind, r.Resource.ID), order[0]))
		}
	}
	if len(cmds) == 0 {
		return ""
	}
	return "already downloaded, so --codec changed nothing; to add that quality as another file: " + strings.Join(cmds, "; ")
}

// withHint adds a top-level hint to a JSON object.
func withHint(raw json.RawMessage, hint string) (json.RawMessage, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	obj["hint"] = hint
	return json.Marshal(obj)
}

// endedHint says what to do about a job that ended without completing: why
// in a few words (or "") and the command to run next. A run its record's
// pause cancelled is continued by resuming the record, a retry would not
// help a link the catalog does not have, and any other job is retried.
func (e *env) endedHint(d client.DownloadDetail) (why, hint string) {
	j := d.Job
	retry := "amdl jobs retry " + j.ID
	switch {
	case j.Status == domain.JobCancelled && j.Error == "paused" && j.ResourceID != "":
		return " (its record is paused)", "amdl library resume " + recordArgs(j.ResourceKind, j.ResourceID)
	case notInStorefront(j.Error) && j.ResourceID != "":
		return " (the catalog does not have it)", "the link is not in this account's storefront, so a retry fails again: check the link's storefront with amdl lookup " +
			j.Input + ", or drop the record with amdl library delete " + recordArgs(j.ResourceKind, j.ResourceID)
	}
	return "", retry
}

// notInStorefront reports whether a job's error says the catalog has no such
// resource: the run's own error text ("Apple Music has no album 1 in
// storefront cn (404)"), or the reason a claimed run of a record already
// marked that way gives.
func notInStorefront(msg string) bool {
	return msg == string(domain.CatalogNotInStorefront) || msg == string(domain.CatalogGone) ||
		strings.Contains(msg, "has no ") && strings.Contains(msg, "in storefront")
}

// readURLs takes the links from the arguments, or one or more per line from
// stdin when the only argument is "-".
func readURLs(e *env, args []string) ([]string, error) {
	if len(args) == 1 && args[0] == "-" {
		var urls []string
		sc := bufio.NewScanner(e.Stdin)
		for sc.Scan() {
			urls = append(urls, strings.Fields(sc.Text())...)
		}
		if err := sc.Err(); err != nil {
			return nil, err
		}
		args = urls
	}
	if len(args) == 0 {
		return nil, usageErr("no link given; usage: amdl download <url>... (or - to read them from stdin)")
	}
	return args, nil
}

// splitPending separates trackable pending results (carrying pending_id) from
// legacy untrackable ones (pending_id == 0).
func splitPending(b domain.BatchSubmitResponse) (trackable []domain.SubmitResult, untracked []string) {
	for _, r := range b.Results {
		if r.Status != domain.SubmitPending {
			continue
		}
		if r.PendingID > 0 {
			trackable = append(trackable, r)
		} else {
			untracked = append(untracked, r.URL)
		}
	}
	return trackable, untracked
}

type pendingTimeoutItem struct {
	pendingID int64
	status    domain.PendingStatus
}

type pendingTimeoutResult struct {
	domain.SubmitResult
	JobID         string               `json:"job_id,omitempty"`
	JobIDs        []string             `json:"job_ids,omitempty"`
	PendingStatus domain.PendingStatus `json:"pending_status,omitempty"`
}

type pendingTimeoutResponse struct {
	Accepted int                    `json:"accepted"`
	Rejected int                    `json:"rejected"`
	Hint     string                 `json:"hint,omitempty"`
	JobIDs   []string               `json:"job_ids,omitempty"`
	Results  []pendingTimeoutResult `json:"results"`
}

func buildPendingTimeoutResponse(
	batch domain.BatchSubmitResponse,
	hint string,
	ids []string,
	outcomes map[int64]jobview.PendingOutcome,
) pendingTimeoutResponse {
	out := pendingTimeoutResponse{
		Accepted: batch.Accepted,
		Rejected: batch.Rejected,
		Hint:     hint,
		JobIDs:   ids,
		Results:  make([]pendingTimeoutResult, 0, len(batch.Results)),
	}
	for _, r := range batch.Results {
		item := pendingTimeoutResult{SubmitResult: r}
		switch {
		case r.Job != nil:
			item.JobID = r.Job.ID
		case r.ExistingJobID != "":
			item.JobID = r.ExistingJobID
		}
		if r.PendingID > 0 {
			if o, ok := outcomes[r.PendingID]; ok {
				if o.Resource != nil {
					item.Resource = o.Resource
				}
				if len(o.JobIDs) > 0 {
					item.JobID, item.JobIDs = o.JobIDs[0], o.JobIDs
				}
				switch {
				case o.TimedOut:
					item.Status = domain.SubmitPending
					if o.Status != "" {
						item.PendingStatus = o.Status
					} else {
						item.PendingStatus = domain.PendingStatusResolving
					}
				case o.Status == domain.PendingStatusJobCreated && len(o.JobIDs) > 0:
					item.Status = domain.SubmitAccepted
				case o.Status == domain.PendingStatusCompleted:
					if o.AlreadyDownloaded {
						item.Status = domain.SubmitAlreadyDownloaded
					} else {
						item.Status = domain.SubmitAccepted
					}
				case o.Failed:
					item.Status = domain.SubmitServerError
					item.Error = &domain.SubmitError{Code: "pending_failed", Message: o.Error}
				case o.Removed:
					item.Status = domain.SubmitStatus("removed")
					item.Error = &domain.SubmitError{Code: "pending_removed", Message: o.Error}
				}
			}
		}
		out.Results = append(out.Results, item)
	}
	return out
}

func dedupIDs(in []string) []string {
	if len(in) <= 1 {
		return in
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, id := range in {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// jobIDs are the jobs a submission created or found already running, in
// submission order.
func jobIDs(b domain.BatchSubmitResponse) []string {
	var ids []string
	for _, r := range b.Results {
		switch {
		case r.Job != nil:
			ids = append(ids, r.Job.ID)
		case r.ExistingJobID != "":
			ids = append(ids, r.ExistingJobID)
		}
	}
	return ids
}

type watchOpts struct {
	types    map[string]bool
	interval time.Duration
	// stopAtTerminal returns once the job is finished instead of waiting for
	// its post-download hooks.
	stopAtTerminal bool
	// progressTick overrides the 2s stall-refresh redraw interval on TTY stderr.
	progressTick time.Duration
}

const defaultProgressTick = 2 * time.Second

// follow follows one job until it is finished and returns its final detail. It
// prints the job's events as NDJSON when lines is set, and a progress line on a
// terminal's stderr otherwise. A job that is finished when ctx ends is not a
// timeout, and a ctx that is over from the start makes follow a single look at
// the job. On a timeout it returns the job's fresh detail with the error.
func (e *env) follow(ctx context.Context, id string, lines bool, o watchOpts) (client.DownloadDetail, error) {
	var mu sync.Mutex
	var d client.DownloadDetail
	var hasDetail bool
	items := map[string]int{}
	lastProgress := map[string]time.Time{}
	var rate progress.Rate
	var lineErr error

	drawTTY := e.ErrTTY && !lines && !e.quiet
	var stopTick context.CancelFunc
	var tickDone chan struct{}
	if drawTTY {
		every := o.progressTick
		if every <= 0 {
			every = defaultProgressTick
		}
		var tickCtx context.Context
		tickCtx, stopTick = context.WithCancel(ctx)
		tickDone = make(chan struct{})
		go func() {
			defer close(tickDone)
			ticker := time.NewTicker(every)
			defer ticker.Stop()
			for {
				select {
				case <-tickCtx.Done():
					return
				case now := <-ticker.C:
					mu.Lock()
					if hasDetail {
						e.renderProgressLine(d, &rate, now)
					}
					mu.Unlock()
				}
			}
		}()
	}

	h := client.JobHandlers{
		StopAtTerminal: o.stopAtTerminal,
		Detail: func(dd client.DownloadDetail) {
			mu.Lock()
			d = dd
			hasDetail = true
			items = jobview.Index(d)
			if drawTTY {
				now := time.Now()
				rate.AddWork(now, progress.JobWork(d.Job, d.Items))
				e.renderProgressLine(d, &rate, now)
			}
			mu.Unlock()
		},
		Event: func(ev domain.Event) {
			mu.Lock()
			jobview.Apply(&d, items, ev)
			hasDetail = true
			if lines {
				if len(o.types) > 0 && !o.types[string(ev.Type)] {
					mu.Unlock()
					return
				}
				if ev.Type == domain.EventItemProgress && o.interval > 0 {
					if time.Since(lastProgress[ev.ItemID]) < o.interval {
						mu.Unlock()
						return
					}
					lastProgress[ev.ItemID] = time.Now()
				}
				err := e.out.line(ev)
				if err != nil && lineErr == nil {
					lineErr = err
				}
				mu.Unlock()
				return
			}
			if drawTTY {
				now := time.Now()
				rate.AddWork(now, progress.JobWork(d.Job, d.Items))
				e.renderProgressLine(d, &rate, now)
			}
			mu.Unlock()
		},
	}
	err := e.c.FollowJob(ctx, id, h)
	if stopTick != nil {
		stopTick()
		<-tickDone
	}
	if drawTTY {
		fmt.Fprint(e.Stderr, "\r\x1b[K")
	}
	if lineErr != nil {
		return d, lineErr
	}
	if errors.Is(err, context.DeadlineExceeded) && e.ctx.Err() == nil {
		if fresh, ferr := e.c.Download(e.ctx, id); ferr == nil {
			d = fresh
			if client.Terminal(d.Job.Status) {
				err = nil
				if d.HooksRunning() && !o.stopAtTerminal {
					e.note("post-download hooks are still running")
				}
			}
		}
	}
	if err == nil && !client.Terminal(d.Job.Status) {
		d, err = e.c.Download(e.ctx, id)
	}
	return d, err
}

// renderProgressLine redraws one line on a terminal's stderr: title, tracks
// done, percent and time left evaluated at now. Caller holds mu.
func (e *env) renderProgressLine(d client.DownloadDetail, rate *progress.Rate, now time.Time) {
	if !e.ErrTTY || e.quiet {
		return
	}
	a := progress.AlbumProgress(d.Job.Status, d.Items)
	title := d.Job.Title
	if title == "" {
		title = d.Job.ID
	}
	left := format.Remaining(rate.RemainingAt(now))
	line := fmt.Sprintf("%s  %d/%d  %d%%", title, a.OnDisk, a.Total, a.Percent)
	if left != "" {
		line += "  " + left
	}
	fmt.Fprintf(e.Stderr, "\r\x1b[K%s", line)
}

// waitErr turns the end of a wait that did not see the job finish into the
// right error, printing what is known so far first: d is the job's latest
// detail, done holds the jobs of the same command that finished before it, and
// rest holds any remaining job IDs that were not yet waited on.
func (e *env) waitErr(err error, id string, d client.DownloadDetail, done []map[string]any, rest []string) error {
	switch {
	case errors.Is(err, client.ErrJobGone):
		return &cliError{Code: "job_not_found", exit: exitNotFound, Message: "job " + id + " no longer exists"}
	case errors.Is(err, context.DeadlineExceeded) && e.ctx.Err() == nil:
		if len(done) == 0 && len(rest) == 0 {
			if d.Job.ID != "" {
				_ = e.out.result(summary(d)) // the error below is the outcome either way
			}
			return &cliError{Code: "wait_timeout", exit: exitWaitTimeout,
				Message: "job " + id + " is still running", Hint: "amdl jobs wait " + id}
		}
		out := make([]map[string]any, 0, len(done)+1+len(rest))
		out = append(out, done...)
		if d.Job.ID != "" {
			out = append(out, summary(d))
		} else {
			out = append(out, map[string]any{"id": id})
		}
		var unwaited []string
		if len(rest) > 0 {
			snapCtx, snapCancel := context.WithTimeout(e.ctx, 2*time.Second)
			defer snapCancel()
			for _, remID := range rest {
				if e.c != nil {
					if rd, rerr := e.c.Download(snapCtx, remID); rerr == nil && rd.Job.ID != "" {
						out = append(out, summary(rd))
						if !client.Terminal(rd.Job.Status) {
							unwaited = append(unwaited, remID)
						}
						continue
					}
				}
				out = append(out, map[string]any{"id": remID})
				unwaited = append(unwaited, remID)
			}
		}
		_ = e.out.result(out) // the error below is the outcome either way
		msg := "job " + id + " is still running"
		hint := "amdl jobs wait " + id
		if len(unwaited) > 0 {
			msg += "; remaining jobs: " + strings.Join(unwaited, ", ")
			for _, remID := range unwaited {
				hint += "; amdl jobs wait " + remID
			}
		}
		return &cliError{Code: "wait_timeout", exit: exitWaitTimeout, Message: msg, Hint: hint}
	}
	return err
}

func jobsWaitCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	timeout := fs.Duration("timeout", 2*time.Hour, "how long to wait, as a duration such as 90s, 20m or 2h (default 2h); 0 only looks once")
	return func(e *env, args []string) error {
		if len(args) != 1 {
			return usageErr("usage: amdl jobs wait <job_id>")
		}
		ctx, cancel := context.WithTimeout(e.ctx, *timeout)
		defer cancel()
		d, err := e.follow(ctx, args[0], false, watchOpts{stopAtTerminal: true})
		if err != nil {
			return e.waitErr(err, args[0], d, nil, nil)
		}
		if err := e.out.result(summary(d)); err != nil {
			return err
		}
		if d.Job.Status != domain.JobCompleted {
			why, hint := e.endedHint(d)
			return &cliError{Code: "job_failed", exit: exitJobFailed,
				Message: fmt.Sprintf("job %s ended %s%s", d.Job.ID, d.Job.Status, why), Hint: hint}
		}
		return nil
	}
}

func jobsWatchCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	types := fs.String("types", "", "comma-separated event types to print, such as item_completed,item_failed (default all)")
	interval := fs.Duration("progress-interval", 2*time.Second, "least time between two item_progress lines of one track; 0 prints all")
	timeout := fs.Duration("timeout", 0, "stop watching after this long, as a duration such as 90s, 20m or 2h (default 0: no limit)")
	return func(e *env, args []string) error {
		o := watchOpts{interval: *interval}
		if *types != "" {
			o.types = map[string]bool{}
			for _, t := range splitList(*types) {
				o.types[t] = true
			}
		}
		switch len(args) {
		case 0:
			return e.watchFeed(o, *timeout)
		case 1:
		default:
			return usageErr("usage: amdl jobs watch [<job_id>]")
		}
		ctx := e.ctx
		if *timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(e.ctx, *timeout)
			defer cancel()
		}
		d, err := e.follow(ctx, args[0], true, o)
		if err != nil {
			return e.waitErr(err, args[0], d, nil, nil)
		}
		return e.out.line(map[string]any{"type": "job_snapshot", "job": summary(d)})
	}
}

// watchFeed prints the overview feed's messages until interrupted, or for
// timeout when it is positive; running out of time is a normal end.
func (e *env) watchFeed(o watchOpts, timeout time.Duration) error {
	var lineErr error
	ctx, cancel := withOptionalTimeout(e.ctx, timeout)
	defer cancel()
	e.c.FollowFeed(ctx, client.FeedHandlers{
		Message: func(m domain.DownloadFeedMessage) {
			if len(o.types) > 0 && !o.types[m.Type] {
				return
			}
			if err := e.out.line(m); err != nil {
				lineErr = err
				cancel()
			}
		},
		State: func(s client.ConnState) {
			switch s.Phase {
			case client.Live:
				e.note("live")
			case client.Offline:
				e.note("offline (%v); retrying at %s", s.Err, format.Seconds(s.RetryAt))
			}
		},
	})
	if lineErr != nil {
		return lineErr
	}
	return e.ctx.Err()
}

// withOptionalTimeout bounds ctx by timeout when it is positive.
func withOptionalTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
}

func logsTailCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	op := capability.Lookup("streamLogs")
	values := specFlags(fs, op, nil)
	timeout := fs.Duration("timeout", 0, "stop after this long, as a duration such as 90s, 20m or 2h (default 0: no limit)")
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl logs tail [--job-id id] [--level error]")
		}
		req, err := op.Build(values)
		if err != nil {
			return usageErr("%v", err)
		}
		path := req.Path
		if len(req.Query) > 0 {
			path += "?" + req.Query.Encode()
		}
		ctx, cancel := withOptionalTimeout(e.ctx, *timeout)
		defer cancel()
		var lineErr error
		_, err = e.c.Stream(ctx, path, "", func() { e.note("live") }, func(ev client.Event) {
			if lineErr == nil {
				lineErr = e.out.line(json.RawMessage(ev.Data))
			}
		})
		if lineErr != nil {
			return lineErr
		}
		if e.ctx.Err() == nil && ctx.Err() != nil {
			return nil // the --timeout ran out
		}
		return err
	}
}

func logsExportCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	op := capability.Lookup("exportLogs")
	values := specFlags(fs, op, nil)
	var outPath string
	fs.StringVar(&outPath, "output", "", "destination file path (default: suggested filename in current directory, or '-' for stdout)")
	fs.StringVar(&outPath, "o", "", "shorthand for --output")
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl logs export [-o path] [--format zip|jsonl|text] [--level ...] [--component ...] [--job-id ...]")
		}
		req, err := op.Build(values)
		if err != nil {
			return usageErr("%v", err)
		}
		data, filename, _, err := e.c.ExportLogs(e.ctx, req.Query)
		if err != nil {
			return err
		}
		if outPath == "-" {
			if len(e.out.fields) > 0 {
				return usageErr("--fields cannot be used when exporting raw logs to stdout (-o -)")
			}
			_, err = e.Stdout.Write(data)
			return err
		}
		dest := outPath
		if dest == "" {
			if filename != "" {
				dest = filepath.Base(filename)
			} else {
				formatName, _ := values["format"].(string)
				switch formatName {
				case "jsonl":
					dest = "amdl-logs.jsonl"
				case "text":
					dest = "amdl-logs.log"
				default:
					dest = "amdl-diagnostics.zip"
				}
			}
		}
		if dir := filepath.Dir(dest); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			return err
		}
		abs, _ := filepath.Abs(dest)
		if abs == "" {
			abs = dest
		}
		return e.out.result(map[string]any{
			"path":  abs,
			"bytes": len(data),
		})
	}
}
