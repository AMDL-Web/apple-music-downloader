package domain

import (
	"encoding/json"
	"fmt"
	"strings"
)

// MaxALACDamageFrameIndices caps how many 1-based packet indices are stored in
// ALACDamage.FrameIndices and ALACDamage.DamagedFrames so a severely corrupted
// file cannot bloat SQLite rows, SSE payloads, or embedded tags while matching
// the cross-tool 50-frame cap (am-hook / Hiro / AMDL).
const MaxALACDamageFrameIndices = 50

// ALACDamagedFrame records one damaged or patched ALAC packet in ascending
// stream order. Index is 1-based (matching ALACDamage.FrameIndices); Verdict
// uses the cross-tool vocabulary ("noEnd", "hidden", or "oversize").
type ALACDamagedFrame struct {
	Index   int    `json:"index"`
	Verdict string `json:"verdict"`
}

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
	// DamagedFrames lists up to MaxALACDamageFrameIndices affected packets with
	// their 1-based index and per-frame verdict ("noEnd", "hidden", "oversize").
	DamagedFrames []ALACDamagedFrame `json:"damaged_frames,omitempty"`
	// TotalFrames is the total number of ALAC packets inspected in the track.
	TotalFrames int `json:"total_frames,omitempty"`
	// EscapeFrames is the total number of uncompressed ALAC escape frames
	// inspected (both undamaged and damaged).
	EscapeFrames int `json:"escape_frames,omitempty"`
	// OversizeFrames is the number of non-escape packets exceeding one raw PCM
	// frame buffer that required tail normalization.
	OversizeFrames int `json:"oversize_frames,omitempty"`
	// SamplesPerFrame is MaxSamplesPerFrame from the ALAC magic cookie
	// (typically 4096), used together with sample rate to estimate timestamps.
	SamplesPerFrame uint32 `json:"samples_per_frame,omitempty"`
	// PackagedAt is the UTC RFC 3339 creation timestamp from the source
	// moov/mvhd box when present.
	PackagedAt string `json:"packaged_at,omitempty"`
	// Packager is the software identifier from the source moov/udta/swre box
	// when present.
	Packager string `json:"packager,omitempty"`
	// RemoteRepaired reports that upstream ALAC escape-frame tail damage was
	// verified via v2 proof_sha256 and restored losslessly (retained when
	// download.alac_repair_remote_mark == "repaired").
	RemoteRepaired bool `json:"remote_repaired,omitempty"`
	// RepairedAt is the UTC RFC 3339 timestamp when remote lossless repair
	// succeeded.
	RepairedAt string `json:"repaired_at,omitempty"`
	// RepairedVia is the normalized host of the remote v2 repair endpoint that
	// verified and restored the track (e.g. "repair.amdl.dev"), when known.
	RepairedVia string `json:"repaired_via,omitempty"`
}

// IsRemoteRepaired reports whether d records a track whose upstream ALAC
// escape-frame tail damage was verified and restored losslessly via a remote
// v2 repair service.
func (d *ALACDamage) IsRemoteRepaired() bool {
	return d != nil && d.RemoteRepaired
}

// HasRecord reports whether d carries any persisted ALAC integrity record
// (either unrepaired damage or a verified remote lossless repair marker).
func (d *ALACDamage) HasRecord() bool {
	return d != nil && (d.DamagedEscapeFrames > 0 || d.PatchedPackets > 0 || d.RemoteRepaired)
}

// HasDamage reports whether d records any unrepaired damaged or patched ALAC
// frames. Returns false once RemoteRepaired is true.
func (d *ALACDamage) HasDamage() bool {
	return d != nil && !d.RemoteRepaired && (d.DamagedEscapeFrames > 0 || d.PatchedPackets > 0)
}

// HasEscapeDamage reports whether d records confirmed, unrepaired uncompressed
// escape-frame tail corruption (where upstream PCM samples were overwritten).
// Returns false once RemoteRepaired is true.
func (d *ALACDamage) HasEscapeDamage() bool {
	return d != nil && !d.RemoteRepaired && d.DamagedEscapeFrames > 0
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
	if len(d.DamagedFrames) > 0 {
		cp.DamagedFrames = append([]ALACDamagedFrame(nil), d.DamagedFrames...)
	}
	return &cp
}

// MarshalColumn encodes d as a compact JSON string for SQLite storage, or ""
// when d records no damage or repair marker.
func (d *ALACDamage) MarshalColumn() string {
	if !d.HasRecord() {
		return ""
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return ""
	}
	return string(raw)
}

// ParseALACDamage decodes a SQLite JSON column produced by MarshalColumn,
// returning nil for empty or record-free values.
func ParseALACDamage(raw string) *ALACDamage {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var d ALACDamage
	if err := json.Unmarshal([]byte(raw), &d); err != nil || !d.HasRecord() {
		return nil
	}
	if len(d.FrameIndices) == 0 {
		d.FrameIndices = nil
	}
	if len(d.DamagedFrames) == 0 {
		d.DamagedFrames = nil
	}
	return &d
}

// Timestamps returns up to limit human-readable track timestamps ("m:ss.d")
// pointing to the end of each damaged frame (where the overwritten last sample
// sits). Returns nil when sampleRate <= 0 or no frame indices are recorded.
func (d *ALACDamage) Timestamps(sampleRate, limit int) []string {
	if d == nil {
		return nil
	}
	return formatALACDamageTimestamps(d.FrameIndices, d.SamplesPerFrame, sampleRate, limit)
}

// Summary returns a concise, human-readable English description of the damage
// suitable for event messages, logs, and CLI output.
func (d *ALACDamage) Summary(sampleRate int) string {
	if d.IsRemoteRepaired() {
		n := d.AffectedFrames()
		if n <= 0 {
			return "ALAC escape-frame tail damage restored losslessly (v2 verified)"
		}
		noun := "frames"
		if n == 1 {
			noun = "frame"
		}
		return fmt.Sprintf("%d ALAC escape %s restored losslessly (v2 verified)", n, noun)
	}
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
