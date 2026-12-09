package domain

import (
	"encoding/json"
	"fmt"
	"strings"
)

// MaxALACDamageFrameIndices caps how many 1-based packet indices are stored in
// ALACDamage.FrameIndices so a severely corrupted file cannot bloat SQLite rows
// or SSE payloads while still capturing all indices of real Apple Music tracks
// (which typically exhibit 1-10 damaged escape frames).
const MaxALACDamageFrameIndices = 32

// ALACDamage records Apple Music server-side ALAC escape-frame tail corruption
// detected while inspecting or normalizing a downloaded ALAC track.
//
// Writing the missing 3-bit TYPE_END (0b111) terminator and zeroing trailing
// pad bits restores decodability for strict decoders (such as FFmpeg and
// foobar2000), but the last 4 bytes of each affected escape frame (carrying 23
// bits of the final stereo PCM sample) were overwritten upstream before
// distribution and cannot be recovered from Apple's stream.
type ALACDamage struct {
	// PatchedPackets is the total number of ALAC packets whose terminator or
	// trailing pad bits were normalized.
	PatchedPackets int `json:"patched_packets"`
	// DamagedEscapeFrames is the number of uncompressed escape frames whose
	// tail failed strict canonical checks (missing TYPE_END or non-zero pad
	// bits).
	DamagedEscapeFrames int `json:"damaged_escape_frames"`
	// InvisibleDamagedFrames is the subset of DamagedEscapeFrames whose
	// overwritten tail still left 0b111 in the TYPE_END slot with non-zero pad
	// bits (passing FFmpeg and naive END-tag checks silently).
	InvisibleDamagedFrames int `json:"invisible_damaged_frames,omitempty"`
	// Concealed reports whether opt-in two-sided AR24 single-sample error
	// concealment smoothed the overwritten escape-frame tail samples to
	// suppress audible clicks. The file is still not bit-perfect lossless.
	Concealed bool `json:"concealed,omitempty"`
	// FrameIndices lists up to MaxALACDamageFrameIndices 1-based packet indices
	// of affected frames in ascending order.
	FrameIndices []int `json:"frame_indices,omitempty"`
	// SamplesPerFrame is MaxSamplesPerFrame from the ALAC magic cookie
	// (typically 4096), used together with sample rate to estimate timestamps.
	SamplesPerFrame uint32 `json:"samples_per_frame,omitempty"`
}

// HasDamage reports whether d records any damaged or patched ALAC frames.
func (d *ALACDamage) HasDamage() bool {
	return d != nil && (d.DamagedEscapeFrames > 0 || d.PatchedPackets > 0)
}

// HasEscapeDamage reports whether d records confirmed uncompressed escape-frame
// tail corruption (where upstream PCM samples were overwritten), as opposed to
// terminator-only repairs or legacy migrated rows with unconfirmed packet type.
func (d *ALACDamage) HasEscapeDamage() bool {
	return d != nil && d.DamagedEscapeFrames > 0
}

// Untouched reports whether upstream escape-frame damage was detected and
// recorded without modifying any ALAC packet bytes (alac_escape_repair=none).
func (d *ALACDamage) Untouched() bool {
	return d.HasEscapeDamage() && !d.Concealed && d.PatchedPackets == 0
}

// AffectedFrames returns the number of upstream-damaged escape frames when
// known, falling back to PatchedPackets for non-escape or legacy-migrated rows.
func (d *ALACDamage) AffectedFrames() int {
	if d == nil {
		return 0
	}
	if d.DamagedEscapeFrames > 0 {
		return d.DamagedEscapeFrames
	}
	return d.PatchedPackets
}

// Clone returns a deep copy of d, or nil when d is nil.
func (d *ALACDamage) Clone() *ALACDamage {
	if d == nil {
		return nil
	}
	cp := *d
	if len(d.FrameIndices) > 0 {
		cp.FrameIndices = append([]int(nil), d.FrameIndices...)
	}
	return &cp
}

// MarshalColumn encodes d as a compact JSON string for SQLite storage, or ""
// when d records no damage.
func (d *ALACDamage) MarshalColumn() string {
	if !d.HasDamage() {
		return ""
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return ""
	}
	return string(raw)
}

// ParseALACDamage decodes a SQLite JSON column produced by MarshalColumn,
// returning nil for empty or damage-free values.
func ParseALACDamage(raw string) *ALACDamage {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var d ALACDamage
	if err := json.Unmarshal([]byte(raw), &d); err != nil || !d.HasDamage() {
		return nil
	}
	return &d
}

// Timestamps returns up to limit human-readable track timestamps ("m:ss.d")
// pointing to the end of each damaged frame (where the overwritten last sample
// sits). Returns nil when sampleRate <= 0 or no frame indices are recorded.
func (d *ALACDamage) Timestamps(sampleRate, limit int) []string {
	if d == nil || sampleRate <= 0 || len(d.FrameIndices) == 0 {
		return nil
	}
	spf := int64(d.SamplesPerFrame)
	if spf <= 0 {
		spf = 4096
	}
	n := len(d.FrameIndices)
	if limit > 0 && n > limit {
		n = limit
	}
	out := make([]string, 0, n)
	for _, idx := range d.FrameIndices[:n] {
		if idx <= 0 {
			continue
		}
		// Tenths of a second at the end of 1-based frame idx.
		tenths := (int64(idx)*spf*10 + int64(sampleRate)/2) / int64(sampleRate)
		mins := tenths / 600
		secs := (tenths % 600) / 10
		frac := tenths % 10
		out = append(out, fmt.Sprintf("%d:%02d.%d", mins, secs, frac))
	}
	return out
}

// Summary returns a concise, human-readable English description of the damage
// suitable for event messages, logs, and CLI output.
func (d *ALACDamage) Summary(sampleRate int) string {
	if !d.HasDamage() {
		return ""
	}
	n := d.AffectedFrames()
	var b strings.Builder
	if d.HasEscapeDamage() {
		noun := "frames"
		if n == 1 {
			noun = "frame"
		}
		fmt.Fprintf(&b, "%d ALAC escape %s damaged upstream", n, noun)
		if d.InvisibleDamagedFrames > 0 {
			fmt.Fprintf(&b, " (%d invisible to FFmpeg)", d.InvisibleDamagedFrames)
		}
	} else {
		noun := "packets"
		if n == 1 {
			noun = "packet"
		}
		fmt.Fprintf(&b, "%d ALAC %s patched", n, noun)
	}
	if ts := d.Timestamps(sampleRate, 5); len(ts) > 0 {
		b.WriteString(" at ")
		b.WriteString(strings.Join(ts, ", "))
		if n > len(ts) {
			fmt.Fprintf(&b, " (+%d more)", n-len(ts))
		}
	} else if len(d.FrameIndices) > 0 {
		limit := min(len(d.FrameIndices), 5)
		parts := make([]string, limit)
		for i := 0; i < limit; i++ {
			parts[i] = fmt.Sprintf("#%d", d.FrameIndices[i])
		}
		b.WriteString(" (frame ")
		b.WriteString(strings.Join(parts, ", "))
		if n > limit {
			fmt.Fprintf(&b, ", +%d more", n-limit)
		}
		b.WriteByte(')')
	}
	if d.HasEscapeDamage() {
		switch {
		case d.Concealed:
			b.WriteString(" — tail samples concealed via AR24 interpolation to suppress clicks; source tail samples lost (not bit-perfect lossless)")
		case d.Untouched():
			b.WriteString(" — kept untouched as configured; source tail samples lost (not bit-perfect lossless)")
		default:
			b.WriteString(" — END tags patched for decodability; source tail samples lost (not bit-perfect lossless)")
		}
	} else {
		b.WriteString(" — missing END tags repaired for decodability (source escape-frame damage unconfirmed)")
	}
	return b.String()
}
