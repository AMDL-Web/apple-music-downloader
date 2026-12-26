package store

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"amdl/internal/domain"
)

func TestCodecAttemptsReportOnlyFallbackOrTerminalOutcome(t *testing.T) {
	t.Parallel()
	const reason = "decrypt and flatten media: amcore: Apple Music acquireWebPlaybackLicense rejected request (failureType 3062: You’ve Reached Your Device Limit)"
	item := domain.JobItem{ID: "track", Index: 124}
	var kinds []ActivityKind
	for _, e := range []domain.Event{
		{Type: domain.EventOperationExhausted, ItemID: item.ID, Phase: "aac", Payload: domain.MarshalEventPayload(item, map[string]any{"operation": "decrypt", "codec": "aac"})},
		{Type: domain.EventCodecFailed, ItemID: item.ID, Phase: "aac", Message: reason},
		{Type: domain.EventCodecFallback, ItemID: item.ID, Payload: domain.MarshalEventPayload(item, map[string]any{
			"requested_codec": "alac", "from_codec": "aac", "to_codec": "aac-classic", "reason": reason,
		})},
		{Type: domain.EventItemCompleted, ItemID: item.ID},
		{Type: domain.EventOperationExhausted, ItemID: "other", Phase: "alac", Payload: json.RawMessage(`{"operation":"download","codec":"alac"}`)},
		{Type: domain.EventOperationExhausted, ItemID: "other", Phase: "cover", Payload: json.RawMessage(`{"operation":"cover","error":"cdnhttp: cover 5000x5000 timed out"}`)},
		{Type: domain.EventCodecFailed, ItemID: "other", Phase: "alac"},
		{Type: domain.EventItemFailed, ItemID: "other"},
		{Type: domain.EventOperationExhausted, Phase: "resolve_tracks"},
	} {
		text, kind, ok := describe(&Job{}, e)
		if ok {
			kinds = append(kinds, kind)
		}
		if e.Type == domain.EventCodecFallback {
			if !strings.Contains(text, "3062") || !strings.Contains(text, "AAC Classic") {
				t.Errorf("fallback lost license failure or target codec: %q", text)
			}
			if strings.Contains(strings.ToLower(text), "device limit") || strings.Contains(text, "3058") {
				t.Errorf("license rejection misreported as an account device limit: %q", text)
			}
		}
	}
	if !slices.Equal(kinds, []ActivityKind{ActivityWarn, ActivityDone, ActivityFailed, ActivityFailed}) {
		t.Fatalf("unexpected activity kinds: %v", kinds)
	}
}

func TestDescribeALACRepairedEmitsWarningWithTrackAndTimestamps(t *testing.T) {
	t.Parallel()
	payload, err := json.Marshal(map[string]any{
		"index":                    1,
		"sample_rate":              48000,
		"patched_packets":          3,
		"damaged_escape_frames":    3,
		"invisible_damaged_frames": 1,
		"frame_indices":            []int{1831, 1858, 1977},
		"samples_per_frame":        4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	text, kind, ok := describe(&Job{}, domain.Event{
		ItemID:  "item-1",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: payload,
	})
	if !ok {
		t.Fatal("describe(EventALACRepaired) returned ok=false")
	}
	if kind != ActivityWarn {
		t.Fatalf("activity kind = %v, want ActivityWarn", kind)
	}
	for _, want := range []string{"1", "3", "2:36.2", "2:38.5", "2:48.7"} {
		if !strings.Contains(text, want) {
			t.Errorf("activity text = %q, missing %q", text, want)
		}
	}

	// Patched-only / legacy payloads without damaged_escape_frames must not
	// report confirmed source sample loss.
	legacyPayload, err := json.Marshal(map[string]any{
		"index":           2,
		"patched_packets": 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyText, legacyKind, legacyOK := describe(&Job{}, domain.Event{
		ItemID:  "item-2",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: legacyPayload,
	})
	if !legacyOK || legacyKind != ActivityWarn {
		t.Fatalf("legacy describe = (%v, %v), want (true, ActivityWarn)", legacyOK, legacyKind)
	}
	if strings.Contains(legacyText, "not lossless") || strings.Contains(legacyText, "not bit-perfect") || strings.Contains(legacyText, "escape frame damaged") {
		t.Errorf("legacy activity text = %q, must not claim confirmed escape-frame sample loss", legacyText)
	}

	// Untouched mode (alac_escape_repair=none: patched_packets=0, concealed=false)
	// must not claim that END tags were patched or concealed.
	untouchedPayload, err := json.Marshal(map[string]any{
		"index":                 1,
		"sample_rate":           44100,
		"patched_packets":       0,
		"damaged_escape_frames": 4,
		"frame_indices":         []int{997, 1252, 1253, 1879},
		"samples_per_frame":     4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	untouchedText, untouchedKind, untouchedOK := describe(&Job{}, domain.Event{
		ItemID:  "item-3",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: untouchedPayload,
	})

	// Verified remote lossless repair must render as ActivityDone (calm positive)
	// with timestamps and duration rather than a damage warning.
	remotePayload, err := json.Marshal(map[string]any{
		"index":                 1,
		"sample_rate":           44100,
		"remote_repaired":       true,
		"damaged_escape_frames": 4,
		"frame_indices":         []int{997, 1252, 1253, 1879},
		"samples_per_frame":     4096,
		"duration_ms":           2400,
	})
	if err != nil {
		t.Fatal(err)
	}
	remoteText, remoteKind, remoteOK := describe(&Job{}, domain.Event{
		ItemID:  "item-4",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: remotePayload,
	})
	if !remoteOK || remoteKind != ActivityDone {
		t.Fatalf("remote repaired describe = (%v, %v, %q), want (true, ActivityDone)", remoteOK, remoteKind, remoteText)
	}
	if !strings.Contains(remoteText, "4") || !strings.Contains(remoteText, "2.4s") {
		t.Errorf("remote repaired activity text = %q, want frame count and duration", remoteText)
	}

	// Remote repair attempt, failure, and no-match lifecycle stages must render
	// with clear distinct ActivityKind levels and preserve failure reasons.
	attemptPayload, _ := json.Marshal(map[string]any{
		"index":                 62,
		"remote_stage":          "attempting",
		"damaged_escape_frames": 2,
	})
	attemptText, attemptKind, attemptOK := describe(&Job{}, domain.Event{
		ItemID:  "item-62",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: attemptPayload,
	})
	if !attemptOK || attemptKind != ActivityInfo || !strings.Contains(attemptText, "62") {
		t.Fatalf("attempt describe = (%v, %v, %q), want (true, ActivityInfo, track 62)", attemptOK, attemptKind, attemptText)
	}

	failedPayload, _ := json.Marshal(map[string]any{
		"index":        62,
		"remote_stage": "failed",
		"error":        "alacrepair: remote HTTP 503: reference service temporarily unavailable",
		"duration_ms":  1519,
	})
	failedText, failedKind, failedOK := describe(&Job{}, domain.Event{
		ItemID:  "item-62",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: failedPayload,
	})
	if !failedOK || failedKind != ActivityFailed || !strings.Contains(failedText, "503") || !strings.Contains(failedText, "reference service") || strings.Contains(failedText, "Apple") || !strings.Contains(failedText, "1.5s") {
		t.Fatalf("failed describe = (%v, %v, %q), want (true, ActivityFailed, 503 + reference service + 1.5s without Apple misattribution)", failedOK, failedKind, failedText)
	}

	noMatchPayload, _ := json.Marshal(map[string]any{
		"index":        7,
		"remote_stage": "no_match",
		"status":       "not_found",
		"duration_ms":  640,
	})
	noMatchText, noMatchKind, noMatchOK := describe(&Job{}, domain.Event{
		ItemID:  "item-7",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: noMatchPayload,
	})
	if !noMatchOK || noMatchKind != ActivityWarn || !strings.Contains(noMatchText, "7") || !strings.Contains(noMatchText, "0.6s") {
		t.Fatalf("no_match describe = (%v, %v, %q), want (true, ActivityWarn, track 7 + 0.6s)", noMatchOK, noMatchKind, noMatchText)
	}
	if !untouchedOK || untouchedKind != ActivityWarn {
		t.Fatalf("untouched describe = (%v, %v), want (true, ActivityWarn)", untouchedOK, untouchedKind)
	}
	for _, want := range []string{"4", "1:32.6", "kept untouched"} {
		if !strings.Contains(untouchedText, want) {
			t.Errorf("untouched activity text = %q, missing %q", untouchedText, want)
		}
	}
	if strings.Contains(untouchedText, "patched") || strings.Contains(untouchedText, "AR24") {
		t.Errorf("untouched activity text = %q, must not claim patching or concealment", untouchedText)
	}
}

func TestDescribeCodecFallbackDistinguishesDowngradeAndLateral(t *testing.T) {
	t.Parallel()
	downPayload, err := json.Marshal(map[string]any{
		"index":           1,
		"from_codec":      "alac",
		"to_codec":        "aac-lc",
		"requested_codec": "alac",
		"reason":          "no enhanced hls manifest",
		"is_downgrade":    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	text, kind, ok := describe(&Job{}, domain.Event{
		ItemID:  "item-1",
		Type:    domain.EventCodecFallback,
		Phase:   "aac-lc",
		Payload: downPayload,
	})
	if !ok || kind != ActivityWarn {
		t.Fatalf("downgrade describe = (%v, %v), want (true, ActivityWarn)", ok, kind)
	}
	for _, want := range []string{"ALAC", "AAC-LC", "lossless"} {
		if !strings.Contains(text, want) {
			t.Errorf("downgrade activity text = %q, missing %q", text, want)
		}
	}

	latPayload, err := json.Marshal(map[string]any{
		"index":           2,
		"from_codec":      "ec3",
		"to_codec":        "alac",
		"requested_codec": "ec3",
		"reason":          "codec ec3 not found in manifest",
		"is_downgrade":    false,
	})
	if err != nil {
		t.Fatal(err)
	}
	latText, latKind, latOK := describe(&Job{}, domain.Event{
		ItemID:  "item-2",
		Type:    domain.EventCodecFallback,
		Phase:   "alac",
		Payload: latPayload,
	})
	if !latOK || latKind != ActivityInfo {
		t.Fatalf("lateral fallback describe = (%v, %v), want (true, ActivityInfo)", latOK, latKind)
	}
	for _, want := range []string{"Atmos", "ALAC", "not offered"} {
		if !strings.Contains(latText, want) {
			t.Errorf("lateral activity text = %q, missing %q", latText, want)
		}
	}
}

func TestDescribeActivitySanitizesErrorsAndRetries(t *testing.T) {
	t.Parallel()

	t.Run("item_unavailable drops redundant literal unavailable detail", func(t *testing.T) {
		t.Parallel()
		payload, _ := json.Marshal(map[string]any{"index": 1})
		text, kind, ok := describe(&Job{}, domain.Event{
			ItemID:  "item-1",
			Type:    domain.EventItemUnavailable,
			Message: "unavailable",
			Payload: payload,
		})
		if !ok || kind != ActivityWarn {
			t.Fatalf("describe = (%q, %v, %v)", text, kind, ok)
		}
		if strings.Contains(text, "— unavailable") {
			t.Errorf("activity text = %q, must not repeat literal unavailable", text)
		}
	})

	t.Run("track retry uses structured attempt counts and friendly reason", func(t *testing.T) {
		t.Parallel()
		rawErr := `select alac media: Get "https://aod.itunes.apple.com/itunes-assets/HLSMusic211/v4/x/P1480208326_lossless.m3u8": EOF`
		payload, _ := json.Marshal(map[string]any{
			"index":        12,
			"attempt":      1,
			"max_attempts": 3,
			"error":        rawErr,
		})
		text, kind, ok := describe(&Job{}, domain.Event{
			ItemID:  "item-12",
			Type:    domain.EventOperationRetry,
			Phase:   "alac",
			Message: "download attempt 1/3 failed: " + rawErr,
			Payload: payload,
		})
		if !ok || kind != ActivityWarn {
			t.Fatalf("describe = (%q, %v, %v)", text, kind, ok)
		}
		for _, want := range []string{"Track 12", "(1/3)", "Connection dropped"} {
			if !strings.Contains(text, want) {
				t.Errorf("retry text = %q, missing %q", text, want)
			}
		}
		if strings.Contains(text, "aod.itunes.apple.com") || strings.Contains(text, "download attempt 1/3") {
			t.Errorf("retry text leaked raw details: %q", text)
		}
	})

	t.Run("job-level retry does not falsely say A track", func(t *testing.T) {
		t.Parallel()
		payload, _ := json.Marshal(map[string]any{
			"operation":    "resolve_tracks",
			"attempt":      2,
			"max_attempts": 3,
			"error":        "context deadline exceeded",
		})
		text, kind, ok := describe(&Job{}, domain.Event{
			Type:    domain.EventOperationRetry,
			Phase:   "resolve_tracks",
			Message: "resolve_tracks attempt 2/3 failed: context deadline exceeded",
			Payload: payload,
		})
		if !ok || kind != ActivityWarn {
			t.Fatalf("describe = (%q, %v, %v)", text, kind, ok)
		}
		if strings.Contains(text, "A track") || !strings.Contains(text, "(2/3)") || !strings.Contains(text, "timed out") {
			t.Errorf("job-level retry text = %q", text)
		}
	})

	t.Run("standalone cover and hook failures use friendly text", func(t *testing.T) {
		t.Parallel()
		coverText, coverKind, ok := describe(&Job{}, domain.Event{
			Type:    domain.EventStandaloneCoverFailed,
			Phase:   "embed_cover",
			Message: "Embedded cover skipped: no artwork url available",
		})
		if !ok || coverKind != ActivityWarn || !strings.Contains(coverText, "No artwork") {
			t.Fatalf("cover describe = (%q, %v, %v)", coverText, coverKind, ok)
		}
		artistText, artistKind, ok := describe(&Job{}, domain.Event{
			Type:    domain.EventStandaloneCoverFailed,
			Phase:   "artist_cover",
			Message: "save artist cover: Apple Music request failed: 500 Internal Server Error",
		})
		if !ok || artistKind != ActivityWarn || !strings.Contains(artistText, "Artist photo not available") {
			t.Fatalf("artist cover describe = (%q, %v, %v)", artistText, artistKind, ok)
		}
		hookText, hookKind, ok := describe(&Job{}, domain.Event{
			Type:    domain.EventHookFailed,
			Phase:   "notify",
			Message: "unexpected status 502",
		})
		if !ok || hookKind != ActivityFailed || !strings.Contains(hookText, "HTTP 502") {
			t.Fatalf("hook describe = (%q, %v, %v)", hookText, hookKind, ok)
		}
	})
}

func TestDescribeLoadBalancedSameAndCrossRegion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		phase   string
		payload map[string]any
		wants   []string
	}{
		{
			name:    "same_region_activation",
			phase:   "same_region",
			payload: map[string]any{"mode": "same_region", "target_region": "JP", "same_region_accounts": 2},
			wants:   []string{"2", "JP"},
		},
		{
			name:    "cross_region_activation",
			phase:   "cross_region",
			payload: map[string]any{"mode": "cross_region", "target_region": "JP", "peer_region": "CN"},
			wants:   []string{"JP", "CN"},
		},
		{
			name:    "cross_region_summary",
			phase:   "summary",
			payload: map[string]any{"mode": "summary", "target_region": "JP", "same_region_accounts": 1, "primary_requests": 49, "cross_region_requests": 47, "peer_counts": map[string]int{"CN": 47}},
			wants:   []string{"JP", "49", "CN 47"},
		},
		{
			name:    "mixed_summary",
			phase:   "summary",
			payload: map[string]any{"mode": "summary", "target_region": "JP", "same_region_accounts": 2, "primary_requests": 40, "cross_region_requests": 20, "peer_counts": map[string]int{"CN": 20}},
			wants:   []string{"JP", "2", "40", "CN 20"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			text, kind, ok := describe(&Job{}, domain.Event{
				Type:    domain.EventLoadBalanced,
				Phase:   tc.phase,
				Payload: raw,
			})
			if !ok || kind != ActivityInfo {
				t.Fatalf("describe = (%q, %v, %v), want ok ActivityInfo", text, kind, ok)
			}
			for _, w := range tc.wants {
				if !strings.Contains(text, w) {
					t.Errorf("text = %q, missing %q", text, w)
				}
			}
		})
	}
}

func TestCommandActivityUsesJobTrackAndNoticeLevel(t *testing.T) {
	t.Parallel()
	job := &Job{Items: []domain.JobItem{{ID: "match", Index: 37}}}
	for _, level := range []string{"info", "warn"} {
		text, kind, ok := describe(job, domain.Event{Type: domain.EventHookNotice, ItemID: "match", Message: "repaired", Payload: json.RawMessage(`{"level":"` + level + `"}`)})
		if !ok || !strings.Contains(text, "37") || !strings.Contains(text, "repaired") || (kind == ActivityWarn) != (level == "warn") {
			t.Fatal(text, kind, ok)
		}
	}
	text, kind, ok := describe(job, domain.Event{Type: domain.EventHookSucceeded, Phase: "repair", Message: "done x3"})
	if !ok || kind != ActivityDone || !strings.Contains(text, "done x3") {
		t.Fatal(text, kind)
	}
}
