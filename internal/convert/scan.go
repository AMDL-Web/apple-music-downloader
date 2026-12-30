package convert

import (
	"cmp"
	"context"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Track is a song that can be converted.
type Track struct {
	Path string
	Rel  string // Path below the scanned folder
	Size int64
}

// Album is a folder of songs.
type Album struct {
	Key          string // the folder below the scanned one
	Title, Group string // its name, and its parent's
	Tracks       []Track
	Size         int64
}

// amdl appends the catalog ID to album folders; the list does not need it.
var folderID = regexp.MustCompile(` \[\d+\]$`)

// Scan lists the folders below root that hold .m4a or .flac songs, sorted by
// group and title. Folders it cannot read are left out, but not root itself.
func Scan(ctx context.Context, root string) ([]Album, error) {
	byDir := map[string]*Album{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if path == root {
				return err
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// Hidden entries include the ._ files macOS keeps on foreign volumes.
		if path != root && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if !d.Type().IsRegular() || (ext != ".m4a" && ext != ".flac") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		key := filepath.Dir(rel)
		al := byDir[key]
		if al == nil {
			al = &Album{Key: key, Title: folderID.ReplaceAllString(filepath.Base(filepath.Dir(path)), "")}
			if up := filepath.Dir(key); key != "." && up != "." {
				al.Group = folderID.ReplaceAllString(filepath.Base(up), "")
			}
			byDir[key] = al
		}
		al.Tracks = append(al.Tracks, Track{Path: path, Rel: rel, Size: info.Size()})
		al.Size += info.Size()
		return nil
	})
	if err != nil {
		return nil, err
	}
	albums := make([]Album, 0, len(byDir))
	for _, al := range byDir {
		albums = append(albums, *al)
	}
	slices.SortFunc(albums, func(a, b Album) int {
		return cmp.Or(
			strings.Compare(strings.ToLower(a.Group), strings.ToLower(b.Group)),
			strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)),
			strings.Compare(a.Key, b.Key),
		)
	})
	return albums, nil
}
