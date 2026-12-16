//go:build !js

package listening

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"time"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/sysproc"
)

var ErrIncompatible = errors.New("incompatible player component")

// Controls separates discrete commands from the latest volume and settings,
// so a slow pipe cannot put a media key behind a whole slider drag.
type Controls struct {
	BypassResolverCache func() bool // checked before each online resolution
	LyricLanguage       string      // stays in the desktop, only used for catalog and sidecar lyrics
	Commands            <-chan Command
	Volume              <-chan float64
	Preferences         <-chan playeripc.AudioPreferences
}

// Inspect starts the verified component without passing any library, account
// or queue data. An active player handles these requests over its own pipe.
func Inspect(ctx context.Context, path, cache, action string, prefs playeripc.AudioPreferences) (*playeripc.Details, error) {
	var details *playeripc.Details
	start := Start{Cache: cache, Inspect: action, AudioPreferences: prefs}
	err := execute(ctx, path, start, Controls{}, func(st Status) { details = st.Details })
	return details, err
}

func execute(parent context.Context, path string, start Start, commands Controls, report func(Status)) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd := exec.CommandContext(ctx, path)
	sysproc.NoConsole(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	// Let the component close the output device and remove partial cache
	// files on EOF. CommandContext kills it if it cannot shut down.
	cmd.Cancel = in.Close
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	hello := time.AfterFunc(5*time.Second, cancel)
	defer hello.Stop()
	dec, enc := json.NewDecoder(out), json.NewEncoder(in)
	var first Status
	if err := dec.Decode(&first); err != nil || first.Protocol != playeripc.Protocol {
		return ErrIncompatible
	}
	hello.Stop()
	if err := enc.Encode(start); err != nil {
		return err
	}
	if start.Inspect != "" {
		var st Status
		if err := dec.Decode(&st); err != nil {
			return err
		}
		if st.Details == nil {
			return ErrIncompatible
		}
		report(st)
		return nil
	}
	go func() {
		defer cancel()
		for {
			var c Command
			select {
			case <-ctx.Done():
				return
			case cmd, ok := <-commands.Commands:
				if !ok {
					return
				}
				// When both channels are ready, select may pick Next first.
				// Flush at most one pending snapshot so that a skip uses the
				// new quality even during player startup or a slow write.
				select {
				case prefs, ok := <-commands.Preferences:
					if !ok || enc.Encode(Command{Action: "preferences", Preferences: &prefs}) != nil {
						return
					}
				default:
				}
				c = cmd
			case prefs, ok := <-commands.Preferences:
				if !ok {
					return
				}
				c = Command{Action: "preferences", Preferences: &prefs}
			case v, ok := <-commands.Volume:
				if !ok {
					return
				}
				c = Command{Action: "volume", Value: v}
			}
			if enc.Encode(c) != nil {
				return
			}
		}
	}()
	for {
		var st Status
		if err := dec.Decode(&st); err != nil {
			if parent.Err() != nil {
				return parent.Err()
			}
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		report(st)
	}
}
