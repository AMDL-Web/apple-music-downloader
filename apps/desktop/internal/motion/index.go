package motion

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Keep the existing rendition filenames so multiple sizes can share a file.
func cacheID(raw string) string {
	sum := sha1.Sum([]byte(raw))
	return hex.EncodeToString(sum[:10])
}

func (c *Cache) indexPath(k key) string {
	return filepath.Join(c.dir, cacheID(fmt.Sprintf("v1:%d:%s", k.px, k.master))+".ref")
}

// A reference contains only a digest and the size of a completed rendition.
// Never store signed links or trust an arbitrary path read back from disk.
func (c *Cache) readIndex(index string) (string, error) {
	// A FIFO would block both the fetch and Cache.Close on open. Avoid
	// following a symlink when updating a reference's last-used time.
	st, err := os.Lstat(index)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Size() > 64 {
		return "", errors.New("motion: invalid cache reference")
	}
	f, err := os.Open(index)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65))
	if err != nil {
		return "", err
	}
	id, n, _ := strings.Cut(strings.TrimSuffix(string(data), "\n"), " ")
	size, err := strconv.ParseInt(n, 10, 64)
	if err != nil || size <= 0 || len(id) != 20 {
		return "", errors.New("motion: invalid cache reference")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", errors.New("motion: invalid cache reference")
	}
	path := filepath.Join(c.dir, id+".mp4")
	if !useRendition(path, size) {
		return "", errors.New("motion: incomplete cached rendition")
	}
	now := time.Now()
	_ = os.Chtimes(index, now, now)
	return path, nil
}

func useRendition(path string, size int64) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > fileLimit || (size != 0 && st.Size() != size) {
		return false
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now) // Best effort for the next startup trim.
	return true
}

func writeIndex(index, path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(index), "*.part")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = fmt.Fprintf(f, "%s %d\n", strings.TrimSuffix(filepath.Base(path), ".mp4"), st.Size()); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), index)
}
