package mvstream

import (
	"bytes"
	"context"
	"sync"
)

// Startup is owned by one playing title. Keep only small, unmodified CDN
// responses needed to reopen a decoder (initialization or Classic prefix).
// Every new source still goes through normal resolution. A different signed
// URL or byte range is a miss, even if the quality label is unchanged.
type Startup struct {
	mu   sync.Mutex
	data map[startupKey][]byte
	size int
}

type startupKey struct {
	url string
	ByteRange
}

func (s *Startup) Read(ctx context.Context, url string, span ByteRange, fetch func() ([]byte, error)) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if s == nil {
		return fetch()
	}
	key := startupKey{url, span}
	s.mu.Lock()
	hit := s.data[key]
	s.mu.Unlock()
	if hit != nil {
		return bytes.Clone(hit), nil
	}
	b, err := fetch()
	if err != nil || len(b) == 0 || len(b) > 1<<20 || (span.Length != 0 && int64(len(b)) != span.Length) || ctx.Err() != nil {
		return b, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = make(map[startupKey][]byte)
	}
	if s.data[key] == nil && len(s.data) < 24 && s.size+len(b) <= 4<<20 {
		s.data[key] = bytes.Clone(b)
		s.size += len(b)
	}
	return b, nil
}
