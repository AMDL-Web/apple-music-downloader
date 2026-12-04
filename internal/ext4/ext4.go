// Package ext4 reads one regular file out of an ext4 filesystem image without
// mounting it. The managed wrapper's account disk is such an image, owned by a
// running guest, and the backend needs a file from it.
//
// Only what the filesystem has written in place is read; the journal is not
// replayed. A change the kernel has not yet written back, typically one under
// half a minute old, is not seen, and the version before it is. Nothing is
// cached, so each call sees the image as it is then.
package ext4

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"sort"
	"strings"
)

var (
	// ErrNotExt4 means the image has no ext2/3/4 superblock.
	ErrNotExt4 = errors.New("not an ext4 filesystem")
	// ErrUnsupported names a feature this reader does not decode, rather
	// than guessing at it.
	ErrUnsupported = errors.New("unsupported ext4 feature")
	// ErrCorrupt means a structure points outside the image or contradicts
	// itself; a live image read while being written can show this.
	ErrCorrupt = errors.New("corrupt ext4 filesystem")
	// ErrTooLarge means the file is larger than the caller's limit.
	ErrTooLarge = errors.New("file larger than the limit")
)

// Incompatible features: those a reader must understand to read correctly.
const (
	incompatFiletype   = 0x2
	incompatRecover    = 0x4 // journal needs replay; in-place data is read as is
	incompatExtents    = 0x40
	incompat64Bit      = 0x80
	incompatMMP        = 0x100
	incompatFlexBG     = 0x200
	incompatEAInode    = 0x400
	incompatCsumSeed   = 0x2000
	incompatLargeDir   = 0x4000
	incompatInlineData = 0x8000 // rejected per inode, below

	incompatKnown = incompatFiletype | incompatRecover | incompatExtents | incompat64Bit | incompatMMP |
		incompatFlexBG | incompatEAInode | incompatCsumSeed | incompatLargeDir | incompatInlineData
)

const (
	rootInode       = 2
	inodeFlagExtent = 0x80000
	inodeFlagInline = 0x10000000
	modeType        = 0xf000
	modeDir         = 0x4000
	modeRegular     = 0x8000
	ftUnknown       = 0
	ftRegFile       = 1
	ftDir           = 2
	extentMagic     = 0xf30a
	maxExtentDepth  = 5
	// maxDirBytes bounds a directory read into memory.
	maxDirBytes  = 16 << 20
	maxPathDepth = 64
)

// FS is an open read-only ext4 filesystem image that caches its parsed
// superblock, group descriptor inode table locations, and resolved directory
// inodes across multiple ReadDir and ReadFile calls. It is not safe for
// concurrent use.
type FS struct {
	img *image
}

// Open parses the superblock of an ext4 image in r (of length size) and
// returns a reusable FS handle for reading multiple directories and files.
func Open(r io.ReaderAt, size int64) (*FS, error) {
	img, err := open(r, size)
	if err != nil {
		return nil, err
	}
	return &FS{img: img}, nil
}

type image struct {
	r              io.ReaderAt
	size           int64
	blockSize      int64
	blocks         uint64
	firstDataBlock uint64
	inodesCount    uint32
	inodesPerGroup uint32
	inodeSize      int64
	descSize       int64
	groups         uint64
	hasFiletype    bool
	groupTables    map[uint64]uint64
	inodes         map[uint32]inode
	dirCache       map[string]uint32
	dirIndex       map[uint32]map[string]uint32
	dirEntries     map[uint32][]Entry
}

type inode struct {
	mode  uint16
	size  uint64
	flags uint32
	block [60]byte
}

// Entry describes a regular file or subdirectory inside an ext4 directory.
type Entry struct {
	Name  string
	IsDir bool
}

// ReadDir returns the regular files and subdirectories in the directory at
// name ("/" for the filesystem root), sorted by name. "." and ".." as well as
// symbolic links and special files are omitted. A missing path is fs.ErrNotExist.
func ReadDir(r io.ReaderAt, size int64, name string) ([]Entry, error) {
	fsys, err := Open(r, size)
	if err != nil {
		return nil, err
	}
	return fsys.ReadDir(name)
}

// ReadDir lists the regular files and subdirectories at name on this open FS.
func (fsys *FS) ReadDir(name string) ([]Entry, error) {
	img := fsys.img
	parts := strings.FieldsFunc(name, func(c rune) bool { return c == '/' })
	if len(parts) > maxPathDepth {
		return nil, fmt.Errorf("ext4: bad path %q", name)
	}
	ino, err := img.resolveDir(parts, name)
	if err != nil {
		return nil, err
	}
	dir, err := img.inode(ino)
	if err != nil {
		return nil, err
	}
	if dir.mode&modeType != modeDir {
		return nil, fmt.Errorf("%s: not a directory", name)
	}
	return img.list(ino, dir)
}

// ReadFile returns the contents of the regular file at name, a slash-separated
// path from the root of the filesystem in r, which is size bytes long. A file
// over max bytes is ErrTooLarge. A missing path is fs.ErrNotExist. Symbolic
// links are not followed.
func ReadFile(r io.ReaderAt, size int64, name string, max int64) ([]byte, error) {
	fsys, err := Open(r, size)
	if err != nil {
		return nil, err
	}
	return fsys.ReadFile(name, max)
}

// ReadFile reads the regular file at name on this open FS.
func (fsys *FS) ReadFile(name string, max int64) ([]byte, error) {
	img := fsys.img
	parts := strings.FieldsFunc(name, func(c rune) bool { return c == '/' })
	if len(parts) == 0 || len(parts) > maxPathDepth {
		return nil, fmt.Errorf("ext4: bad path %q", name)
	}
	parentIno, err := img.resolveDir(parts[:len(parts)-1], name)
	if err != nil {
		return nil, err
	}
	dir, err := img.inode(parentIno)
	if err != nil {
		return nil, err
	}
	if dir.mode&modeType != modeDir {
		return nil, fmt.Errorf("%s: %w", "/"+strings.Join(parts[:len(parts)-1], "/"), fs.ErrNotExist)
	}
	ino, err := img.lookup(parentIno, dir, parts[len(parts)-1])
	if err != nil {
		return nil, err
	}
	if ino == 0 {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	f, err := img.inode(ino)
	if err != nil {
		return nil, err
	}
	if f.mode&modeType != modeRegular {
		return nil, fmt.Errorf("%s: not a regular file", name)
	}
	if f.size > uint64(max) {
		return nil, fmt.Errorf("%s: %d bytes: %w", name, f.size, ErrTooLarge)
	}
	return img.contents(f)
}

func (img *image) resolveDir(parts []string, fullName string) (uint32, error) {
	if len(parts) == 0 {
		return rootInode, nil
	}
	fullKey := strings.Join(parts, "/")
	if ino, ok := img.dirCache[fullKey]; ok {
		return ino, nil
	}
	ino := uint32(rootInode)
	start := 0
	for k := len(parts) - 1; k > 0; k-- {
		if cached, ok := img.dirCache[strings.Join(parts[:k], "/")]; ok {
			ino = cached
			start = k
			break
		}
	}
	for i := start; i < len(parts); i++ {
		dir, err := img.inode(ino)
		if err != nil {
			return 0, err
		}
		if dir.mode&modeType != modeDir {
			return 0, fmt.Errorf("%s: %w", "/"+strings.Join(parts[:i], "/"), fs.ErrNotExist)
		}
		if ino, err = img.lookup(ino, dir, parts[i]); err != nil {
			return 0, err
		}
		if ino == 0 {
			return 0, fmt.Errorf("%s: %w", fullName, fs.ErrNotExist)
		}
		img.dirCache[strings.Join(parts[:i+1], "/")] = ino
	}
	return ino, nil
}

func open(r io.ReaderAt, size int64) (*image, error) {
	sb := make([]byte, 1024)
	if size < 2048 {
		return nil, ErrNotExt4
	}
	if _, err := r.ReadAt(sb, 1024); err != nil && err != io.EOF {
		return nil, err
	}
	le := binary.LittleEndian
	if le.Uint16(sb[0x38:]) != 0xef53 {
		return nil, ErrNotExt4
	}
	logBlock := le.Uint32(sb[0x18:])
	if logBlock > 6 {
		return nil, fmt.Errorf("%w: block size 1024<<%d", ErrCorrupt, logBlock)
	}
	img := &image{
		r:              r,
		size:           size,
		blockSize:      1024 << logBlock,
		blocks:         uint64(le.Uint32(sb[0x04:])),
		firstDataBlock: uint64(le.Uint32(sb[0x14:])),
		inodesCount:    le.Uint32(sb[0x00:]),
		inodesPerGroup: le.Uint32(sb[0x28:]),
		inodeSize:      128,
		descSize:       32,
		groupTables:    map[uint64]uint64{},
		inodes:         map[uint32]inode{},
		dirCache:       map[string]uint32{},
		dirIndex:       map[uint32]map[string]uint32{},
		dirEntries:     map[uint32][]Entry{},
	}
	if le.Uint32(sb[0x4c:]) >= 1 {
		img.inodeSize = int64(le.Uint16(sb[0x58:]))
	}
	incompat := le.Uint32(sb[0x60:])
	if extra := incompat &^ incompatKnown; extra != 0 {
		return nil, fmt.Errorf("%w: incompat 0x%x", ErrUnsupported, extra)
	}
	img.hasFiletype = incompat&incompatFiletype != 0
	if incompat&incompat64Bit != 0 {
		img.blocks |= uint64(le.Uint32(sb[0x150:])) << 32
		img.descSize = int64(le.Uint16(sb[0xfe:]))
		if img.descSize < 64 {
			return nil, fmt.Errorf("%w: 64-bit group descriptor of %d bytes", ErrCorrupt, img.descSize)
		}
	}
	perGroup := uint64(le.Uint32(sb[0x20:]))
	switch {
	case img.inodeSize < 128 || img.inodeSize > img.blockSize || img.inodeSize&(img.inodeSize-1) != 0,
		img.descSize > img.blockSize, img.inodesPerGroup == 0, perGroup == 0,
		img.firstDataBlock >= img.blocks:
		return nil, ErrCorrupt
	}
	img.groups = (img.blocks - img.firstDataBlock + perGroup - 1) / perGroup
	return img, nil
}

// read returns n bytes at off, which must lie inside the image.
func (img *image) read(off int64, n int64) ([]byte, error) {
	if off < 0 || n < 0 || off > img.size || n > img.size-off {
		return nil, ErrCorrupt
	}
	b := make([]byte, n)
	if _, err := img.r.ReadAt(b, off); err != nil && err != io.EOF {
		return nil, err
	}
	return b, nil
}

func (img *image) block(n uint64) ([]byte, error) {
	if n >= img.blocks || n > uint64(img.size/img.blockSize) {
		return nil, fmt.Errorf("%w: block %d", ErrCorrupt, n)
	}
	return img.read(int64(n)*img.blockSize, img.blockSize)
}

func (img *image) inode(ino uint32) (inode, error) {
	if ino == 0 || ino > img.inodesCount {
		return inode{}, fmt.Errorf("%w: inode %d", ErrCorrupt, ino)
	}
	if cached, ok := img.inodes[ino]; ok {
		return cached, nil
	}
	group := uint64(ino-1) / uint64(img.inodesPerGroup)
	index := int64(ino-1) % int64(img.inodesPerGroup)
	if group >= img.groups {
		return inode{}, fmt.Errorf("%w: inode %d", ErrCorrupt, ino)
	}
	le := binary.LittleEndian
	table, cached := img.groupTables[group]
	if !cached {
		gdt := int64(img.firstDataBlock+1)*img.blockSize + int64(group)*img.descSize
		desc, err := img.read(gdt, img.descSize)
		if err != nil {
			return inode{}, err
		}
		table = uint64(le.Uint32(desc[0x08:]))
		if img.descSize >= 64 {
			table |= uint64(le.Uint32(desc[0x28:])) << 32
		}
		if table >= img.blocks {
			return inode{}, fmt.Errorf("%w: inode table of group %d", ErrCorrupt, group)
		}
		img.groupTables[group] = table
	}
	var raw [128]byte
	off := int64(table)*img.blockSize + index*img.inodeSize
	if off < 0 || off > img.size || int64(len(raw)) > img.size-off {
		return inode{}, ErrCorrupt
	}
	if _, err := img.r.ReadAt(raw[:], off); err != nil && err != io.EOF {
		return inode{}, err
	}
	in := inode{
		mode:  le.Uint16(raw[0x00:]),
		size:  uint64(le.Uint32(raw[0x04:])) | uint64(le.Uint32(raw[0x6c:]))<<32,
		flags: le.Uint32(raw[0x20:]),
	}
	copy(in.block[:], raw[0x28:0x28+60])
	if len(img.inodes) < 4096 {
		img.inodes[ino] = in
	}
	return in, nil
}

// contents reads a file's bytes: holes and unwritten extents read as zeros.
func (img *image) contents(in inode) ([]byte, error) {
	if in.flags&inodeFlagInline != 0 {
		return nil, fmt.Errorf("%w: inline data", ErrUnsupported)
	}
	if in.size > uint64(img.size) {
		return nil, fmt.Errorf("%w: file of %d bytes in a %d-byte image", ErrCorrupt, in.size, img.size)
	}
	out := make([]byte, in.size)
	bs := uint64(img.blockSize)
	maxBlocks := uint64(img.size / img.blockSize)
	place := func(logical, physical, count uint64) error {
		if count == 0 {
			return nil
		}
		at := logical * bs
		if at >= in.size {
			return nil
		}
		// Clip count to the blocks that overlap [at, in.size).
		remBytes := in.size - at
		needBlocks := (remBytes + bs - 1) / bs
		if count > needBlocks {
			count = needBlocks
		}
		if physical >= img.blocks || count > img.blocks-physical || physical > maxBlocks || count > maxBlocks-physical {
			return fmt.Errorf("%w: block %d", ErrCorrupt, physical)
		}
		readBytes := min(count*bs, remBytes)
		physOff := int64(physical) * img.blockSize
		if physOff < 0 || int64(readBytes) > img.size-physOff {
			return fmt.Errorf("%w: block %d", ErrCorrupt, physical)
		}
		if _, err := img.r.ReadAt(out[at:at+readBytes], physOff); err != nil && err != io.EOF {
			return err
		}
		return nil
	}
	if in.flags&inodeFlagExtent != 0 {
		budget := 4096
		return out, img.walkExtents(in.block[:], maxExtentDepth, &budget, place)
	}
	return out, img.walkBlockMap(in.block[:], in.size, place)
}

// walkExtents visits the initialized leaf extents of the tree rooted in node.
func (img *image) walkExtents(node []byte, depthLeft int, budget *int, place func(logical, physical, count uint64) error) error {
	le := binary.LittleEndian
	if len(node) < 12 || le.Uint16(node[0:]) != extentMagic {
		return fmt.Errorf("%w: extent header", ErrCorrupt)
	}
	entries := int(le.Uint16(node[2:]))
	depth := int(le.Uint16(node[6:]))
	if 12+12*entries > len(node) || depth > depthLeft {
		return fmt.Errorf("%w: extent node", ErrCorrupt)
	}
	for i := 0; i < entries; i++ {
		*budget--
		if *budget < 0 {
			return fmt.Errorf("%w: extent tree too large", ErrCorrupt)
		}
		e := node[12+12*i:]
		if depth == 0 {
			length := uint64(le.Uint16(e[4:]))
			if length > 32768 {
				continue // unwritten: reads as zeros
			}
			start := uint64(le.Uint16(e[6:]))<<32 | uint64(le.Uint32(e[8:]))
			if err := place(uint64(le.Uint32(e[0:])), start, length); err != nil {
				return err
			}
			continue
		}
		child, err := img.block(uint64(le.Uint32(e[4:])) | uint64(le.Uint16(e[8:]))<<32)
		if err != nil {
			return err
		}
		if err := img.walkExtents(child, depth-1, budget, place); err != nil {
			return err
		}
	}
	return nil
}

// walkBlockMap visits the blocks of an ext2/3-style file: twelve direct
// pointers, then single, double and triple indirect blocks.
func (img *image) walkBlockMap(ptrs []byte, size uint64, place func(logical, physical, count uint64) error) error {
	le := binary.LittleEndian
	perBlock := uint64(img.blockSize / 4)
	want := (size + uint64(img.blockSize) - 1) / uint64(img.blockSize)
	var walk func(ptr uint64, level int, logical uint64) error
	walk = func(ptr uint64, level int, logical uint64) error {
		if ptr == 0 || logical >= want {
			return nil
		}
		if level == 0 {
			return place(logical, ptr, 1)
		}
		b, err := img.block(ptr)
		if err != nil {
			return err
		}
		span := uint64(1)
		for i := 1; i < level; i++ {
			span *= perBlock
		}
		for i := uint64(0); i < perBlock; i++ {
			if err := walk(uint64(le.Uint32(b[4*i:])), level-1, logical+i*span); err != nil {
				return err
			}
		}
		return nil
	}
	logical := uint64(0)
	for i := 0; i < 15; i++ {
		level := max(0, i-11)
		if err := walk(uint64(le.Uint32(ptrs[4*i:])), level, logical); err != nil {
			return err
		}
		span := uint64(1)
		for j := 0; j < level; j++ {
			span *= perBlock
		}
		logical += span
	}
	return nil
}

// scanDir visits every non-empty directory entry in dir until visit returns
// false or an error. It scans every block linearly, which also reads an
// htree-indexed directory: its index blocks look like empty entries.
func (img *image) scanDir(dir inode, visit func(ino uint32, fileType byte, name string) (bool, error)) error {
	if dir.size > maxDirBytes {
		return fmt.Errorf("%w: directory of %d bytes", ErrTooLarge, dir.size)
	}
	data, err := img.contents(dir)
	if err != nil {
		return err
	}
	le := binary.LittleEndian
	bs := int(img.blockSize)
	for blk := 0; blk+bs <= len(data); blk += bs {
		for off := 0; off < bs; {
			if bs-off < 8 {
				return fmt.Errorf("%w: directory entry", ErrCorrupt)
			}
			e := data[blk+off:]
			recLen := int(le.Uint16(e[4:]))
			nameLen := int(e[6])
			if recLen < 8 || recLen%4 != 0 || recLen > bs-off || nameLen > recLen-8 {
				return fmt.Errorf("%w: directory entry", ErrCorrupt)
			}
			if ino := le.Uint32(e[0:]); ino != 0 && nameLen > 0 {
				cont, err := visit(ino, e[7], string(e[8:8+nameLen]))
				if err != nil {
					return err
				}
				if !cont {
					return nil
				}
			}
			off += recLen
		}
	}
	return nil
}

// lookup returns the inode of the entry called name in dir, or 0.
func (img *image) lookup(dirIno uint32, dir inode, name string) (uint32, error) {
	if idx, ok := img.dirIndex[dirIno]; ok {
		return idx[name], nil
	}
	const maxCachedEntries = 16384
	idx := map[string]uint32{}
	cacheable := true
	var found uint32
	err := img.scanDir(dir, func(ino uint32, _ byte, entryName string) (bool, error) {
		if _, dup := idx[entryName]; !dup {
			if len(idx) < maxCachedEntries {
				idx[entryName] = ino
			} else {
				cacheable = false
			}
		}
		if entryName == name && found == 0 {
			found = ino
			if !cacheable {
				return false, nil
			}
		}
		return true, nil
	})
	if err != nil {
		if found != 0 {
			return found, nil
		}
		return 0, err
	}
	if cacheable {
		img.dirIndex[dirIno] = idx
	}
	return found, nil
}

func (img *image) list(dirIno uint32, dir inode) ([]Entry, error) {
	if cached, ok := img.dirEntries[dirIno]; ok {
		return slices.Clone(cached), nil
	}
	const maxCachedEntries = 16384
	seen := map[string]struct{}{}
	idx := map[string]uint32{}
	cacheIndex := true
	var out []Entry
	err := img.scanDir(dir, func(ino uint32, fileType byte, name string) (bool, error) {
		if _, dup := idx[name]; !dup {
			if len(idx) < maxCachedEntries {
				idx[name] = ino
			} else {
				cacheIndex = false
			}
		}
		if name == "." || name == ".." || strings.ContainsRune(name, '/') {
			return true, nil
		}
		if _, dup := seen[name]; dup {
			return true, nil
		}
		if img.hasFiletype && fileType != ftUnknown {
			switch fileType {
			case ftDir:
				seen[name] = struct{}{}
				out = append(out, Entry{Name: name, IsDir: true})
			case ftRegFile:
				seen[name] = struct{}{}
				out = append(out, Entry{Name: name, IsDir: false})
			}
			return true, nil
		}
		child, err := img.inode(ino)
		if err != nil {
			return false, err
		}
		switch child.mode & modeType {
		case modeDir:
			seen[name] = struct{}{}
			out = append(out, Entry{Name: name, IsDir: true})
		case modeRegular:
			seen[name] = struct{}{}
			out = append(out, Entry{Name: name, IsDir: false})
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if cacheIndex {
		img.dirIndex[dirIno] = idx
		img.dirEntries[dirIno] = slices.Clone(out)
	}
	return out, nil
}
