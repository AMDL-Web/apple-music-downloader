package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"amdl/internal/domain"
	"amdl/internal/flacprobe"
	"amdl/internal/hooks"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func (m *Manager) applyHookUpdates(ctx context.Context, job string, updates []hooks.FileUpdate) []hooks.Notice {
	items, err := m.store.ListItems(ctx, job)
	if err != nil {
		return []hooks.Notice{{Level: "warn", Message: err.Error()}}
	}
	eligible := map[string]domain.JobItem{}
	for _, it := range items {
		if job != "" && it.Status == domain.ItemCompleted {
			eligible[it.ID] = it
		}
	}
	var warnings []hooks.Notice
	changed := map[domain.ResourceRef]bool{}
	for _, u := range updates {
		before, ok := eligible[u.ItemID]
		if !ok {
			warnings = append(warnings, hooks.Notice{Level: "warn", ItemID: u.ItemID, Message: "File update requires a completed item in this job"})
			continue
		}
		item := before
		err := probeHookFile(ctx, &item, u)
		if err == nil {
			var ev domain.Event
			ev, err = m.store.ApplyHookFile(ctx, before, item, u.ALACDamage == "clear")
			if err == nil {
				delete(eligible, u.ItemID)
				m.hub.Publish(ev)
				changed[domain.ResourceRef{Kind: item.OwnerKind, ID: item.OwnerID}] = true
			}
		}
		if err != nil {
			warnings = append(warnings, hooks.Notice{Level: "warn", ItemID: u.ItemID, Message: "File update rejected: " + err.Error()})
		}
	}
	if len(changed) > 0 {
		for ref := range changed {
			m.recordChanged(ctx, ref.Kind, ref.ID)
		}
		m.hub.Invalidate(domain.StateDownloads, domain.StateLibrary, domain.StateStats)
	}
	return warnings
}

func probeHookFile(ctx context.Context, item *domain.JobItem, u hooks.FileUpdate) error {
	if u.ALACDamage != "" && u.ALACDamage != "clear" {
		return errors.New("invalid alac_damage")
	}
	switch u.LyricsStatus {
	case domain.LyricsPending:
	case domain.LyricsNone, domain.LyricsFailed, domain.LyricsFetched, domain.LyricsDisabled:
		item.LyricsStatus = u.LyricsStatus
	default:
		return errors.New("invalid lyrics_status")
	}
	if u.Path != "" {
		if !filepath.IsAbs(u.Path) {
			return errors.New("path must be absolute")
		}
		item.OutputPath = filepath.Clean(u.Path)
	}
	path := item.OutputPath
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(st, opened) {
		return errors.New("file replaced before probe")
	}
	size := opened.Size()
	var magic [4]byte
	if _, err := f.ReadAt(magic[:], 0); err != nil {
		return err
	}
	duration := float64(item.DurationMS) / 1000
	if string(magic[:]) == "fLaC" {
		info, err := flacprobe.Read(f, size)
		if err != nil {
			return err
		}
		item.Codec, item.BitDepth, item.SampleRate = "flac", info.BitsPerSample, info.SampleRate
		if info.TotalSamples > 0 {
			duration = float64(info.TotalSamples) / float64(info.SampleRate)
		}
	} else {
		info, err := ammp4.ProbeAudioInfo(f, size)
		if err != nil {
			return err
		}
		if u.ALACDamage == "clear" {
			if info.Codec != "alac" {
				return errors.New("expected ALAC or FLAC")
			}
			// VerifyMP4Layout also scans every ALAC packet, including escape tails.
			if err := ammp4.VerifyMP4Layout(ctx, f, size); err != nil {
				return err
			}
		}
		item.Codec, item.BitDepth, item.SampleRate = strings.ReplaceAll(info.Codec, "-", ""), info.BitDepth, info.SampleRate
		if item.Codec == "mp4a" {
			item.Codec = "aac"
		}
	}
	after, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(opened, after) || after.Size() != size || !after.ModTime().Equal(opened.ModTime()) {
		return errors.New("file changed during verification")
	}
	if u.ALACDamage == "clear" {
		item.ALACDamage = nil
	}
	item.FileSize = size
	item.Bitrate = 0
	if duration > 0 {
		item.Bitrate = int(float64(size) * 8 / duration)
	}
	item.QualityLabel = ""
	if item.BitDepth > 0 && item.SampleRate > 0 {
		item.QualityLabel = fmt.Sprintf("%d-bit/%g kHz", item.BitDepth, float64(item.SampleRate)/1000)
	}
	return ctx.Err()
}
