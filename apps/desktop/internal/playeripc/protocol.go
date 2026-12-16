// Package playeripc is the wire contract between two independent executables.
// Neither binary should need the other's database or audio dependencies.
package playeripc

import "time"

// Protocol is exchanged before sending any library paths or stream access.
const Protocol = 2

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
}

type Command struct {
	Action      string
	Value       float64
	Preferences *AudioPreferences `json:",omitempty"`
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
	Quality, Fallback                             string
}

type Status struct {
	Protocol          int
	ID                string
	Index             int
	Order             []int `json:",omitempty"` // original queue indices, sent only on changes
	Playing           bool
	Loading           bool
	Ended             bool
	Failure           string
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
