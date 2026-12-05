//go:build !darwin

package player

// SetsDeviceRate reports whether this platform supports matching the audio
// output device's sample rate to the playing track.
const SetsDeviceRate = false
