package listening

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/playerstate"
)

const localQuality = "local"

var errNoAccount = errors.New("no active subscription account")

type streamOverride struct {
	song   string
	sw     playerstate.StreamSwitch
	strict bool
}

// source leaves resolution and account lifetime to the bound session.
// Even a prepared successor probes completed files before the audio cache.
type source struct {
	player.Session
	*player.Cache
	files        map[string][]string
	fileBitrates map[string]int
	override     atomic.Pointer[streamOverride]
	// preference is the transient quality selected for this playback session.
	// It never changes AudioPreferences and is cleared when a new session starts.
	preference atomic.Pointer[streamOverride]
}

func newSource(session player.Session, start Start) *source {
	return &source{
		Session: session, Cache: newAudioCache(start.Cache, start.CacheBytes()),
		files: start.Files, fileBitrates: start.FileBitrates,
	}
}

// A nil SDK cache always misses and downloads into memory. An empty
// directory, in contrast, would probe files in the working directory.
func newAudioCache(dir string, limit int64) *player.Cache {
	if dir == "" {
		return nil
	}
	return player.NewCache(dir, limit)
}

func (s *source) Lookup(id, ask string) (*player.Download, *player.StreamInfo, bool) {
	song := id[strings.LastIndexByte(id, '/')+1:]
	ov := s.override.Load()
	if ov == nil || ov.song != song {
		if pref := s.preference.Load(); pref != nil {
			copy := *pref
			copy.song = song
			ov = &copy
		}
	}
	return s.lookup(id, ask, ov)
}

// Each staging request has its own selection. A superseding switch or
// same-song prefetch must not change which copy the decoder is opening.
type selectedStore struct {
	*source
	target playerstate.StreamSwitch
}

func (s *selectedStore) Lookup(id, ask string) (*player.Download, *player.StreamInfo, bool) {
	return s.lookup(id, ask, &streamOverride{song: id[strings.LastIndexByte(id, '/')+1:], sw: s.target})
}

func (s *source) lookup(id, ask string, ov *streamOverride) (*player.Download, *player.StreamInfo, bool) {
	// Only streaming caches are quality- and policy-specific. A download
	// from this queue's library takes precedence under every online policy,
	// unless the listener explicitly chose an online stream (or a specific
	// local copy) for the current song.
	song := id[strings.LastIndexByte(id, '/')+1:]
	skipLocal := false
	if ov != nil && ov.song == song {
		if ov.sw.Slot == playerstate.SlotLocal {
			if files := s.files[song]; ov.sw.LocalIndex >= 0 && ov.sw.LocalIndex < len(files) {
				path := files[ov.sw.LocalIndex]
				if dl, info := openLocal(path); dl != nil {
					info.Quality = localQuality + "/" + strconv.Itoa(ov.sw.LocalIndex)
					if br := s.fileBitrates[path]; br > 0 {
						info.BitRate = br
					}
					return dl, info, true
				}
			}
		} else if playerstate.IsPlayableOnlineSlot(ov.sw.Slot) {
			skipLocal = true
		}
	}
	if !skipLocal {
		for i, path := range s.files[song] {
			if dl, info := openLocal(path); dl != nil {
				// SignalPath retains the quality key of this specific handle.
				// Keep a repeated song opening a different file independent.
				info.Quality = localQuality + "/" + strconv.Itoa(i)
				if br := s.fileBitrates[path]; br > 0 {
					info.BitRate = br
				}
				return dl, info, true
			}
		}
	}
	return s.Cache.Lookup(id, ask)
}

func openLocal(path string) (*player.Download, *player.StreamInfo) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	info, err := player.ProbeFile(f, fi.Size())
	if err != nil {
		f.Close()
		return nil, nil
	}
	dl, err := player.CachedFile(f)
	if err != nil {
		f.Close()
		return nil, nil
	}
	return dl, info
}
