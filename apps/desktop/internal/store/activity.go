package store

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// eventItem is the part of an item event's payload an activity line needs.
type eventItem struct {
	Index                  int    `json:"index"`
	Title                  string `json:"title"`
	FileSize               int64  `json:"file_size"`
	Error                  string `json:"error"`
	Codec                  string `json:"codec"`
	Quality                string `json:"quality"`
	BitDepth               int    `json:"bit_depth"`
	Rate                   int    `json:"sample_rate"`
	PatchedPackets         int    `json:"patched_packets"`
	DamagedEscapeFrames    int    `json:"damaged_escape_frames"`
	InvisibleDamagedFrames int    `json:"invisible_damaged_frames"`
	Concealed              bool   `json:"concealed"`
	RemoteRepaired         bool   `json:"remote_repaired"`
	RemoteStage            string `json:"remote_stage"`
	Status                 string `json:"status"`
	DurationMS             int64  `json:"duration_ms"`
	FrameIndices           []int  `json:"frame_indices"`
	SamplesPerFrame        uint32 `json:"samples_per_frame"`
	FromCodec              string `json:"from_codec"`
	ToCodec                string `json:"to_codec"`
	RequestedCodec         string `json:"requested_codec"`
	Reason                 string `json:"reason"`
	IsDowngrade            bool   `json:"is_downgrade"`
	Attempt                int    `json:"attempt"`
	MaxAttempts            int    `json:"max_attempts"`
	Operation              string `json:"operation"`
}

// describe turns an event into an activity line; ok is false for events the
// log leaves out, such as progress ticks.
func describe(j *Job, e domain.Event) (text string, kind ActivityKind, ok bool) {
	if e.Type == domain.EventItemProgress {
		return "", 0, false
	}
	var it eventItem
	if len(e.Payload) > 0 && (e.ItemID != "" || e.Type == domain.EventOperationRetry || e.Type == domain.EventOperationExhausted) {
		_ = json.Unmarshal(e.Payload, &it) // a payload without these fields names no track
	}
	track := locales.ActivityATrack()
	if j.IsMusicVideo() {
		track = locales.MediaKind("Music-video")
	} else if it.Index > 0 {
		track = locales.ActivityTrackNum(it.Index)
	}
	detail := func(s string) string {
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		return " — " + s
	}
	switch e.Type {
	case domain.EventJobQueued:
		return locales.ActivityQueued(), ActivityInfo, true
	case domain.EventJobStarted:
		return locales.ActivityStarted(), ActivityInfo, true
	case domain.EventJobRecovered:
		return locales.ActivityRecoveredAfterRestart(), ActivityInfo, true
	case domain.EventResolvedInput:
		var dj domain.Job
		if json.Unmarshal(e.Payload, &dj) == nil && dj.TotalItems > 0 && !j.IsMusicVideo() && dj.Type != "music-video" {
			return locales.ActivityFoundTracks(dj.TotalItems), ActivityInfo, true
		}
		return locales.ActivityLinkResolved(), ActivityInfo, true
	case domain.EventMotionArtworkResolved:
		return locales.ActivityMotionCoverFound(), ActivityInfo, true
	case domain.EventStandaloneCoverFailed:
		label := locales.ActivityCoverUnavailable()
		if e.Phase == "artist_cover" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.Message)), "save artist cover:") {
			label = locales.ActivityArtistPhotoUnavailable()
		}
		return label + detail(FriendlyDownloadError(e.Message)), ActivityWarn, true
	case domain.EventItemCompleted:
		if it.FileSize > 0 {
			return locales.ActivityTrackSavedSize(track, format.Bytes(it.FileSize)), ActivityDone, true
		}
		return locales.ActivityTrackSaved(track), ActivityDone, true
	case domain.EventItemSkipped:
		return locales.ActivityTrackAlreadyOnDisk(track), ActivityDone, true
	case domain.EventItemUnavailable:
		raw := strings.TrimSpace(firstNonEmpty(it.Error, e.Message))
		if e.Phase == domain.EventPhaseRightsUnavailable || IsRightsUnavailable(raw) {
			return locales.ActivityTrackRightsRestricted(track), ActivityInfo, true
		}
		if strings.EqualFold(raw, "unavailable") {
			return locales.ActivityTrackNotOffered(track), ActivityWarn, true
		}
		return locales.ActivityTrackNotOffered(track) + detail(FriendlyDownloadError(raw)), ActivityWarn, true
	case domain.EventLyricsRefreshed:
		return locales.ActivityTrackLyricsWritten(track), ActivityDone, true
	case domain.EventItemFailed:
		return locales.ActivityTrackFailed(track) + detail(FriendlyDownloadError(firstNonEmpty(it.Error, e.Message))), ActivityFailed, true
	case domain.EventCodecSelected:
		if j.IsMusicVideo() {
			if it.Quality == "" {
				return "", 0, false
			}
			return locales.VideoQuality() + " · " + it.Quality, ActivityInfo, true
		}
		if q := format.Quality(it.Codec, it.BitDepth, it.Rate, 0); q != "" && it.Index == 1 {
			return locales.ActivityPickedQuality(q), ActivityInfo, true
		}
		return "", 0, false
	case domain.EventCodecFallback:
		from := firstNonEmpty(it.RequestedCodec, it.FromCodec)
		to := it.ToCodec
		if from != "" && to != "" && !strings.EqualFold(from, to) {
			reason := strings.TrimSpace(it.Reason)
			if reason == "" && !strings.Contains(strings.ToLower(e.Message), "falling back to") {
				reason = e.Message
			}
			reason = FriendlyDownloadError(reason)
			if it.IsDowngrade || domain.IsCodecDowngrade(from, to) {
				return locales.ActivityTrackCodecDowngraded(track, locales.CodecName(from), locales.CodecName(to)) + detail(reason), ActivityWarn, true
			}
			return locales.ActivityTrackCodecFallbackTo(track, locales.CodecName(from), locales.CodecName(to)) + detail(reason), ActivityInfo, true
		}
		return locales.ActivityTrackCodecFallback(track) + detail(FriendlyDownloadError(e.Message)), ActivityWarn, true
	case domain.EventCodecFailed:
		// A codec attempt isn't a track outcome. The fallback or terminal
		// item event carries the reason, even when other tracks interleave.
		if e.ItemID != "" {
			return "", 0, false
		}
		return locales.ActivityTrackPhaseFailed(track, strings.ToUpper(e.Phase)) + detail(FriendlyDownloadError(e.Message)), ActivityWarn, true
	case domain.EventALACRepaired:
		switch it.RemoteStage {
		case "attempting":
			return locales.ActivityTrackALACRemoteAttempting(track), ActivityInfo, true
		case "failed":
			line := locales.ActivityTrackALACRemoteFailed(track) + detail(cleanALACRepairError(firstNonEmpty(it.Error, it.Reason, e.Message)))
			if it.DurationMS > 0 {
				line += fmt.Sprintf(" · %.1fs", float64(it.DurationMS)/1000.0)
			}
			return line, ActivityFailed, true
		case "no_match":
			line := locales.ActivityTrackALACRemoteNoMatch(track)
			if it.DurationMS > 0 {
				line += fmt.Sprintf(" · %.1fs", float64(it.DurationMS)/1000.0)
			}
			return line, ActivityWarn, true
		}
		dmg := &domain.ALACDamage{
			PatchedPackets:         it.PatchedPackets,
			DamagedEscapeFrames:    it.DamagedEscapeFrames,
			InvisibleDamagedFrames: it.InvisibleDamagedFrames,
			Concealed:              it.Concealed,
			RemoteRepaired:         it.RemoteRepaired,
			FrameIndices:           it.FrameIndices,
			SamplesPerFrame:        it.SamplesPerFrame,
		}
		if it.RemoteRepaired {
			n := dmg.AffectedFrames()
			if n <= 0 {
				n = len(dmg.FrameIndices)
			}
			where := formatALACDamageWhere(dmg, it.Rate)
			var line string
			if where != "" {
				line = locales.ActivityTrackALACRemoteRepaired(track, strconv.Itoa(n), where)
			} else {
				line = locales.ActivityTrackALACRemoteRepairedPlain(track, strconv.Itoa(n))
			}
			if it.DurationMS > 0 {
				line += fmt.Sprintf(" · %.1fs", float64(it.DurationMS)/1000.0)
			}
			return line, ActivityDone, true
		}
		if dmg.HasEscapeDamage() {
			where := formatALACDamageWhere(dmg, it.Rate)
			if where != "" {
				switch {
				case dmg.Concealed:
					return locales.ActivityTrackALACDamagedConcealed(track, dmg.DamagedEscapeFrames, where), ActivityWarn, true
				case dmg.Untouched():
					return locales.ActivityTrackALACDamagedUntouched(track, dmg.DamagedEscapeFrames, where), ActivityWarn, true
				default:
					return locales.ActivityTrackALACDamaged(track, dmg.DamagedEscapeFrames, where), ActivityWarn, true
				}
			}
			return track + ": " + dmg.Summary(it.Rate), ActivityWarn, true
		}
		if dmg.HasDamage() {
			where := formatALACDamageWhere(dmg, it.Rate)
			if where != "" {
				return locales.ActivityTrackALACPatched(track, dmg.PatchedPackets, where), ActivityWarn, true
			}
			return locales.ActivityTrackALACRepaired(track) + detail(e.Message), ActivityWarn, true
		}
		return locales.ActivityTrackALACRepaired(track) + detail(e.Message), ActivityWarn, true
	case domain.EventIntegrityOverruled:
		return locales.ActivityTrackIntegrityOverruled(track), ActivityInfo, true
	case domain.EventOperationRetry:
		target := ""
		if e.ItemID != "" {
			target = track
		}
		raw := firstNonEmpty(it.Error, stripAttemptPrefix(e.Message))
		return locales.ActivityRetryingAttempt(target, it.Attempt, it.MaxAttempts) + detail(FriendlyDownloadError(raw)), ActivityWarn, true
	case domain.EventOperationExhausted:
		// Download/decrypt exhaust only the current codec's retry budget; cover
		// enrichment failure is non-fatal and already emits its own
		// EventStandaloneCoverFailed warning instead of failing the track.
		if e.ItemID != "" && (it.Operation == "download" || it.Operation == "decrypt" || it.Operation == "cover") {
			return "", 0, false
		}
		raw := firstNonEmpty(it.Error, stripAttemptPrefix(e.Message))
		if e.ItemID == "" {
			return locales.ActivityGaveUpJob() + detail(FriendlyDownloadError(raw)), ActivityFailed, true
		}
		return locales.ActivityTrackGaveUp(track) + detail(FriendlyDownloadError(raw)), ActivityFailed, true
	case domain.EventOperationRecovered:
		return locales.ActivityTrackRecovered(track), ActivityInfo, true
	case domain.EventLoadBalanced:
		if text := describeLoadBalanced(e); text != "" {
			return text, ActivityInfo, true
		}
		if msg := strings.TrimSpace(e.Message); msg != "" {
			return msg, ActivityInfo, true
		}
		return "", 0, false
	case domain.EventHookStarted:
		return locales.ActivityHookStarted(e.Phase), ActivityInfo, true
	case domain.EventHookSucceeded:
		return locales.ActivityHookFinished(e.Phase) + detail(e.Message), ActivityDone, true
	case domain.EventHookNotice:
		var notice struct {
			Level string `json:"level"`
		}
		_ = json.Unmarshal(e.Payload, &notice)
		kind := ActivityInfo
		if notice.Level == "warn" {
			kind = ActivityWarn
		}
		text := e.Phase + detail(e.Message)
		for _, item := range j.Items {
			if e.ItemID != "" && item.ID == e.ItemID && item.Index > 0 {
				text = locales.ActivityTrackNum(item.Index) + " · " + text
				break
			}
		}
		return text, kind, true
	case domain.EventHookFailed:
		return locales.ActivityHookFailed(e.Phase) + detail(FriendlyDownloadError(e.Message)), ActivityFailed, true
	case domain.EventJobFinished:
		return locales.ActivityFinished(), ActivityDone, true
	case domain.EventJobFailed:
		return locales.ActivityFailed() + detail(FriendlyDownloadError(firstNonEmpty(e.Message, j.Error))), ActivityFailed, true
	case domain.EventJobCancelled:
		return locales.ActivityCancelled(), ActivityWarn, true
	}
	return "", 0, false
}

type loadBalancedPayload struct {
	Mode                string         `json:"mode"`
	TargetRegion        string         `json:"target_region"`
	PeerRegion          string         `json:"peer_region"`
	SameRegionAccounts  int            `json:"same_region_accounts"`
	PrimaryRequests     int            `json:"primary_requests"`
	CrossRegionRequests int            `json:"cross_region_requests"`
	PeerCounts          map[string]int `json:"peer_counts"`
}

func describeLoadBalanced(e domain.Event) string {
	var p loadBalancedPayload
	if len(e.Payload) > 0 {
		_ = json.Unmarshal(e.Payload, &p)
	}
	mode := p.Mode
	if mode == "" {
		mode = e.Phase
	}
	reg := strings.ToUpper(strings.TrimSpace(p.TargetRegion))
	switch mode {
	case "same_region":
		if reg != "" && p.SameRegionAccounts >= 2 {
			return locales.ActivityLoadBalancedSameRegion(p.SameRegionAccounts, reg)
		}
	case "cross_region":
		peer := strings.ToUpper(strings.TrimSpace(p.PeerRegion))
		if reg != "" && peer != "" {
			return locales.ActivityLoadBalancedCrossRegion(reg, peer)
		}
	case "summary":
		peers := formatPeerRegionSummary(p.PeerCounts)
		switch {
		case p.SameRegionAccounts >= 2 && p.CrossRegionRequests > 0 && reg != "" && peers != "":
			return locales.ActivityLoadBalancedSummaryMixed(reg, p.SameRegionAccounts, p.PrimaryRequests, peers)
		case p.CrossRegionRequests > 0 && reg != "" && peers != "":
			return locales.ActivityLoadBalancedSummaryCross(reg, p.PrimaryRequests, peers)
		case p.SameRegionAccounts >= 2 && reg != "":
			return locales.ActivityLoadBalancedSummarySame(p.PrimaryRequests, p.SameRegionAccounts, reg)
		}
	}
	return ""
}

func formatPeerRegionSummary(m map[string]int) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, strings.ToUpper(strings.TrimSpace(k))+" "+strconv.Itoa(m[k]))
	}
	return strings.Join(parts, " · ")
}

func formatALACDamageWhere(dmg *domain.ALACDamage, sampleRate int) string {
	if ts := dmg.Timestamps(sampleRate, 4); len(ts) > 0 {
		out := strings.Join(ts, ", ")
		if extra := dmg.AffectedFrames() - len(ts); extra > 0 {
			out += " +" + strconv.Itoa(extra)
		}
		return out
	}
	if len(dmg.FrameIndices) > 0 {
		limit := min(len(dmg.FrameIndices), 4)
		parts := make([]string, limit)
		for i := 0; i < limit; i++ {
			parts[i] = "#" + strconv.Itoa(dmg.FrameIndices[i])
		}
		out := strings.Join(parts, ", ")
		if extra := dmg.AffectedFrames() - limit; extra > 0 {
			out += " +" + strconv.Itoa(extra)
		}
		return out
	}
	return ""
}

func cleanALACRepairError(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, prefix := range []string{"alacrepair:", "ALACREPAIR:"} {
		s = strings.TrimSpace(strings.TrimPrefix(s, prefix))
	}
	return s
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// matchQuery reports whether the job's title, artist, curator or link
// contains q, ignoring case.
func matchQuery(j *Job, q string) bool {
	q = strings.TrimSpace(q)
	if q == "" {
		return true
	}
	q = strings.ToLower(q)
	for _, s := range []string{j.Title, j.ArtistName, j.CuratorName, j.Input} {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	return false
}
