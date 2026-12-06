package wrapperhost

import (
	"io"
	"os"
	"sync"
	"time"

	"github.com/AMDL-Web/amcore-go/hiro"
)

// HiroRunner is Installed.Runner for the pure-Go in-process Hiro hub
// (github.com/AMDL-Web/amcore-go/hiro), which requires neither QEMU nor any
// external native-lite runtime download or child process.
const HiroRunner = "hiro"

// hiroDir holds pure-Go Hiro account directories under Home.Dir.
const hiroDir = "hiro"

// Hiro reports whether in runs the built-in pure-Go in-process Hiro hub.
func (in Installed) Hiro() bool { return in.Runner == HiroRunner }

// inProcessHub reports whether in is served by an in-process hub rather than
// a child guest process.
func (in Installed) inProcessHub() bool { return in.NativeLite() || in.Hiro() }

// managedHub is the common lifecycle contract implemented by amcore-go's
// NativeHub and the in-process Hiro hub adapter.
type managedHub interface {
	Stop()
	Done() <-chan struct{}
	Exited() bool
}

type hiroHubHandle struct {
	hub      *hiro.Hub
	done     chan struct{}
	stopOnce sync.Once
}

func startHiroHub(dataDir string, port int, log io.Writer) (*hiroHubHandle, error) {
	hub, err := hiro.StartHub(hiro.HubConfig{
		StateDir: dataDir,
		Host:     "127.0.0.1",
		Port:     port,
		Log:      log,
	})
	if err != nil {
		return nil, err
	}
	return &hiroHubHandle{
		hub:  hub,
		done: make(chan struct{}),
	}, nil
}

func (h *hiroHubHandle) Stop() {
	h.stopOnce.Do(func() {
		_ = h.hub.Close()
		close(h.done)
	})
}

func (h *hiroHubHandle) Done() <-chan struct{} { return h.done }

func (h *hiroHubHandle) Exited() bool {
	select {
	case <-h.done:
		return true
	default:
		return false
	}
}

// InstallHiro registers the built-in pure-Go Hiro local wrapper in h without
// downloading any external runtime archive. Signed-in accounts under hiro/ and
// any previously assigned loopback port are preserved across reinstalls.
func (h Home) InstallHiro(now time.Time) (Installed, error) {
	if err := h.prepare(); err != nil {
		return Installed{}, err
	}
	if err := os.MkdirAll(h.path(hiroDir, "instances"), 0o700); err != nil {
		return Installed{}, err
	}
	port := h.preservedPort()
	if port == 0 {
		var err error
		if port, err = freePort(); err != nil {
			return Installed{}, err
		}
	}
	if err := writeJSON(h.path("native.json"), map[string]int{"port": port}); err != nil {
		return Installed{}, err
	}
	in := Installed{
		Kind:            ManagerGuest,
		ID:              "hiro",
		Source:          "built-in pure-Go hiro",
		At:              now,
		Port:            port,
		Runner:          HiroRunner,
		ProtocolVersion: NativeProtocolVersion,
	}
	return h.record(in)
}
