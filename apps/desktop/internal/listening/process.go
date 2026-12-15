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

func execute(parent context.Context, path string, start Start, commands <-chan Command, report func(Status)) error {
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
		for {
			select {
			case <-ctx.Done():
				return
			case c, ok := <-commands:
				if !ok || enc.Encode(c) != nil {
					cancel()
					return
				}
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
