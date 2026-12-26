package domain

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzParseALACDamageAndTimestamps(f *testing.F) {
	f.Add(`{"patched_packets":2,"damaged_escape_frames":2,"frame_indices":[1,124],"samples_per_frame":4096}`, 96000, 5)
	f.Add(`{"patched_packets":0,"damaged_escape_frames":1,"invisible_damaged_frames":1,"frame_indices":[10]}`, 44100, 0)
	f.Add(`{"patched_packets":1,"damaged_escape_frames":1,"concealed":true,"frame_indices":[50,100]}`, 48000, 1)
	f.Add(`{"patched_packets":0,"damaged_escape_frames":2,"remote_repaired":true,"repaired_at":"2026-12-25T00:00:00Z","repaired_via":"repair.amdl.dev"}`, 44100, 5)
	f.Add(`{"patched_packets":0,"damaged_escape_frames":0}`, 44100, 5)
	f.Add(`{"patched_packets":1,"frame_indices":[-1,0,2147483647]}`, 1, -1)
	f.Add(`{bad`, 44100, 5)
	f.Add(``, 44100, 5)

	f.Fuzz(func(t *testing.T, raw string, sampleRate, limit int) {
		if len(raw) > 16<<10 {
			raw = raw[:16<<10]
		}
		d := ParseALACDamage(raw)
		if d == nil {
			return
		}
		if !d.HasRecord() {
			t.Fatalf("ParseALACDamage(%q) returned non-nil without HasRecord()", raw)
		}
		if d.IsRemoteRepaired() && d.HasDamage() {
			t.Fatalf("IsRemoteRepaired and HasDamage both true: %+v", d)
		}
		col := d.MarshalColumn()
		if col == "" {
			t.Fatalf("MarshalColumn returned empty for valid record %+v", d)
		}
		again := ParseALACDamage(col)
		if again == nil || !reflect.DeepEqual(d, again) {
			t.Fatalf("ALACDamage round-trip mismatch:\norig =%+v\nagain=%+v", d, again)
		}
		cp := d.Clone()
		if !reflect.DeepEqual(d, cp) {
			t.Fatalf("ALACDamage.Clone mismatch")
		}
		if len(cp.FrameIndices) > 0 {
			orig := d.FrameIndices[0]
			cp.FrameIndices[0] = orig ^ 0x5555
			if d.FrameIndices[0] != orig {
				t.Fatalf("ALACDamage.Clone aliased FrameIndices")
			}
		}

		// Bound slice length before formatting so a crafted huge JSON array can't slow fuzzing.
		if len(d.FrameIndices) <= 256 {
			ts := d.Timestamps(sampleRate, limit)
			if sampleRate <= 0 && len(ts) != 0 {
				t.Fatalf("Timestamps(%d, %d) returned %v, want empty", sampleRate, limit, ts)
			}
			if limit > 0 && len(ts) > limit {
				t.Fatalf("Timestamps(%d, %d) returned %d entries > limit", sampleRate, limit, len(ts))
			}
			_ = d.Summary(sampleRate)
		}
	})
}

func FuzzCodecFallbackAndDomainParsers(f *testing.F) {
	f.Add("ALAC", "aac", "codec alac unavailable\nsecond line", `{"requested_codec":"alac","actual_codec":"aac","reason":"missing"}`, "album:1440857781", "albums", "completed", "manual", "all", `{"id":"j1","status":"queued","queue_order":5,"resource":{"kind":"album","id":"123"}}`)
	f.Add("ec3", "alac", strings.Repeat("歌", 100), `{"requested_codec":"alac","actual_codec":"alac"}`, "all", "music-videos", "running", "library_sync", "singles", `{"id":"j2","status":"completed","queue_order":5}`)
	f.Add("2160p", "1080p", strings.Repeat("x", 300), "", "playlist:pl.abc", "playlists", "invalid", "reset", "", `{bad`)
	f.Add("alac", "alac", "same", "{bad", "album:", "invalid", "", "", "bad", `{}`)

	f.Fuzz(func(t *testing.T, req, act, reason, fallbackJSON, scopeRaw, kindPlural, statusRaw, sourceRaw, includeRaw, jobJSON string) {
		if len(reason) > 4096 {
			reason = reason[:4096]
		}
		if len(fallbackJSON) > 8192 {
			fallbackJSON = fallbackJSON[:8192]
		}
		if len(jobJSON) > 16<<10 {
			jobJSON = jobJSON[:16<<10]
		}

		// 1. NewCodecFallback + MarshalColumn + ParseCodecFallback invariants.
		if fb := NewCodecFallback(req, act, reason); fb != nil {
			if !fb.HasFallback() {
				t.Fatalf("NewCodecFallback(%q, %q) returned !HasFallback()", req, act)
			}
			if fb.RequestedCodec == fb.ActualCodec {
				t.Fatalf("NewCodecFallback returned equal codecs %q", fb.RequestedCodec)
			}
			if strings.ContainsAny(fb.Reason, "\r\n") {
				t.Fatalf("NewCodecFallback kept newline in Reason %q", fb.Reason)
			}
			if utf8.ValidString(reason) && !utf8.ValidString(fb.Reason) {
				t.Fatalf("NewCodecFallback broke UTF-8 in Reason: %q", fb.Reason)
			}
			if len(fb.Reason) > maxCodecFallbackReasonBytes {
				t.Fatalf("NewCodecFallback Reason len=%d > max %d: %q", len(fb.Reason), maxCodecFallbackReasonBytes, fb.Reason)
			}
			raw := fb.MarshalColumn()
			if raw == "" {
				t.Fatalf("MarshalColumn returned empty for %+v", fb)
			}
			parsed := ParseCodecFallback(raw)
			if parsed == nil {
				t.Fatalf("ParseCodecFallback(MarshalColumn()) returned nil for %+v", fb)
			}
			if utf8.ValidString(req) && utf8.ValidString(act) && utf8.ValidString(reason) && !reflect.DeepEqual(fb, parsed) {
				t.Fatalf("CodecFallback round-trip mismatch:\norig  =%+v\nparsed=%+v", fb, parsed)
			}
			// After one JSON round-trip (which normalizes invalid UTF-8 to U+FFFD),
			// a second round-trip must always be strictly identical.
			if parsed2 := ParseCodecFallback(parsed.MarshalColumn()); parsed2 == nil || !reflect.DeepEqual(parsed, parsed2) {
				t.Fatalf("CodecFallback second round-trip mismatch:\nparsed =%+v\nparsed2=%+v", parsed, parsed2)
			}
			if fb.Summary() == "" {
				t.Fatalf("CodecFallback.Summary() returned empty for %+v", fb)
			}
		}
		if parsed := ParseCodecFallback(fallbackJSON); parsed != nil {
			if !parsed.HasFallback() {
				t.Fatalf("ParseCodecFallback(%q) returned !HasFallback()", fallbackJSON)
			}
			if again := ParseCodecFallback(parsed.MarshalColumn()); again == nil || !reflect.DeepEqual(parsed, again) {
				t.Fatalf("ParseCodecFallback round-trip mismatch")
			}
		}

		// 2. CheckScope parser invariants.
		if sc, ok := ParseCheckScope(scopeRaw); ok {
			ref, hasRef := sc.Resource()
			if sc.IsAll() {
				if hasRef {
					t.Fatalf("CheckScopeAll reported Resource()=%+v", ref)
				}
			} else {
				if !hasRef || !ref.Valid() {
					t.Fatalf("ParseCheckScope(%q) non-all had invalid Resource()", scopeRaw)
				}
				if NewCheckScope(&ref) != sc {
					t.Fatalf("NewCheckScope(%+v) != %q", ref, sc)
				}
			}
		}

		// 3. Enum parsers round-trip.
		if k, ok := ParseResourceKindPlural(kindPlural); ok && k.Plural() != kindPlural {
			t.Fatalf("ParseResourceKindPlural(%q).Plural() = %q", kindPlural, k.Plural())
		}
		if st, ok := ParseJobStatus(statusRaw); ok {
			_ = st.IsTerminal()
		}
		_, _ = ParseRecordState(statusRaw)
		_, _ = ParseRecordSource(sourceRaw)
		_, _ = ParseRunTrigger(sourceRaw)
		if inc, ok := ParseArtistInclude(includeRaw); ok {
			if !ValidArtistInclude(inc) {
				t.Fatalf("ParseArtistInclude(%q) = %q failed ValidArtistInclude", includeRaw, inc)
			}
			if inc2, ok2 := ParseArtistInclude(inc); !ok2 || inc2 != inc {
				t.Fatalf("ParseArtistInclude not idempotent: %q -> %q", includeRaw, inc)
			}
			_ = ArtistSectionLabel(inc)
		}

		// 4. Job JSON unmarshal/marshal invariants.
		var job Job
		if err := json.Unmarshal([]byte(jobJSON), &job); err == nil {
			out, err := json.Marshal(job)
			if err != nil {
				t.Fatalf("Job.MarshalJSON failed: %v", err)
			}
			if job.Status != JobQueued {
				var m map[string]any
				if json.Unmarshal(out, &m) == nil {
					if _, hasOrder := m["queue_order"]; hasOrder {
						t.Fatalf("Job.MarshalJSON emitted queue_order for non-queued status %q", job.Status)
					}
				}
			}
		}
	})
}

func TestCodecFallbackReasonRespectsByteCapAndUTF8(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{
		strings.Repeat("x", 300),
		strings.Repeat("歌", 100),
		strings.Repeat("a", 236) + "歌歌",
	} {
		fb := NewCodecFallback("alac", "aac", reason)
		if fb == nil {
			t.Fatalf("NewCodecFallback returned nil")
		}
		if len(fb.Reason) > maxCodecFallbackReasonBytes {
			t.Errorf("Reason len=%d > max %d: %q", len(fb.Reason), maxCodecFallbackReasonBytes, fb.Reason)
		}
		if !utf8.ValidString(fb.Reason) {
			t.Errorf("Reason invalid UTF-8: %q", fb.Reason)
		}
		if !strings.HasSuffix(fb.Reason, "…") {
			t.Errorf("Reason missing ellipsis suffix: %q", fb.Reason)
		}
	}
}

func TestParseALACDamageNormalizesEmptySlices(t *testing.T) {
	t.Parallel()
	d := ParseALACDamage(`{"damaged_escape_frames":1,"frame_indices":[],"damaged_frames":[]}`)
	if d == nil {
		t.Fatal("ParseALACDamage returned nil")
	}
	again := ParseALACDamage(d.MarshalColumn())
	if !reflect.DeepEqual(d, again) {
		t.Fatalf("round-trip mismatch:\nd    =%+v\nagain=%+v", d, again)
	}
}
