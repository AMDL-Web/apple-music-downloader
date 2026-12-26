package store

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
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
}

func (r *Records) reset() {
	*r = Records{
		marks:         map[domain.ResourceRef]domain.ResourceMark{},
		releaseTracks: map[domain.ResourceRef]int{},
		staleMarks:    map[domain.ResourceRef]bool{},
		gone:          map[domain.ResourceRef]bool{},
		eventCursor:   map[domain.ResourceRef]int64{},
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
		mark := s.Records.marks[*r.Resource]
		mark.Kind, mark.ID, mark.ActiveJobID = r.Resource.Kind, r.Resource.ID, job
		s.Records.marks[*r.Resource] = mark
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
		return max(r.TracksWanted, tracks-r.WithheldCount)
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
	c, ctx, epoch, delSeq := s.client, s.ctx, s.dbEpoch, s.deleteSeq
	if c == nil {
		return
	}
	r := client.RecordReset{What: "audio", Songs: songs}
	if codecs != nil {
		r.Slot, r.Codecs = domain.SlotMain, codecs
	}
	go func() {
		job, err := c.ResetRecord(ctx, ref.Kind, ref.ID, r)
		s.postEpoch(ctx, epoch, func() {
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
					s.setNotice(locales.StoreDownloadingAgain(name), false)
					break
				}
				wasDone := false
				if existing := s.Queue.Find(ref); existing != nil && existing.State == domain.RecordComplete {
					wasDone = true
				} else if oldMark, ok := s.Records.marks[ref]; ok && oldMark.State == domain.RecordComplete {
					wasDone = true
				}
				mark := s.Records.marks[ref]
				mark.Kind, mark.ID, mark.ActiveJobID = ref.Kind, ref.ID, job.ID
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
				s.setNotice(locales.StoreDownloadingAgain(name), false)
			default:
				for _, songID := range songs {
					if songID != "" {
						delete(s.Search.sent, HitKey(client.SearchHit{Type: "song", ID: songID}))
						s.markDirty(DirtySearch)
					}
				}
				s.setNotice(locales.StoreWaitsToDownloadAgain(name), false)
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

// OverwriteInfo summarizes existing local files that a redownload will
// replace, including file count, up to two sample paths, and on-disk codecs.
type OverwriteInfo struct {
	Files        int
	Samples      []string
	Codecs       []string
	QualityLabel string
	BitDepth     int
	SampleRate   int
	Bitrate      int
	Loaded       bool
}

// OverwriteInfoEqual reports whether two OverwriteInfo snapshots are equal.
func OverwriteInfoEqual(a, b OverwriteInfo) bool {
	return a.Files == b.Files &&
		a.QualityLabel == b.QualityLabel &&
		a.BitDepth == b.BitDepth &&
		a.SampleRate == b.SampleRate &&
		a.Bitrate == b.Bitrate &&
		a.Loaded == b.Loaded &&
		slices.Equal(a.Samples, b.Samples) &&
		slices.Equal(a.Codecs, b.Codecs)
}

func summarizeMainFiles(files []client.RecordMainFile, songID string) OverwriteInfo {
	var out OverwriteInfo
	var (
		hasSpec    bool
		specUnique = true
		qlUnique   = true
		hasQL      bool
	)
	for _, f := range files {
		if songID != "" && f.SongID != songID {
			continue
		}
		if f.AudioState != domain.AudioDone && !(f.AudioState == "" && f.Path != "") {
			continue
		}
		out.Files++
		if p := strings.TrimSpace(f.Path); p != "" && len(out.Samples) < 2 && !slices.Contains(out.Samples, p) {
			out.Samples = append(out.Samples, p)
		}
		if c := strings.TrimSpace(f.Codec); c != "" && !slices.Contains(out.Codecs, c) {
			out.Codecs = append(out.Codecs, c)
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
	}
	if !qlUnique {
		out.QualityLabel = ""
	}
	if !specUnique || len(out.Codecs) > 1 {
		out.BitDepth, out.SampleRate, out.Bitrate = 0, 0, 0
	}
	return out
}

// LocalOverwrite inspects already-loaded store state (cached album RecordFiles,
// finished job items, queue records, and marks) to produce an immediate
// overwrite summary without waiting on network I/O.
func (s *Store) LocalOverwrite(ref domain.ResourceRef, songID string) OverwriteInfo {
	if !ref.Valid() {
		return OverwriteInfo{}
	}
	if p := &s.Search.Album; p.ID == ref.ID && p.Kind() == ref.Kind && p.Run.OK && len(p.Run.MainFiles) > 0 {
		ov := summarizeMainFiles(p.Run.MainFiles, songID)
		ov.Loaded = true
		return ov
	}
	var job *Job
	if d := s.Detail(); d != nil && d.ResourceKind == ref.Kind && d.ResourceID == ref.ID && len(d.Items) > 0 {
		job = d
	} else if last := s.LastRun(ref); last != nil && len(last.Items) > 0 {
		job = last
	}
	if job != nil {
		var files []client.RecordMainFile
		for _, it := range job.Items {
			if !it.Finished() {
				continue
			}
			if it.Slot != "" && it.Slot != domain.SlotMain {
				continue
			}
			files = append(files, client.RecordMainFile{
				SongID:       it.AdamID,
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
		if ov := summarizeMainFiles(files, songID); ov.Files > 0 {
			if len(ov.Samples) > 0 && len(ov.Codecs) > 0 {
				ov.Loaded = true
			}
			return ov
		}
	}
	var out OverwriteInfo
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
	return out
}

// InspectOverwrite reads the record's persisted main-slot files from the
// backend so the redownload confirmation dialog can show exact file count,
// sample filenames, and on-disk codecs before any reset runs.
func (s *Store) InspectOverwrite(ref domain.ResourceRef, songID string, done func(OverwriteInfo)) {
	if done == nil || !ref.Valid() {
		return
	}
	local := s.LocalOverwrite(ref, songID)
	if s.client == nil || local.Loaded {
		done(local)
		return
	}
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	go func() {
		ctx2, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		files, err := c.RecordFiles(ctx2, ref)
		s.postEpoch(ctx, epoch, func() {
			if err != nil {
				done(local)
				return
			}
			ov := summarizeMainFiles(files.MainFiles, songID)
			ov.Loaded = true
			if ov.Files == 0 && local.Files > 0 {
				ov.Files = local.Files
			}
			if len(ov.Codecs) == 0 && len(local.Codecs) > 0 {
				ov.Codecs = local.Codecs
				ov.QualityLabel = local.QualityLabel
			}
			done(ov)
		})
	}()
}
