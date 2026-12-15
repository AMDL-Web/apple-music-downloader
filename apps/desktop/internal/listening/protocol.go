// Package listening is the native desktop's boundary with the optional
// player process. No decoder, output device or plugin loader lives in the UI.
package listening

import "time"

// Protocol is exchanged before sending any library paths or stream access.
const Protocol = 1

type Track struct {
	ID, Title, Artist, Album, Cover string
}

type Line struct {
	At   time.Duration
	Text string
}

type Start struct {
	IDs        []string
	Files      map[string][]string
	Base       string // private, per-queue capability, never logged
	Scope      string // opaque account/storefront hash
	Cache      string
	Volume     float64
	SoundCheck bool
	MatchRate  bool
	Shuffle    bool
	Repeat     int
}

type Command struct {
	Action string
	Value  float64
}

type Status struct {
	Protocol int
	ID       string
	Index    int
	Order    []string `json:",omitempty"` // sent only on changes
	Playing  bool
	Loading  bool
	Ended    bool
	Failure  string
	Local    bool
	Codec    string
	Position time.Duration
	Duration time.Duration
	Volume   float64
	Shuffle  bool
	Repeat   int
}
