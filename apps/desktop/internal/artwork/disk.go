package artwork

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const (
	// diskLimit is how much the disk cache keeps; the oldest-used covers go
	// first. Apple's CDN lets covers be cached for half a year, so a cover is
	// fetched once and read from here on later launches.
	diskLimit = 256 << 20
	// touchEvery throttles mtime updates on disk cache hits so scrolling does
	// not churn filesystem metadata on every read.
	touchEvery = time.Hour
)

// diskCache keeps fetched cover bytes, one file per URL. A nil *diskCache
// keeps nothing.
type diskCache struct {
	dir string
}

// WithBudget bounds the decoded covers at n bytes instead of keepBytes,
// for a test of what a full cache shows.
func (c *Cache) WithBudget(n int) *Cache {
	c.keep = n
	return c
}

// WithClock reads the time from now instead of time.Now, for a test that
// lets a window rest.
func (c *Cache) WithClock(now func() time.Time) *Cache {
	c.now = now
	return c
}

// WithDisk keeps fetched covers in dir across launches and trims dir to
// diskLimit in the background. Call it before the first Get.
func (c *Cache) WithDisk(dir string) *Cache {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Warn("artwork disk cache unavailable", "dir", dir, "err", err)
		return c
	}
	c.disk = &diskCache{dir: dir}
	go c.disk.trim(diskLimit)
	return c
}

func (d *diskCache) path(url string) string {
	sum := sha256.Sum256([]byte(url))
	return filepath.Join(d.dir, hex.EncodeToString(sum[:16]))
}

func (d *diskCache) get(url string) ([]byte, bool) {
	if d == nil {
		return nil, false
	}
	p := d.path(url)
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	info, statErr := f.Stat()
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		return nil, false
	}
	if statErr == nil {
		now := time.Now()
		if now.Sub(info.ModTime()) >= touchEvery {
			_ = os.Chtimes(p, now, now) // marks it used for trim
		}
	}
	return data, true
}

func (d *diskCache) put(url string, data []byte) {
	if d == nil {
		return
	}
	tmp, err := os.CreateTemp(d.dir, ".part-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), d.path(url)) != nil {
		_ = os.Remove(tmp.Name())
	}
}

// trim removes the least recently used covers until the cache holds at most
// limit bytes, and leftovers of interrupted writes.
func (d *diskCache) trim(limit int64) {
	type file struct {
		path string
		size int64
		used time.Time
	}
	var files []file
	var total int64
	_ = filepath.WalkDir(d.dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return nil
		}
		if filepath.Base(p)[0] == '.' && time.Since(info.ModTime()) > time.Hour {
			_ = os.Remove(p)
			return nil
		}
		files = append(files, file{p, info.Size(), info.ModTime()})
		total += info.Size()
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].used.Before(files[j].used) })
	for _, f := range files {
		if total <= limit {
			return
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}
