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

// Controls separates discrete commands from the latest volume requested by
// the UI, so a slow pipe cannot put a media key behind a whole slider drag.
type Controls struct {
	Commands <-chan Command
	Volume   <-chan float64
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
				c = cmd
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
