package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"amdl/internal/domain"
)

const ProtocolJSONL = "jsonl_v1"

type ActiveRun = domain.ActiveRun

type FileUpdate struct {
	ItemID       string              `json:"item_id"`
	Path         string              `json:"path"`
	Reprobe      *bool               `json:"reprobe"`
	ALACDamage   string              `json:"alac_damage"`
	LyricsStatus domain.LyricsStatus `json:"lyrics_status"`
}

type Notice struct {
	Level   string `json:"level"`
	ItemID  string `json:"item_id"`
	Message string `json:"message"`
}

type execResult struct {
	Summary     string       `json:"summary"`
	FileUpdates []FileUpdate `json:"file_updates"`
	Notices     []Notice     `json:"notices"`
}

// jsonlOutput receives os/exec's pipe copies. Only progress leaves the
// parser before EOF and a successful Wait.
type jsonlOutput struct {
	progress func(ActiveRun)
	line     []byte
	size     int
	result   execResult
	seen     bool
}

func (o *jsonlOutput) Write(p []byte) (int, error) {
	n := len(p)
	o.size += n
	if o.size > 256<<10 {
		return 0, errors.New("jsonl_v1 stdout exceeds 256 KiB")
	}
	for len(p) > 0 {
		part, rest, found := bytes.Cut(p, []byte{'\n'})
		if len(o.line)+len(part) > 64<<10 {
			return 0, errors.New("jsonl_v1 line exceeds 64 KiB")
		}
		o.line = append(o.line, part...)
		if found {
			if err := o.finish(); err != nil {
				return 0, err
			}
		}
		p = rest
	}
	return n, nil
}

func bounded(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 512 {
		s = s[:512]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

func (o *jsonlOutput) finish() error {
	line := bytes.TrimSpace(o.line)
	o.line = o.line[:0]
	if len(line) == 0 {
		return nil
	}
	var msg struct {
		Type    string `json:"type"`
		Current int    `json:"current"`
		Total   int    `json:"total"`
		Message string `json:"message"`
		execResult
	}
	if !utf8.Valid(line) || json.Unmarshal(line, &msg) != nil || o.seen {
		return errors.New("invalid jsonl_v1 output or data after result")
	}
	switch msg.Type {
	case "progress":
		if o.progress != nil {
			o.progress(ActiveRun{Current: max(0, msg.Current), Total: max(0, msg.Total), Message: bounded(msg.Message)})
		}
	case "result":
		if len(msg.Notices) > 64 || len(msg.FileUpdates) > 512 {
			return errors.New("too many jsonl_v1 notices or file updates")
		}
		for i, n := range msg.Notices {
			if n.Level != "info" && n.Level != "warn" {
				return errors.New("invalid jsonl_v1 notice level")
			}
			msg.Notices[i].Message = bounded(n.Message)
		}
		msg.Summary = bounded(msg.Summary)
		o.seen = true
		o.result = msg.execResult
	default:
		return errors.New("unknown jsonl_v1 message type")
	}
	return nil
}

type ApplyUpdates func(context.Context, string, []FileUpdate) []Notice

// OnExec is wired at startup by the job manager.
func (d *Dispatcher) OnExec(invalidate func(), apply ApplyUpdates) {
	if d == nil {
		return
	}
	d.invalidate = invalidate
	d.apply = apply
}

func (d *Dispatcher) track(r *execRunner, name, job string) func() {
	now := time.Now().UTC()
	a := &ActiveRun{Hook: name, JobID: job, StartedAt: now, UpdatedAt: now}
	d.mu.Lock()
	d.active = append(d.active, a)
	d.mu.Unlock()
	if d.invalidate != nil {
		d.invalidate()
	}
	var timer *time.Timer
	r.progress = func(p ActiveRun) {
		d.mu.Lock()
		defer d.mu.Unlock()
		a.Current, a.Total, a.Message, a.UpdatedAt = p.Current, p.Total, p.Message, time.Now().UTC()
		if timer == nil && d.invalidate != nil {
			timer = time.AfterFunc(250*time.Millisecond, func() {
				d.mu.Lock()
				if timer == nil {
					d.mu.Unlock()
					return
				}
				timer = nil
				d.mu.Unlock()
				d.invalidate()
			})
		}
	}
	return func() {
		d.mu.Lock()
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		i := slices.Index(d.active, a)
		d.active = slices.Delete(d.active, i, i+1)
		d.mu.Unlock()
		if d.invalidate != nil {
			d.invalidate()
		}
	}
}

func (d *Dispatcher) acceptResult(logger *slog.Logger, e Entry, job string, res execResult) {
	notices := res.Notices
	if len(res.FileUpdates) > 0 {
		if d.apply != nil {
			notices = append(notices, d.apply(d.runCtx, job, res.FileUpdates)...)
		} else {
			notices = append(notices, Notice{Level: "warn", Message: "file updates unavailable"})
		}
	}
	for _, n := range notices {
		d.recordItem(logger, e, job, n.ItemID, domain.EventHookNotice, bounded(n.Message), map[string]any{"level": n.Level})
	}
}
