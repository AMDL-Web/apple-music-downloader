// Package playeripc is the wire contract between two independent executables.
// Neither binary should need the other's database or audio dependencies.
package playeripc

import "time"

// Protocol is exchanged before sending any library paths or stream access.
const Protocol = 4

// Origin identifies the Apple Music container a queue or track is played from.
// It remains in the desktop host and is never serialized to amdl-player.
type Origin struct {
	Kind      string
	ID        string
	CatalogID string
	Version   string
}

type Start struct {
	IDs          []string
	Index        int
	Files        map[string][]string
	FileBitrates map[string]int `json:",omitempty"` // encoded bits per second, by completed file
	Base         string         // private, per-queue capability, never logged
	Scope        string         // opaque account/storefront hash
	Cache        string
	Volume       float64
	AudioPreferences
	Inspect string `json:",omitempty"` // one-shot settings request, no queue or library access
	Shuffle bool
	Repeat  int
	Origin  Origin `json:"-"`
}

type Command struct {
	Action       string
	Value        float64
	Preferences  *AudioPreferences `json:",omitempty"`
	StreamSwitch *StreamSwitch     `json:",omitempty"`
	SwitchID     uint64            `json:",omitempty"`
}

type Device struct {
	ID, Name string
}

type Details struct {
	Devices                 []Device
	CacheBytes              int64
	CacheError, DeviceError bool
}

// Signal contains measured values only. A zero rate is unknown.
type Signal struct {
	Bitrate                                       int `json:",omitempty"`
	BitDepth, SampleRate, MixerRate, HardwareRate int
	LocalIndex                                    int `json:",omitempty"`
	Quality, Fallback                             string
}

// Activity is a discrete SDK playback event, never a progress sample.
// Only the desktop process can associate it with a signed-in account.
type Activity struct {
	Kind, ID                 string
	Position, From, Duration time.Duration
	Reason, Repeat           int
	Shuffle, Resumed         bool
	Origin                   Origin `json:"-"`
}

type Status struct {
	Protocol          int
	Activity          *Activity `json:",omitempty"` // sent alone, in playback order
	ID                string
	Index             int
	Order             []int  `json:",omitempty"` // original queue indices, sent only on changes
	PrefetchID        string `json:",omitempty"` // successor admitted by the audio engine
	Playing           bool
	Loading           bool
	Ended             bool
	Failure           string
	SwitchID          uint64 `json:",omitempty"`
	Switching         bool   `json:",omitempty"`
	SwitchFailure     string `json:",omitempty"` // non-fatal; the original stream is still active
	Local             bool
	Codec             string
	Signal            Signal   `json:",omitzero"`
	DeviceUnavailable bool     `json:",omitempty"`
	Details           *Details `json:",omitempty"`
	Position          time.Duration
	Duration          time.Duration
	Volume            float64
	Shuffle           bool
	Repeat            int
}
