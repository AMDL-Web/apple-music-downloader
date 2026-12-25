package hooks

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"amdl/internal/config"
	"gopkg.in/yaml.v3"
)

// LocalExec returns a private copy for the embedded desktop only.
func (ed *Editor) LocalExec(name string) (Entry, error) {
	for _, e := range ed.d.cfg.Load().Entries {
		if e.Type == typeExec && e.Name == name {
			e.Headers = maps.Clone(e.Headers)
			e.Events = slices.Clone(e.Events)
			e.JobTypes = slices.Clone(e.JobTypes)
			on := e.IsEnabled()
			e.Enabled = &on
			return e, nil
		}
	}
	return Entry{}, ErrNotFound
}

func (ed *Editor) CanEditLocalExec() bool {
	if ed == nil {
		return false
	}
	ed.mu.Lock()
	defer ed.mu.Unlock()
	return ed.canEditLocalExecLocked()
}

func (ed *Editor) canEditLocalExecLocked() bool {
	if ed.hooksPath == "" {
		return false
	}
	dir, err := os.Stat(filepath.Dir(ed.hooksPath))
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0222 == 0 {
		return false
	}
	st, err := os.Lstat(ed.hooksPath)
	return os.IsNotExist(err) || err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0222 != 0
}

// EditLocalExec adds (empty name), replaces or deletes (nil next) a command.
// Serialize with webhook edits and reloads. Prepare the merged config before
// rename so the only remaining step after installation is an in-memory swap.
func (ed *Editor) EditLocalExec(ctx context.Context, name string, next *Entry) error {
	ed.mu.Lock()
	defer ed.mu.Unlock()
	if !ed.canEditLocalExecLocked() || next != nil && next.Type != typeExec {
		return ErrReadOnly
	}
	enabled, web, err := ed.loadLocked(ctx)
	if err != nil {
		return err
	}
	disk := Config{Enabled: enabled}
	raw, err := os.ReadFile(ed.hooksPath)
	if err == nil {
		disk, err = ParseConfig(raw)
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	current, _ := SplitEntries(disk)
	if !slices.EqualFunc(current, ed.execEntries, func(a, b Entry) bool { return reflect.DeepEqual(a, b) }) {
		return errors.New("hooks.yaml changed; reload before editing")
	}
	idx := slices.IndexFunc(disk.Entries, func(e Entry) bool { return e.Type == typeExec && e.Name == name })
	if name != "" && idx < 0 {
		return ErrNotFound
	}
	switch {
	case next == nil:
		if idx < 0 {
			return ErrNotFound
		}
		disk.Entries = slices.Delete(disk.Entries, idx, idx+1)
	case idx < 0:
		disk.Entries = append(disk.Entries, *next)
	default:
		disk.Entries[idx] = *next
	}
	if err := disk.validate(); err != nil {
		return err
	}
	data, err := updateCommandYAML(raw, disk, idx, next)
	if err != nil {
		return err
	}
	saved, err := ParseConfig(data)
	if err != nil {
		return err
	}
	if len(saved.Entries) != len(disk.Entries) {
		return errors.New("unexpected hooks.yaml entry count")
	}
	commands, _ := SplitEntries(saved)
	merged, collisions := MergeConfig(enabled, commands, web)
	if len(collisions) > 0 {
		return errors.New("command name conflicts with a webhook")
	}
	if err := merged.validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := config.WriteFileAtomic(ed.hooksPath, data, 0600); err != nil {
		return err
	}
	ed.execEntries = commands
	ed.d.SetConfig(merged)
	if ed.d.invalidate != nil {
		ed.d.invalidate()
	}
	return nil
}

// Keep comments and styles on unrelated entries and the root mapping.
// ParseConfig validates the edited document again before installation.
func updateCommandYAML(raw []byte, disk Config, idx int, next *Entry) ([]byte, error) {
	if len(raw) == 0 {
		return yaml.Marshal(disk)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("expected a hooks.yaml mapping")
	}
	root := doc.Content[0]
	var entries *yaml.Node
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "entries" {
			entries = root.Content[i+1]
			break
		}
	}
	if entries == nil {
		entries = &yaml.Node{Kind: yaml.SequenceNode}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "entries"}, entries)
	}
	if entries.Kind != yaml.SequenceNode || idx >= len(entries.Content) {
		return nil, errors.New("expected an entries list in hooks.yaml")
	}
	if next == nil {
		entries.Content = slices.Delete(entries.Content, idx, idx+1)
	} else {
		var node yaml.Node
		if err := node.Encode(next); err != nil {
			return nil, err
		}
		if idx < 0 {
			entries.Content = append(entries.Content, &node)
		} else {
			prev := entries.Content[idx]
			node.HeadComment, node.FootComment = prev.HeadComment, prev.FootComment
			for i := 0; i+1 < len(prev.Content); i += 2 {
				for j := 0; j < len(node.Content); j += 2 {
					if prev.Content[i].Value == node.Content[j].Value {
						node.Content[j].HeadComment = prev.Content[i].HeadComment
						node.Content[j+1].LineComment = prev.Content[i+1].LineComment
					}
				}
			}
			entries.Content[idx] = &node
		}
	}
	return yaml.Marshal(&doc)
}
