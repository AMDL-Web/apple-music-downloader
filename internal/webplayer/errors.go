package webplayer

import "errors"

// ErrInvalidSongID reports an empty or malformed song identifier.
var ErrInvalidSongID = errors.New("webplayer: invalid song id")

// ResolveError wraps a playback resolution failure with an HTTP status and a
// normalized category matching the desktop player's failure taxonomy.
type ResolveError struct {
	Category string
	Status   int
	Err      error
}

func (e *ResolveError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "webplayer: " + e.Category
}

func (e *ResolveError) Unwrap() error { return e.Err }
