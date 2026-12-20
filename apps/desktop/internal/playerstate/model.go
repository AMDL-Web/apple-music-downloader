// Package playerstate holds the shared UI and playback session model.
package playerstate

import "time"

// Origin identifies the Apple Music container a queue or track is played from.
type Origin struct {
	Kind      string
	ID        string
	CatalogID string
	Version   string
}

type Start struct {
	IDs          []string
	Index        int
	Order        []int         // optional display order (occurrence indices); nil rebuilds from Shuffle
	Position     time.Duration // optional initial resume position for the starting track
	Files        map[string][]string
	FileBitrates map[string]int // encoded bits per second, by completed file
	Cache        string
	Volume       float64
	AudioPreferences
	Shuffle    bool
	Repeat     int
	Origin     Origin
	Account    string
	Storefront string
}

type Command struct {
	Action       string
	Value        float64
	SelectionID  uint64 // acknowledge manual jumps independently of song IDs
	SeekToken    uint64 // discard a queued seek if playback has advanced
	Preferences  *AudioPreferences
	StreamSwitch *StreamSwitch
	SwitchID     uint64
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
	Bitrate                                       int
	BitDepth, SampleRate, MixerRate, HardwareRate int
	LocalIndex                                    int
	Quality, Fallback                             string
}

// Activity is a discrete SDK playback event, never a progress sample.
// Only the host can associate it with a signed-in account.
type Activity struct {
	Kind, ID                 string
	Account, Storefront      string
	Position, From, Duration time.Duration
	Reason, Repeat           int
	Shuffle, Resumed         bool
	Origin                   Origin
}

// SeekTarget belongs to one local engine activation. Drag hints bypass the
// transport queue and never produce a status or a listening event.
type SeekTarget struct {
	Token   uint64
	Prepare func(time.Duration)
}

type Status struct {
	Activity          *Activity // sent alone, in playback order
	SeekTarget        *SeekTarget
	SelectionID       uint64
	ID                string
	Index             int
	Order             []int  // original queue indices, sent only on changes
	PrefetchID        string // successor admitted by the audio engine
	Playing           bool
	Loading           bool
	Ended             bool
	Failure           string
	SwitchID          uint64
	Switching         bool
	SwitchFailure     string // non-fatal; the original stream is still active
	Local             bool
	Codec             string
	Signal            Signal
	DeviceUnavailable bool
	Details           *Details
	Position          time.Duration
	Duration          time.Duration
	Volume            float64
	Shuffle           bool
	Repeat            int
}
