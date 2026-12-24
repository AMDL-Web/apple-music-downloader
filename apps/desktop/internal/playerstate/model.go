// Package playerstate holds the shared UI and playback session model.
package playerstate

import (
	"time"

	"github.com/SyngUp/amcore-hiro-go/player"
	"github.com/SyngUp/amcore-hiro-go/player/spatial"
)

// SpectrumBands is the number of audio frequency bands reported by the player engine.
const SpectrumBands = player.Bands

// Origin identifies the Apple Music container a queue or track is played from.
type Origin struct {
	Kind      string
	ID        string
	CatalogID string
	Version   string
}

type Start struct {
	IDs   []string
	Index int
	Order []int // optional display order (occurrence indices); nil rebuilds from Shuffle
	// StreamOverrides stores explicit in-player stream choices by queue
	// occurrence. An absent entry means that AudioPreferences.Stream remains
	// the default for that occurrence.
	StreamOverrides map[int]StreamSwitch
	// PreferredStream is the queue-level quality preference selected in-player.
	// It is separate from the settings default and survives restore.
	PreferredStream StreamSwitch
	Position        time.Duration // optional initial resume position for the starting track
	// SyncAnchor, when live (!At.IsZero()), synchronizes initial playback to a
	// monotonic wall-clock moment (Offset + now.Sub(At)) right up to audio start.
	SyncAnchor   player.SyncAnchor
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
	SpatialLayout                                 string
	HeadTracking                                  bool
	Cached                                        bool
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

// SpatialControl binds the live spatial audio engine to the interactive 3D stage.
// All callbacks are safe to invoke from the UI thread without queueing behind
// transport commands.
type SpatialControl struct {
	Scene              func() (spatial.SceneSnapshot, bool)
	SetInteractive     func(bool)
	SetOrientation     func(spatial.Orientation) error
	HeadOrientation    func() spatial.Orientation
	SetObjectMix       func(spatial.ObjectMix)
	ObjectMix          func() spatial.ObjectMix
	SetTuning          func(spatial.Tuning) error
	Tuning             func() spatial.Tuning
	SetBinaural        func(spatial.BinauralOptions) error
	Binaural           func() spatial.BinauralOptions
	HeadTrackSupported func() bool
	HeadTrackActive    func() bool
	SetHeadTracking    func(bool) error
	RecenterHead       func()
}

// SpectrumControl binds the live audio engine's lazy FFT spectrum capture to
// lightweight visualizers such as the macOS notch player. Calling SetActive(false)
// disables audio chunk capture so hidden visualizers pay zero CPU/memory cost.
type SpectrumControl struct {
	Levels    func() ([SpectrumBands]float32, bool)
	SetActive func(bool)
}

type Status struct {
	Activity          *Activity // sent alone, in playback order
	SeekTarget        *SeekTarget
	Spatial           *SpatialControl
	Spectrum          *SpectrumControl
	SelectionID       uint64
	ID                string
	Index             int
	Order             []int  // original queue indices, sent only on changes
	PrefetchID        string // successor admitted by the audio engine
	Playing           bool
	Loading           bool
	Starved           bool
	Buffered          float64
	Ended             bool
	Failure           string
	FailureDetail     string // closed-set diagnostic class for logs, never shown verbatim in UI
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
