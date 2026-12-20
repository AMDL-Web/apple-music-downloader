package listening

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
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
	bitrates     sync.Map // bitrateKey -> encoded bits/s, scoped to this queue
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

// SignalPath identifies the active rendition but does not expose StreamInfo's
// encoded bitrate. Keep that fact at the two AudioStore entry points. A
// successor or a fallback can be prepared before the current track ends.
type bitrateKey struct{ song, quality string }

func (s *source) Download(ctx context.Context, id, ask string, info *player.StreamInfo, opts player.DownloadOptions) *player.Download {
	song := id[strings.LastIndexByte(id, '/')+1:]
	s.bitrates.Store(bitrateKey{song, info.Quality}, info.BitRate)
	return s.Cache.Download(ctx, id, ask, info, opts)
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
					info.BitRate = s.fileBitrates[path]
					s.bitrates.Store(bitrateKey{song, info.Quality}, info.BitRate)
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
				info.BitRate = s.fileBitrates[path]
				s.bitrates.Store(bitrateKey{song, info.Quality}, info.BitRate)
				return dl, info, true
			}
		}
	}
	dl, info, ok := s.Cache.Lookup(id, ask)
	if ok && info != nil {
		s.bitrates.Store(bitrateKey{song, info.Quality}, info.BitRate)
	}
	return dl, info, ok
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
