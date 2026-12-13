package jobs

import (
	"strings"
)

// A one-off run's canonical key is "type:storefront:adamID" (a station's; a
// record run stores none and dedups by its record). It is the dedup identity
// enforced by the partial unique index on runs(canonical_key) over the
// queued/running statuses, and it is also the record of what was parsed at
// submission time, replayed by the download worker instead of re-parsing the
// raw input. 1.x rows carry one for every job type.
//
// Rows written while submissions could pick their own downloads directory
// carry a fourth segment, a hash of that directory. ParseCanonicalKey still
// reads those keys; such a row only misses dedup against a job submitted
// since, which can cost one extra download, never a wrong one.
//
// Build and parse live together in this file on purpose. They are the two
// halves of one format, they sit in different packages at their call sites
// (internal/jobs writes the key, internal/media reads it back), and a change
// to one without the other is silent: an extra segment would simply shift
// which substring the worker believes is the adam id, and it would download
// the wrong thing without erroring.

// legacyDestinationSegmentLen is the width, in hex digits, of the destination
// segment older keys end with.
const legacyDestinationSegmentLen = 12

// CanonicalKey is the parsed identity of a one-off run ("type:storefront:id").
type CanonicalKey struct {
	Type       string
	Storefront string
	ID         string
}

// NewCanonicalKey normalizes segments at the boundary and reports false when
// any segment is empty.
func NewCanonicalKey(jobType, storefront, id string) (CanonicalKey, bool) {
	k := CanonicalKey{
		Type:       strings.TrimSpace(jobType),
		Storefront: strings.ToLower(strings.TrimSpace(storefront)),
		ID:         strings.TrimSpace(id),
	}
	if !k.Valid() {
		return CanonicalKey{}, false
	}
	return k, true
}

// Valid reports whether all three segments of the key are non-empty.
func (k CanonicalKey) Valid() bool {
	return k.Type != "" && k.Storefront != "" && k.ID != ""
}

// String formats k as "type:storefront:id", or "" when invalid.
func (k CanonicalKey) String() string {
	if !k.Valid() {
		return ""
	}
	return k.Type + ":" + k.Storefront + ":" + k.ID
}

// canonicalKey joins the three segments, verbatim and human-readable.
func canonicalKey(jobType, storefront, id string) string {
	return CanonicalKey{Type: jobType, Storefront: storefront, ID: id}.String()
}

// ParseKey recovers the submission-time parse result from a stored key without
// heap allocations. It reports false for a key it cannot make sense of, leaving
// the caller to fall back to re-parsing the raw input.
//
// It accepts the four-segment keys of older rows, so no data migration is
// needed: those rows keep resolving to the same type/storefront/adam id.
func ParseKey(key string) (CanonicalKey, bool) {
	first := strings.IndexByte(key, ':')
	if first <= 0 {
		return CanonicalKey{}, false
	}
	rest := key[first+1:]
	second := strings.IndexByte(rest, ':')
	if second <= 0 {
		return CanonicalKey{}, false
	}
	jobType := key[:first]
	storefront := rest[:second]
	id := rest[second+1:]
	if id == "" {
		return CanonicalKey{}, false
	}
	// Drop an older key's trailing destination segment, but only when
	// something is left for the id. Requiring a ':' before the 12-hex suffix
	// keeps a three-segment key whose adam id happens to be 12 hex-looking
	// digits from being misread as a destination with an empty id.
	if last := strings.LastIndexByte(id, ':'); last >= 0 && isLegacyDestinationSegment(id[last+1:]) {
		id = id[:last]
	}
	k := CanonicalKey{Type: jobType, Storefront: storefront, ID: id}
	if !k.Valid() {
		return CanonicalKey{}, false
	}
	return k, true
}

// ParseCanonicalKey is the positional wrapper around ParseKey.
func ParseCanonicalKey(key string) (jobType, storefront, id string, ok bool) {
	k, ok := ParseKey(key)
	if !ok {
		return "", "", "", false
	}
	return k.Type, k.Storefront, k.ID, true
}

func isLegacyDestinationSegment(s string) bool {
	if len(s) != legacyDestinationSegmentLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
