package mvstream

import (
	"context"
	"sync"

	"github.com/SyngUp/amcore-hiro-go/hls"
)

// Catalog belongs to one playback selection, not the HTTP client. Only
// immutable manifests are shared. Never store a device, key or media here.
type Catalog struct {
	Master Manifest[*hls.MasterPlaylist]
	Audio  Manifest[hls.EncryptedMediaPlaylist]
}

// Manifest holds one successful result. A canceled leader (for example,
// a superseded quality choice) must not cancel a newer caller.
type Manifest[T any] struct {
	mu    sync.Mutex
	busy  chan struct{}
	id    string
	value T
}

func (m *Manifest[T]) Load(ctx context.Context, id string, fetch func() (T, error)) (T, error) {
	var zero T
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		m.mu.Lock()
		if id != "" && m.id == id {
			v := m.value
			m.mu.Unlock()
			return v, nil
		}
		if done := m.busy; done != nil {
			m.mu.Unlock()
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-done:
				continue
			}
		}
		m.busy = make(chan struct{})
		m.mu.Unlock()
		v, err := fetch()
		m.mu.Lock()
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			m.id, m.value = id, v
		}
		close(m.busy)
		m.busy = nil
		m.mu.Unlock()
		return v, err
	}
}
