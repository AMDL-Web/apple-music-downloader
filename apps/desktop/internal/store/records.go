package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// Records is what the store knows of amdl's records beyond what an answer
// carried: each record's newest mark, from the feed's resource_updated and
// from submits. The records decide what is downloaded; nothing here reads
// the disk.
type Records struct {
	marks map[domain.ResourceRef]domain.ResourceMark
	// releaseTracks caches known catalog release track counts learned from
	// album records so views whose item metadata only carries a user-saved
	// subset count (such as Apple Library) never misclassify partial albums.
	releaseTracks map[domain.ResourceRef]int
	// Marks known to predate a recovery snapshot; cleared as fresh SSE events
	// or authoritative queue reads arrive so stale marks never stick.
	staleMarks map[domain.ResourceRef]bool
	// gone holds the records removed since an answer named them, so a
	// cached answer's mark of one reads as none.
	gone map[domain.ResourceRef]bool
	// eventCursor tracks the highest feed EventID applied per record so
	// out-of-order resource_updated/resource_deleted messages cannot regress
	// record state or rebind deleted jobs.
	eventCursor map[domain.ResourceRef]int64
	// changeGen tracks a monotonic per-record revision bumped on every feed
	// or job event touching a resource (even when not cached in Queue and
	// even when rollup track counts are unchanged, e.g. adding a secondary
	// quality slot). globalGen bumps on full/recovery snapshots and resets.
	changeGen map[domain.ResourceRef]uint64
	globalGen uint64
}

// RecordChangeStamp identifies the latest backend change observed for one
// resource ref, combining DB epoch, global snapshot/reset generation, and
// per-record event generation so live observers (such as the redownload
// overwrite modal) detect any mutation even when rollup counts are unchanged
// or the record is not cached in Queue.
type RecordChangeStamp struct {
	DBEpoch uint64
	Global  uint64
	Record  uint64
}

func (r *Records) reset() {
	*r = Records{
		marks:         map[domain.ResourceRef]domain.ResourceMark{},
		releaseTracks: map[domain.ResourceRef]int{},
		staleMarks:    map[domain.ResourceRef]bool{},
		gone:          map[domain.ResourceRef]bool{},
		eventCursor:   map[domain.ResourceRef]int64{},
		changeGen:     map[domain.ResourceRef]uint64{},
	}
}

func (s *Store) bumpRecordChange(ref domain.ResourceRef) {
	if !ref.Valid() {
		return
	}
	if s.Records.changeGen == nil {
		s.Records.changeGen = map[domain.ResourceRef]uint64{}
	}
	s.Records.changeGen[ref]++
	s.markRecordDirty(ref)
}

func (s *Store) bumpAllRecordsChange() {
	s.Records.globalGen++
	s.markDirty(DirtyRecords)
}

// RecordChangeStamp returns the monotonic change stamp for ref.
func (s *Store) RecordChangeStamp(ref domain.ResourceRef) RecordChangeStamp {
	if !ref.Valid() {
		return RecordChangeStamp{DBEpoch: s.dbEpoch, Global: s.Records.globalGen}
	}
	return RecordChangeStamp{
		DBEpoch: s.dbEpoch,
		Global:  s.Records.globalGen,
		Record:  s.Records.changeGen[ref],
	}
}

func (s *Store) noteReleaseTrackCount(r *Record) {
	if r == nil || r.Ref.Kind != domain.ResourceAlbum || r.ReleaseTrackCount <= 0 {
		return
	}
	if s.Records.releaseTracks == nil {
		s.Records.releaseTracks = map[domain.ResourceRef]int{}
	}
	s.Records.releaseTracks[r.Ref] = r.ReleaseTrackCount
}

// ReleaseTrackCount returns the known full release track count for record
// (kind, id), or 0 when unknown.
func (s *Store) ReleaseTrackCount(kind domain.ResourceKind, id string) int {
	if kind != domain.ResourceAlbum || id == "" {
		return 0
	}
	ref := domain.ResourceRef{Kind: kind, ID: id}
	if n := s.Records.releaseTracks[ref]; n > 0 {
		return n
	}
	if r := s.Queue.Find(ref); r != nil && r.ReleaseTrackCount > 0 {
		return r.ReleaseTrackCount
	}
	return 0
}

// decodeFeedResource parses a resource_updated message's Resource into a
// typed Record. When FollowFeed captured Resource as json.RawMessage (or a
// caller supplied a typed record), no intermediate Marshal round-trip occurs.
func decodeFeedResource(m domain.DownloadFeedMessage) (Record, bool) {
	if m.ResourceKind == "" || m.ResourceID == "" || m.Resource == nil {
		return Record{}, false
	}
	switch v := m.Resource.(type) {
	case client.AlbumRecord:
		r := albumRecord(v)
		r.Ref.ID = m.ResourceID
		return r, true
	case *client.AlbumRecord:
		if v == nil {
			return Record{}, false
		}
		r := albumRecord(*v)
		r.Ref.ID = m.ResourceID
		return r, true
	case client.PlaylistRecord:
		r := playlistRecord(v)
		r.Ref.ID = m.ResourceID
		return r, true
	case *client.PlaylistRecord:
		if v == nil {
			return Record{}, false
		}
		r := playlistRecord(*v)
		r.Ref.ID = m.ResourceID
		return r, true
	case client.MusicVideoRecord:
		r := musicVideoRecord(v)
		r.Ref.ID = m.ResourceID
		return r, true
	case *client.MusicVideoRecord:
		if v == nil {
			return Record{}, false
		}
		r := musicVideoRecord(*v)
		r.Ref.ID = m.ResourceID
		return r, true
	}
	var raw []byte
	switch v := m.Resource.(type) {
	case json.RawMessage:
		raw = v
	case *json.RawMessage:
		if v == nil {
			return Record{}, false
		}
		raw = *v
	default:
		var err error
		raw, err = json.Marshal(m.Resource)
		if err != nil {
			return Record{}, false
		}
	}
	var r Record
	var err error
	switch m.ResourceKind {
	case domain.ResourceAlbum:
		var a client.AlbumRecord
		err = json.Unmarshal(raw, &a)
		r = albumRecord(a)
	case domain.ResourcePlaylist:
		var p client.PlaylistRecord
		err = json.Unmarshal(raw, &p)
		r = playlistRecord(p)
	case domain.ResourceMusicVideo:
		var mv client.MusicVideoRecord
		err = json.Unmarshal(raw, &mv)
		r = musicVideoRecord(mv)
	default:
		return Record{}, false
	}
	if err != nil {
		// A record the store cannot read keeps its last mark.
		return Record{}, false
	}
	r.Ref.ID = m.ResourceID
	return r, true
}

// applyDecodedResource keeps a resource_updated message's decoded record as its
// newest mark, reads the open album again when its tracks moved on, and moves
// the record's row in the queue.
func (s *Store) applyDecodedResource(r Record) {
	if r.ActiveJobID != "" && s.isJobDeleted(r.ActiveJobID) {
		r.ActiveJobID = ""
	}
	s.bumpRecordChange(r.Ref)
	s.noteReleaseTrackCount(&r)
	mark := *r.Mark()
	s.putMark(mark)
	s.Queue.recordFeed(s, r)
	active := false
	if mark.ActiveJobID != "" {
		if j := s.byID[mark.ActiveJobID]; j != nil && !j.Status.IsTerminal() {
			active = true
		}
	}
	if !active {
		if p := &s.Search.Album; p.ID != "" && p.Run.Key != "" && p.Kind() == mark.Kind && p.ID == mark.ID {
			s.invalidateAlbumRun()
		}
		s.refreshDetailForRecord(mark.Kind, mark.ID)
	}
}

// putMark keeps mark as its record's newest, and moves what shows the
// record when it changed.
func (s *Store) putMark(mark domain.ResourceMark) {
	if mark.ActiveJobID != "" && s.isJobDeleted(mark.ActiveJobID) {
		mark.ActiveJobID = ""
	}
	ref := domain.ResourceRef{Kind: mark.Kind, ID: mark.ID}
	old, had := s.Records.marks[ref]
	// SSE decodes a fresh pointer even when the main file hasn't changed.
	if old.File != nil && mark.File != nil && *old.File == *mark.File {
		mark.File = old.File
	}
	s.Records.marks[ref] = mark
	delete(s.Records.staleMarks, ref)
	delete(s.Records.gone, ref)
	if had && old == mark {
		return
	}
	s.markRecordDirty(ref)
	s.markDirty(DirtyLibrary)
	progressOnly := had &&
		old.Kind == mark.Kind &&
		old.ID == mark.ID &&
		old.State == mark.State &&
		old.TracksWanted == mark.TracksWanted &&
		old.WithheldCount == mark.WithheldCount &&
		old.WantedAll == mark.WantedAll &&
		old.ActiveJobID == mark.ActiveJobID &&
		old.Paused == mark.Paused &&
		old.SongState == mark.SongState
	if progressOnly {
		// Pure counter updates (TracksDone) do not alter Finished/Queued/Now/QueueRows
		// membership or sort order, so keep structural job caches hot.
		s.bumpJobProgress()
	} else {
		s.bumpJobs()
	}
	if ref.Kind == domain.ResourceAlbum || ref.Kind == domain.ResourcePlaylist {
		s.albumMoved(ref)
	}
	s.songsMoved(ref)
	s.Library.recordMoved(ref)
	s.appleSongsMoved(ref)
}

// forgetRecord drops what the store holds of a removed record: its mark,
// its Library keep and its queue rows; an answer's mark of it reads as
// none from now on, and the open album and the queue counts are read again.
func (s *Store) forgetRecord(ref domain.ResourceRef) {
	s.bumpRecordChange(ref)
	delete(s.Records.marks, ref)
	delete(s.Records.staleMarks, ref)
	delete(s.Records.releaseTracks, ref)
	s.Records.gone[ref] = true
	if ref.Kind != "" && ref.ID != "" {
		synID := recordJobID(ref)
		delete(s.byID, synID)
		if s.DetailID == synID {
			s.CloseDetail()
		}
	}
	delete(s.Library.Kept, ref.ID)
	delete(s.Library.Marks, ref)
	s.Library.recordForgotten(ref)
	s.markRecordDirty(ref)
	s.markDirty(DirtyLibrary)
	s.bumpJobs()
	s.Queue.dropRecord(ref)
	s.bumpQueue()
	if ref.Kind == domain.ResourceAlbum || ref.Kind == domain.ResourcePlaylist {
		s.albumMoved(ref)
	}
	s.songsMoved(ref)
	if s.Queue.open {
		q := &s.Queue
		q.minCountGen = q.countGen + 1
		q.count(s)
		idx := recordStreamIndex(ref.Kind)
		for _, t := range []Tab{TabAll, TabActive, TabDone, TabFailed} {
			l := &q.tabs[t]
			if idx >= 0 && idx < streamStations {
				// Bump stream view so any in-flight MoreQueue page started
				// before this deletion is discarded.
				l.views[idx]++
				if l.More == PageLoading && l.moreStream == idx {
					l.cancelMoreLoading()
				}
			}
			if l.busy {
				// Invalidate any in-flight readTab started before this
				// deletion so stale rows cannot resurrect the deleted record.
				l.minReadGen = l.readGen + 1
				l.stale = true
				l.again = true
			}
		}
	}
}

// startingMark preserves the selection until resource_updated arrives. A
// queued response can arrive before the first feed mark, when only the
// library row (or the job projection) knows which tracks were requested.
func (s *Store) startingMark(ref domain.ResourceRef, jobID string) domain.ResourceMark {
	var mark domain.ResourceMark
	if current := s.RecordMark(ref.Kind, ref.ID); current != nil {
		mark = *current
	}
	if j := s.byID[jobID]; j != nil && j.AlbumProgress != nil && mark.ActiveJobID != jobID {
		p := j.AlbumProgress
		mark.WantedAll, mark.TracksDone, mark.TracksWanted, mark.WithheldCount = p.WantedAll, p.TracksDone, p.TracksWanted, p.WithheldCount
	}
	mark.Kind, mark.ID, mark.ActiveJobID = ref.Kind, ref.ID, jobID
	return mark
}

// noteSubmitted marks the records a submit added with the run it queued,
// before the feed says so.
func (s *Store) noteSubmitted(res domain.BatchSubmitResponse) {
	for _, r := range res.Results {
		if r.Resource == nil {
			continue
		}
		if r.Job != nil && s.isJobDeleted(r.Job.ID) {
			continue
		}
		// A taken link names a record amdl now keeps, even when it queued no
		// run for it: the Library marks it as kept.
		if r.Status == domain.SubmitAccepted || r.Status == domain.SubmitAlreadyDownloaded || r.Status == domain.SubmitDuplicateActive {
			s.Library.recordMoved(*r.Resource)
			s.markDirty(DirtyLibrary)
		}
		job := ""
		switch {
		case r.Status == domain.SubmitAccepted && r.Job != nil:
			job = r.Job.ID
		case r.Status == domain.SubmitDuplicateActive:
			job = r.ExistingJobID
		}
		if job == "" {
			continue
		}
		if s.isJobDeleted(job) {
			continue
		}
		if cur := s.byID[job]; cur != nil && cur.Status.IsTerminal() {
			continue
		}
		s.Records.marks[*r.Resource] = s.startingMark(*r.Resource, job)
		delete(s.Records.gone, *r.Resource)
		s.markRecordDirty(*r.Resource)
		s.bumpJobs()
	}
}

// Latest is r with the newest news of its record: the feed's fields over
// those an answer carried, keeping a song's SongState from the answer. nil
// for nil.
func (s *Store) Latest(r *domain.ResourceMark) *domain.ResourceMark {
	if r == nil {
		return nil
	}
	ref := domain.ResourceRef{Kind: r.Kind, ID: r.ID}
	if s.Records.gone[ref] {
		if _, ok := s.Records.marks[ref]; !ok {
			return nil
		}
	}
	out := *r
	if fresh, ok := s.Records.marks[domain.ResourceRef{Kind: r.Kind, ID: r.ID}]; ok {
		song := out.SongState
		out = fresh
		out.SongState = song
	}
	// A run the feed already ended or deleted is no longer the record's.
	if out.ActiveJobID != "" {
		if s.isJobDeleted(out.ActiveJobID) {
			out.ActiveJobID = ""
		} else if j := s.byID[out.ActiveJobID]; j != nil && j.Status.IsTerminal() {
			out.ActiveJobID = ""
		}
	}
	return &out
}

// RecordMark is the newest mark the store holds of record kind id, nil when
// no answer, queue read or feed message named it.
func (s *Store) RecordMark(kind domain.ResourceKind, id string) *domain.ResourceMark {
	ref := domain.ResourceRef{Kind: kind, ID: id}
	if m, ok := s.Records.marks[ref]; ok {
		if m.ActiveJobID != "" && s.isJobDeleted(m.ActiveJobID) {
			m.ActiveJobID = ""
		}
		return &m
	}
	if s.Records.gone[ref] {
		return nil
	}
	if r := s.Queue.Find(ref); r != nil {
		return s.Latest(r.Mark())
	}
	return nil
}

// MarkOf is how a record mark reads, and the run it names while one is
// queued or running. song reads a song's own state in its album's record:
// done is in the library, a slot still to download is in the queue or
// paused with its album, anything else marks nothing. tracks is the
// album's track count where the caller knows it (a hit's), else 0: an
// album record that wants only some of its tracks reads partial while it
// holds fewer than the album's (MarkTotal), so its Download adds the rest,
// and so it does while it wants fewer (WantsMore) with a run in the queue.
func MarkOf(r *domain.ResourceMark, song bool, tracks int) (MarkState, string) {
	if r == nil {
		return MarkNone, ""
	}
	if song {
		switch r.SongState {
		case domain.AudioDone:
			return MarkDone, ""
		case domain.AudioPending, domain.AudioRunning, domain.AudioFailed:
			if r.ActiveJobID != "" {
				return MarkActive, r.ActiveJobID
			}
			if r.Paused {
				return MarkPaused, ""
			}
		}
		return MarkNone, ""
	}
	switch {
	case r.ActiveJobID != "" && WantsMore(r, tracks):
		return MarkPartial, ""
	case r.ActiveJobID != "":
		return MarkActive, r.ActiveJobID
	case r.Paused && r.State != domain.RecordComplete:
		return MarkPaused, ""
	case r.State == domain.RecordComplete && r.TracksDone <= 0:
		return MarkNone, ""
	case r.Kind == domain.ResourceAlbum && r.State == domain.RecordComplete && !r.WantedAll && tracks <= 0:
		return MarkPartial, ""
	case r.State == domain.RecordComplete && r.TracksDone < MarkTotal(r, tracks):
		return MarkPartial, ""
	case r.State == domain.RecordComplete:
		return MarkDone, ""
	case r.State == domain.RecordPartial:
		return MarkPartial, ""
	}
	return MarkNone, ""
}

// MarkTotal is how many tracks a record mark's done ones are out of: its
// wanted tracks, or, for an album record that wants only the tracks added
// one by one, the album's available ones when tracks (its track count) is
// known.
func MarkTotal(r *domain.ResourceMark, tracks int) int {
	if r == nil {
		return 0
	}
	if r.Kind == domain.ResourceAlbum && !r.WantedAll && tracks > 0 {
		return max(r.TracksDone, r.TracksWanted, tracks-r.WithheldCount)
	}
	return r.TracksWanted
}

// WantsMore reports whether an album's add wants more of it than record
// mark r does: r wants only the tracks added one by one, fewer than the
// album's available ones. The backend accepts that add while r's run is in
// the queue, and the run that follows downloads the rest.
func WantsMore(r *domain.ResourceMark, tracks int) bool {
	return r != nil && r.Kind == domain.ResourceAlbum && !r.WantedAll && tracks > 0 && r.TracksWanted < MarkTotal(r, tracks)
}

// HitRecord is the record a hit's mark reads, with the newest news: an
// album's or playlist's own, a song's album record. An album or playlist
// the search found without a record has one once the feed or queue names it;
// a song submitted from here resolves its album record from the submitted run.
func (s *Store) HitRecord(h client.SearchHit) *domain.ResourceMark {
	if h.Resource != nil {
		return s.Latest(h.Resource)
	}
	switch h.Type {
	case "album":
		return s.Latest(s.RecordMark(domain.ResourceAlbum, h.ID))
	case "playlist":
		return s.Latest(s.RecordMark(domain.ResourcePlaylist, h.ID))
	case "music-video":
		return s.Latest(s.RecordMark(domain.ResourceMusicVideo, h.ID))
	case "song":
		if id := s.Search.sent[HitKey(h)]; id != "" && !s.Search.gone[id] {
			if j := s.byID[id]; j != nil && j.ResourceKind != "" && j.ResourceID != "" {
				if m := s.RecordMark(j.ResourceKind, j.ResourceID); m != nil {
					return s.Latest(m)
				}
				return s.Latest(&domain.ResourceMark{Kind: j.ResourceKind, ID: j.ResourceID})
			}
		}
	}
	return nil
}

// HitRef is the record h belongs to for record actions such as Reset, falling
// back to h's own album or playlist ref when no mark is cached yet and the
// record has not been removed.
func (s *Store) HitRef(h client.SearchHit) (domain.ResourceRef, bool) {
	if r := s.HitRecord(h); r != nil && r.Kind != "" && r.ID != "" {
		return domain.ResourceRef{Kind: r.Kind, ID: r.ID}, true
	}
	if h.ID != "" {
		var kind domain.ResourceKind
		switch h.Type {
		case "album":
			kind = domain.ResourceAlbum
		case "playlist":
			kind = domain.ResourcePlaylist
		case "music-video":
			kind = domain.ResourceMusicVideo
		}
		if kind != "" {
			ref := domain.ResourceRef{Kind: kind, ID: h.ID}
			if !s.Records.gone[ref] {
				return ref, true
			}
		}
	}
	return domain.ResourceRef{}, false
}

// Pause stops record ref: its run is cancelled with its partial downloads
// kept, and nothing queues it until Resume.
func (s *Store) Pause(ref domain.ResourceRef) {
	s.markAction(ref, (*client.Client).PauseRecord, locales.StorePaused())
}

// Resume lets record ref download again.
func (s *Store) Resume(ref domain.ResourceRef) {
	s.markAction(ref, (*client.Client).ResumeRecord, locales.StoreResumed())
}

// markAction runs a record action that answers the record's mark, and
// keeps the mark.
func (s *Store) markAction(ref domain.ResourceRef, act func(*client.Client, context.Context, domain.ResourceKind, string) (domain.ResourceMark, error), done string) {
	ctx, epoch := s.ctx, s.dbEpoch
	s.recordAction(ref, func(c *client.Client) error {
		m, err := act(c, ctx, ref.Kind, ref.ID)
		if err == nil && m.ID != "" {
			s.postEpoch(ctx, epoch, func() { s.putMark(m) })
		}
		return err
	}, done)
}

// recordAction runs act against the backend and says done, or why not.
// The feed's resource_updated brings the record's new mark.
func (s *Store) recordAction(ref domain.ResourceRef, act func(*client.Client) error, done string) {
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	if c == nil {
		return
	}
	go func() {
		err := act(c)
		s.postEpoch(ctx, epoch, func() {
			if err != nil {
				s.setNotice(Reason(err), true)
				return
			}
			if done != "" {
				s.setNotice(done, false)
			}
			s.recordsChanged()
		})
	}()
}

// Reset downloads again what the record ref holds: the main files of songs
// (every track when empty), with codecs as their quality order (nil keeps
// each slot's). A record with a queued or running run is refused: pause
// it first.
func (s *Store) Reset(ref domain.ResourceRef, songs, codecs []string, name string) {
	s.ResetWithReplaceSlots(ref, songs, codecs, nil, name)
}

// ResetWithReplaceSlots is Reset with an optional confirmation set of
// "<song_id>:<slot>" entries (replaceSlots) whose existing files the user
// authorized overwriting. Nil keeps legacy behavior without expansion checks.
func (s *Store) ResetWithReplaceSlots(ref domain.ResourceRef, songs, codecs []string, replaceSlots *[]string, name string) {
	c, ctx, epoch, delSeq := s.client, s.ctx, s.dbEpoch, s.deleteSeq
	if c == nil {
		return
	}
	r := client.RecordReset{What: "audio", Songs: songs, ReplaceSlots: replaceSlots}
	if codecs != nil {
		r.Slot, r.Codecs = domain.SlotMain, codecs
	}
	go func() {
		job, err := c.ResetRecord(ctx, ref.Kind, ref.ID, r)
		s.postEpoch(ctx, epoch, func() {
			// An older server rejects the confirmation field. Never retry an
			// unbounded reset, even when the confirmed set was empty.
			var api *client.APIError
			if r.ReplaceSlots != nil && errors.As(err, &api) {
				switch {
				case api.Code == "overwrite_changed":
					s.setNoticeFormat(locales.DownloadOverwriteChanged, NoticeError)
					return
				case api.Code == "invalid_request" && strings.Contains(api.Message, `unknown field "replace_slots"`):
					s.setNoticeFormat(locales.DownloadOverwriteNeedsUpgrade, NoticeError)
					return
				}
			}
			switch {
			case err != nil:
				s.setNotice(Reason(err), true)
			case job != nil:
				cur, accepted := s.acceptJobSince(*job, delSeq)
				if !accepted || (cur != nil && cur.Status.IsTerminal()) {
					// A terminal feed update already beat this delayed HTTP
					// response: do not reattach ActiveJobID, decrement done,
					// or downgrade a completed record back to Partial.
					s.bumpJobs()
					s.setNoticeFormat(func() string { return locales.StoreDownloadingAgain(name) }, NoticeOK)
					break
				}
				wasDone := false
				if existing := s.Queue.Find(ref); existing != nil && existing.State == domain.RecordComplete {
					wasDone = true
				} else if oldMark, ok := s.Records.marks[ref]; ok && oldMark.State == domain.RecordComplete {
					wasDone = true
				}
				mark := s.startingMark(ref, job.ID)
				if len(songs) == 0 && mark.State == domain.RecordComplete {
					mark.State = domain.RecordPartial
				}
				s.Records.marks[ref] = mark
				if wasDone && s.Queue.done > 0 {
					s.Queue.done--
					s.markDirty(DirtyQueue)
				}
				s.markRecordDirty(ref)
				s.bumpJobs()
				for _, songID := range songs {
					if songID != "" {
						s.Search.sent[HitKey(client.SearchHit{Type: "song", ID: songID})] = job.ID
						delete(s.Search.gone, job.ID)
						s.markDirty(DirtySearch)
					}
				}
				s.setNoticeFormat(func() string { return locales.StoreDownloadingAgain(name) }, NoticeOK)
			default:
				for _, songID := range songs {
					if songID != "" {
						delete(s.Search.sent, HitKey(client.SearchHit{Type: "song", ID: songID}))
						s.markDirty(DirtySearch)
					}
				}
				s.setNoticeFormat(func() string { return locales.StoreWaitsToDownloadAgain(name) }, NoticeOK)
			}
			s.recordsChanged()
		})
	}()
}

// runAnswerNotice is what a record download or a retry that queued nothing
// says.
func runAnswerNotice(a client.RunAnswer) string {
	switch a.Status {
	case "already_downloaded":
		return locales.StoreAlreadyInLibrary()
	case "waiting":
		return locales.StoreWaitsForNextTry()
	}
	return ""
}

// OverwriteInfo holds the authoritative file-slot inventory (or loading/error
// state) for a record before a redownload confirmation modal permits Reset.
type OverwriteInfo struct {
	Files        int
	Samples      []string
	Codecs       []string
	QualityLabel string
	BitDepth     int
	SampleRate   int
	Bitrate      int
	Slots        []client.RecordFileSlot
	Overrides    *config.DownloadOverrides
	Loaded       bool
	Err          string
}

// OverwriteSummary is the slot-scoped impact computed from OverwriteInfo.Slots
// using the single shared internal/format slot/codec planner that backend
// db.ResetFiles and media.trackRun.slotCodecs() execute.
type OverwriteSummary struct {
	Files             int
	Samples           []string
	SavedCodecs       []string
	TargetCodecs      []string
	PlannedSlotCodecs map[string][]string
	// ConfirmedReplace lists the exact "<song_id>:<slot>" entries counted in
	// Files so Desktop can pass them as replace_slots on POST /reset.
	ConfirmedReplace []string
	QualityLabel     string
	BitDepth         int
	SampleRate       int
	Bitrate          int
	Downgrade        bool
	// ResetConflict is true when db.ResetFiles would abort the reset
	// transaction with db.ErrQualityPresent (0 files reset).
	ResetConflict bool
	// SlotConflict is true when media.trackRun.slotCodecs() would reject a
	// reset slot with db.ErrQualityPresent (all candidate codecs excluded by
	// secondary slots, e.g. under codec_alternative=false).
	SlotConflict bool
	// AllMainSlotsConflict is true when every targeted track's main slot
	// hits SlotConflict (so no track's main slot can download).
	AllMainSlotsConflict bool
	ConflictCodec        string
	ConflictSlot         string
}

// BlocksConfirm reports whether a redownload confirmation must block Reset
// submission because either db.ResetFiles would abort atomically with
// ErrQualityPresent (ResetConflict) or every targeted main slot would fail
// media.trackRun.slotCodecs() with ErrQualityPresent (AllMainSlotsConflict).
func (s OverwriteSummary) BlocksConfirm() bool {
	return s.ResetConflict || (s.SlotConflict && s.AllMainSlotsConflict)
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func stringSlicePtrEqual(a, b *[]string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return slices.Equal(*a, *b)
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func stringPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func intPtrEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func downloadOverridesEqual(a, b *config.DownloadOverrides) bool {
	if a == nil || b == nil {
		return a == b
	}
	return stringSlicePtrEqual(a.QualityPriority, b.QualityPriority) &&
		boolPtrEqual(a.CodecAlternative, b.CodecAlternative) &&
		intPtrEqual(a.ALACMaxSampleRate, b.ALACMaxSampleRate) &&
		intPtrEqual(a.ALACMaxBitDepth, b.ALACMaxBitDepth) &&
		stringPtrEqual(a.LosslessFormat, b.LosslessFormat) &&
		intPtrEqual(a.FLACCompressionLevel, b.FLACCompressionLevel) &&
		stringPtrEqual(a.MusicVideoQuality, b.MusicVideoQuality) &&
		stringPtrEqual(a.MusicVideoCodec, b.MusicVideoCodec) &&
		stringPtrEqual(a.MusicVideoDynamicRange, b.MusicVideoDynamicRange) &&
		stringPtrEqual(a.MusicVideoAudio, b.MusicVideoAudio)
}

func recordFileSlotSliceEqual(a, b []client.RecordFileSlot) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].SongID != b[i].SongID ||
			a[i].Slot != b[i].Slot ||
			a[i].AudioState != b[i].AudioState ||
			a[i].Path != b[i].Path ||
			a[i].Codec != b[i].Codec ||
			a[i].QualityLabel != b[i].QualityLabel ||
			a[i].BitDepth != b[i].BitDepth ||
			a[i].SampleRate != b[i].SampleRate ||
			a[i].Bitrate != b[i].Bitrate ||
			a[i].FileSize != b[i].FileSize ||
			!timePtrEqual(a[i].CompletedAt, b[i].CompletedAt) ||
			!slices.Equal(a[i].QualityPriority, b[i].QualityPriority) {
			return false
		}
	}
	return true
}

// OverwriteInfoEqual reports whether two OverwriteInfo snapshots are equal.
func OverwriteInfoEqual(a, b OverwriteInfo) bool {
	return a.Files == b.Files &&
		a.QualityLabel == b.QualityLabel &&
		a.BitDepth == b.BitDepth &&
		a.SampleRate == b.SampleRate &&
		a.Bitrate == b.Bitrate &&
		a.Loaded == b.Loaded &&
		a.Err == b.Err &&
		slices.Equal(a.Samples, b.Samples) &&
		slices.Equal(a.Codecs, b.Codecs) &&
		recordFileSlotSliceEqual(a.Slots, b.Slots) &&
		downloadOverridesEqual(a.Overrides, b.Overrides)
}

// SummarizeOverwrite computes the exact set of existing on-disk files that a
// Reset with (songID, resetSlot, overrideCodecs) will overwrite, along with
// per-slot saved and predicted target codecs using the shared internal/format
// algorithms executed by db.ResetFiles and media.trackRun.slotCodecs().
func SummarizeOverwrite(allFiles []client.RecordFileSlot, songID, resetSlot string, overrideCodecs, globalPriority []string, codecAlternative bool, losslessFmt string) OverwriteSummary {
	return SummarizeOverwriteWithOverrides(allFiles, songID, resetSlot, overrideCodecs, config.DownloadConfig{
		QualityPriority:  globalPriority,
		CodecAlternative: codecAlternative,
		LosslessFormat:   losslessFmt,
	}, nil)
}

// SummarizeOverwriteWithOverrides is SummarizeOverwrite with record-level
// DownloadOverrides applied over base before running the shared format planner.
func SummarizeOverwriteWithOverrides(allFiles []client.RecordFileSlot, songID, resetSlot string, overrideCodecs []string, base config.DownloadConfig, overrides *config.DownloadOverrides) OverwriteSummary {
	eff := overrides.Apply(config.Config{Download: base}).Download
	out := OverwriteSummary{ConfirmedReplace: make([]string, 0)}
	var (
		hasSpec    bool
		specUnique = true
		qlUnique   = true
		hasQL      bool
	)

	var songOrder []string
	bySong := make(map[string][]client.RecordFileSlot)
	for _, f := range allFiles {
		if songID != "" && f.SongID != songID {
			continue
		}
		sid := f.SongID
		if _, seen := bySong[sid]; !seen {
			songOrder = append(songOrder, sid)
		}
		if f.Slot == "" {
			f.Slot = domain.SlotMain
		}
		bySong[sid] = append(bySong[sid], f)
	}

	allowSkipConflicting := resetSlot == "" && len(overrideCodecs) == 0

	// Phase 1: run format.PlanTrackResetWithConfig across every targeted track
	// first, mirroring db.ResetFiles's atomic transaction: if ANY track
	// conflicts, ResetFiles aborts with ErrQualityPresent and resets 0 files.
	skipBySong := make(map[string]map[string]bool, len(songOrder))
	trackSlotsBySong := make(map[string][]format.TrackSlot, len(songOrder))
	for _, sid := range songOrder {
		slots := bySong[sid]
		tSlots := make([]format.TrackSlot, len(slots))
		for i, f := range slots {
			tSlots[i] = format.TrackSlot{
				Slot:            f.Slot,
				AudioState:      string(f.AudioState),
				Codec:           f.Codec,
				Path:            f.Path,
				HasCompleted:    f.CompletedAt != nil,
				QualityPriority: f.QualityPriority,
				WillReset:       resetSlot == "" || resetSlot == f.Slot,
			}
		}
		skip, conflict, mainTarget, conflictSlot := format.PlanTrackResetWithConfig(tSlots, overrideCodecs, eff.QualityPriority, eff.CodecAlternative, allowSkipConflicting)
		if conflict {
			return OverwriteSummary{
				ResetConflict: true,
				ConflictCodec: mainTarget,
				ConflictSlot:  conflictSlot,
			}
		}
		skipBySong[sid] = skip
		trackSlotsBySong[sid] = tSlots
	}

	// Phase 2: accumulate exact on-disk files to overwrite and run
	// format.PlanSlotCodecs (identical to media.trackRun.slotCodecs()) per slot.
	mainResetCount := 0
	mainConflictCount := 0
	for _, sid := range songOrder {
		slots := bySong[sid]
		tSlots := trackSlotsBySong[sid]
		skipSecondary := skipBySong[sid]
		excludedForMain := format.SecondaryExcludedCodecs(tSlots, skipSecondary)

		for i, f := range slots {
			willReset := (resetSlot == "" || resetSlot == f.Slot) && !skipSecondary[f.Slot]
			if !willReset {
				continue
			}

			var slotPrio []string
			if f.Slot == domain.SlotMain {
				mainResetCount++
				if len(overrideCodecs) > 0 {
					slotPrio = overrideCodecs
				} else {
					slotPrio = f.QualityPriority
				}
			}
			planned, planErr := format.PlanSlotCodecs(f.Slot, slotPrio, eff.QualityPriority, eff.CodecAlternative, excludedForMain)
			if errors.Is(planErr, format.ErrSlotQualityConflict) {
				out.SlotConflict = true
				if f.Slot == domain.SlotMain {
					mainConflictCount++
				}
				if out.ConflictCodec == "" {
					effPrio := eff.QualityPriority
					if len(slotPrio) > 0 {
						effPrio = slotPrio
					}
					if expanded, cerr := format.ConfiguredCodecs(format.NormalizeQualityPriority(effPrio), eff.CodecAlternative); cerr == nil && len(expanded) > 0 {
						out.ConflictCodec = expanded[0]
					}
				}
				if out.ConflictSlot == "" && len(excludedForMain) > 0 {
					out.ConflictSlot = excludedForMain[0]
				}
			} else if planErr == nil && len(planned) > 0 {
				if out.PlannedSlotCodecs == nil {
					out.PlannedSlotCodecs = make(map[string][]string)
				}
				out.PlannedSlotCodecs[sid+"\x00"+f.Slot] = planned
			}

			if !format.SlotHasExistingFile(tSlots[i]) {
				continue
			}
			out.Files++
			out.ConfirmedReplace = append(out.ConfirmedReplace, format.SlotKey(sid, f.Slot))
			if p := strings.TrimSpace(f.Path); p != "" && len(out.Samples) < 2 && !slices.Contains(out.Samples, p) {
				out.Samples = append(out.Samples, p)
			}
			if c := strings.TrimSpace(f.Codec); c != "" && !slices.Contains(out.SavedCodecs, c) {
				out.SavedCodecs = append(out.SavedCodecs, c)
			}
			if ql := strings.TrimSpace(f.QualityLabel); ql != "" {
				if !hasQL {
					out.QualityLabel, hasQL = ql, true
				} else if out.QualityLabel != ql {
					qlUnique = false
				}
			}
			if f.BitDepth > 0 || f.SampleRate > 0 || f.Bitrate > 0 {
				if !hasSpec {
					out.BitDepth, out.SampleRate, out.Bitrate, hasSpec = f.BitDepth, f.SampleRate, f.Bitrate, true
				} else if out.BitDepth != f.BitDepth || out.SampleRate != f.SampleRate || out.Bitrate != f.Bitrate {
					specUnique = false
				}
			}

			if planErr == nil && len(planned) > 0 {
				targetTok := planned[0]
				if targetTok == "alac" && strings.EqualFold(strings.TrimSpace(eff.LosslessFormat), "flac") {
					targetTok = "flac"
				}
				if !slices.Contains(out.TargetCodecs, targetTok) {
					out.TargetCodecs = append(out.TargetCodecs, targetTok)
				}
				if format.IsLosslessCodec(f.Codec) && !format.IsLosslessCodec(targetTok) {
					out.Downgrade = true
				}
			}
		}
	}

	if mainResetCount > 0 && mainConflictCount == mainResetCount {
		out.AllMainSlotsConflict = true
	}
	if !qlUnique {
		out.QualityLabel = ""
	}
	if !specUnique || len(out.SavedCodecs) > 1 {
		out.BitDepth, out.SampleRate, out.Bitrate = 0, 0, 0
	}
	return out
}

func overwriteInfoFromSlots(files []client.RecordFileSlot, overrides *config.DownloadOverrides, songID string) OverwriteInfo {
	sum := SummarizeOverwriteWithOverrides(files, songID, "", nil, config.DownloadConfig{CodecAlternative: true}, overrides)
	return OverwriteInfo{
		Files:        sum.Files,
		Samples:      sum.Samples,
		Codecs:       sum.SavedCodecs,
		QualityLabel: sum.QualityLabel,
		BitDepth:     sum.BitDepth,
		SampleRate:   sum.SampleRate,
		Bitrate:      sum.Bitrate,
		Slots:        slices.Clone(files),
		Overrides:    overrides,
		Loaded:       true,
	}
}

// LocalOverwrite inspects already-loaded store state for immediate preview
// hints. When connected to a backend (s.client != nil), Loaded stays false so
// InspectOverwriteFresh always reads the authoritative file inventory from
// GET /api/v1/library/{kind}s/{id} before Confirm can issue Reset; offline
// stores (s.client == nil) mark Loaded=true from local state.
func (s *Store) LocalOverwrite(ref domain.ResourceRef, songID string) OverwriteInfo {
	if !ref.Valid() {
		return OverwriteInfo{}
	}
	if p := &s.Search.Album; p.ID == ref.ID && p.Kind() == ref.Kind && p.Run.OK && len(p.Run.AllFiles) > 0 {
		info := overwriteInfoFromSlots(p.Run.AllFiles, nil, songID)
		info.Loaded = s.client == nil
		return info
	}
	var out OverwriteInfo
	var job *Job
	if d := s.Detail(); d != nil && d.ResourceKind == ref.Kind && d.ResourceID == ref.ID && len(d.Items) > 0 {
		job = d
	} else if last := s.LastRun(ref); last != nil && len(last.Items) > 0 {
		job = last
	}
	if job != nil {
		var files []client.RecordFileSlot
		for _, it := range job.Items {
			if !it.Finished() {
				continue
			}
			slot := it.Slot
			if slot == "" {
				slot = domain.SlotMain
			}
			files = append(files, client.RecordFileSlot{
				SongID:       it.AdamID,
				Slot:         slot,
				AudioState:   domain.AudioDone,
				Path:         it.OutputPath,
				Codec:        it.Codec,
				QualityLabel: it.QualityLabel,
				BitDepth:     it.BitDepth,
				SampleRate:   it.SampleRate,
				Bitrate:      it.Bitrate,
				FileSize:     it.FileSize,
			})
		}
		if sum := SummarizeOverwrite(files, songID, "", nil, nil, true, ""); sum.Files > 0 {
			out = OverwriteInfo{
				Files:        sum.Files,
				Samples:      sum.Samples,
				Codecs:       sum.SavedCodecs,
				QualityLabel: sum.QualityLabel,
				BitDepth:     sum.BitDepth,
				SampleRate:   sum.SampleRate,
				Bitrate:      sum.Bitrate,
				Slots:        files,
			}
		}
	}
	if out.Files == 0 {
		if r := s.Queue.Find(ref); r != nil {
			if r.TracksDone > 0 {
				out.Files = r.TracksDone
				if songID != "" && out.Files > 1 {
					out.Files = 1
				}
			}
			if r.VideoFile != nil {
				if r.VideoFile.Codec != "" {
					out.Codecs = []string{r.VideoFile.Codec}
				}
				out.QualityLabel = r.VideoFile.QualityLabel
			}
		} else if m, ok := s.Records.marks[ref]; ok {
			if m.TracksDone > 0 {
				out.Files = m.TracksDone
				if songID != "" && out.Files > 1 {
					out.Files = 1
				}
			}
			if m.File != nil {
				if m.File.Codec != "" {
					out.Codecs = []string{m.File.Codec}
				}
				out.QualityLabel = m.File.QualityLabel
			}
		}
	}
	if s.client == nil {
		out.Loaded = true
	}
	return out
}

// InspectOverwrite reads the record's persisted file slots from the backend,
// using cached authoritative AlbumPage.Run slots when already valid.
func (s *Store) InspectOverwrite(ref domain.ResourceRef, songID string, done func(OverwriteInfo)) {
	s.InspectOverwriteFresh(ref, songID, false, done)
}

// InspectOverwriteFresh reads the record's authoritative file slots (all slots,
// paths, landed codecs, and per-slot quality_priority) from the backend so the
// redownload confirmation dialog can verify exact overwrite scope before Reset.
// Errors are surfaced via OverwriteInfo.Err with Loaded=false so Confirm stays
// blocked instead of falling back to stale or partial data.
func (s *Store) InspectOverwriteFresh(ref domain.ResourceRef, songID string, forceFresh bool, done func(OverwriteInfo)) {
	if done == nil || !ref.Valid() {
		return
	}
	if !forceFresh {
		local := s.LocalOverwrite(ref, songID)
		if s.client == nil || local.Loaded {
			done(local)
			return
		}
	} else if s.client == nil {
		done(s.LocalOverwrite(ref, songID))
		return
	}
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	go func() {
		ctx2, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		files, err := c.RecordFiles(ctx2, ref)
		s.postEpoch(ctx, epoch, func() {
			if err != nil {
				done(OverwriteInfo{Loaded: false, Err: Reason(err)})
				return
			}
			done(overwriteInfoFromSlots(files.Files, files.Overrides, songID))
		})
	}()
}
