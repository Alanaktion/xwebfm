//go:build linux

package fsops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

// extentFS describes the filesystem an extent comparison runs on.
type extentFS struct {
	typ  string
	dev  uint64   // st_dev of the root (non-btrfs)
	fsid [16]byte // btrfs filesystem UUID, shared by all subvolumes
}

// sameFS reports whether the directory fd (O_PATH) with st is on fsys.
// btrfs subvolumes have their own st_dev, so btrfs compares the UUID.
func (e *extentFS) sameFS(fd int, st *unix.Stat_t, cache map[uint64]bool) bool {
	if st.Dev == e.dev {
		return true
	}
	if e.typ != "btrfs" {
		return false
	}
	if ok, seen := cache[st.Dev]; seen {
		return ok
	}
	ok := false
	if dfd, err := unix.Open(procPath(fd), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
		id, err := btrfsFSID(dfd)
		ok = err == nil && id == e.fsid
		unix.Close(dfd)
	}
	cache[st.Dev] = ok
	return ok
}

// extentRoot opens a comparison root and identifies its filesystem.
func (f *FS) extentRoot(p string) (extentFS, error) {
	fd, err := f.open(p, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return extentFS{}, err
	}
	defer unix.Close(fd)
	var sfs unix.Statfs_t
	if err := unix.Fstatfs(fd, &sfs); err != nil {
		return extentFS{}, &fs.PathError{Op: "statfs", Path: p, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return extentFS{}, &fs.PathError{Op: "stat", Path: p, Err: err}
	}
	e := extentFS{typ: fsTypes[int64(sfs.Type)], dev: st.Dev}
	switch e.typ {
	case "btrfs":
		if e.fsid, err = btrfsFSID(fd); err != nil {
			return extentFS{}, &fs.PathError{Op: "btrfs fs info", Path: p, Err: err}
		}
	case "xfs":
	default:
		name := e.typ
		if name == "" {
			name = fmt.Sprintf("0x%x", sfs.Type)
		}
		return extentFS{}, fmt.Errorf("%w: extent comparison needs btrfs or xfs, %s is on %s", ErrInvalidArgument, p, name)
	}
	return e, nil
}

// CheckExtentCompare validates the roots of an extent comparison: both
// directories, distinct, and on the same reflink-capable filesystem.
func (f *FS) CheckExtentCompare(src, ref string) (string, error) {
	src, ref = CleanPath(src), CleanPath(ref)
	if src == ref {
		return "", fmt.Errorf("%w: source and reference are the same folder", ErrInvalidArgument)
	}
	a, err := f.extentRoot(src)
	if err != nil {
		return "", err
	}
	b, err := f.extentRoot(ref)
	if err != nil {
		return "", err
	}
	if a.typ != b.typ || (a.typ == "btrfs" && a.fsid != b.fsid) || (a.typ != "btrfs" && a.dev != b.dev) {
		return "", fmt.Errorf("%w: %s and %s are on different filesystems, so they can't share extents", ErrInvalidArgument, src, ref)
	}
	return a.typ, nil
}

// refFile is a regular file of the reference tree.
type refFile struct {
	rel  string // path relative to the reference root
	size int64
	hash *[sha256.Size]byte
	err  bool
}

// ExtentCompare reports, for every regular file beneath src, whether its
// data is stored in extents shared with files beneath ref (reflinks,
// deduplication or hard links), duplicated as an identical copy, or
// missing. Both trees must be on one btrfs (any subvolumes) or xfs
// filesystem; other mounts inside them are skipped. Symlinks and special
// files are ignored.
func (f *FS) ExtentCompare(ctx context.Context, src, ref string, o ExtentCompareOptions, prog *Progress) (ExtentReport, error) {
	src, ref = CleanPath(src), CleanPath(ref)
	typ, err := f.CheckExtentCompare(src, ref)
	if err != nil {
		return ExtentReport{}, err
	}
	efs, err := f.extentRoot(src)
	if err != nil {
		return ExtentReport{}, err
	}
	rep := ExtentReport{Source: src, Reference: ref, FSType: typ}
	devOK := map[uint64]bool{}
	var buf fiemapBuf
	var exts []fileExtent

	// readExtents opens the regular file behind the O_PATH fd and returns
	// its extents, with the opened file for content reads.
	readExtents := func(fd int, p string) (*os.File, []fileExtent, error) {
		rfd, err := unix.Open(procPath(fd), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOATIME, 0)
		if err == unix.EPERM {
			rfd, err = unix.Open(procPath(fd), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		}
		if err != nil {
			return nil, nil, &fs.PathError{Op: "open", Path: p, Err: err}
		}
		file := os.NewFile(uintptr(rfd), p)
		exts, err = buf.fiemap(rfd, 0, exts[:0])
		if err == nil && pending(exts) {
			// Data not yet written back has no address; flush and retry.
			exts, err = buf.fiemap(rfd, fiemapFlagSync, exts[:0])
		}
		if err != nil {
			file.Close()
			return nil, nil, &fs.PathError{Op: "fiemap", Path: p, Err: err}
		}
		return file, exts, nil
	}

	// skip reports whether a directory should not be descended into: the
	// other root nested inside this one, or another filesystem.
	skip := func(fd int, p, root, other string, st *unix.Stat_t) bool {
		if p == other {
			return true
		}
		return p != root && !efs.sameFS(fd, st, devOK)
	}

	// 1. Index the reference tree.
	idx := newExtentIndex()
	var refs []refFile
	bySize := map[int64][]int32{}
	inodes := map[[2]uint64]int32{}
	err = f.walkTree(ctx, ref, func(fd int, p string, st *unix.Stat_t) error {
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			if skip(fd, p, ref, src, st) {
				return errSkipDir
			}
			return nil
		case unix.S_IFREG:
		default:
			return nil
		}
		prog.setCurrent(p)
		prog.entryDone()
		id := int32(len(refs))
		rel := strings.TrimPrefix(strings.TrimPrefix(p, ref), "/")
		refs = append(refs, refFile{rel: rel, size: st.Size})
		inodes[[2]uint64{st.Dev, st.Ino}] = id
		if st.Size > 0 {
			bySize[st.Size] = append(bySize[st.Size], id)
		}
		file, exts, err := readExtents(fd, p)
		if err != nil {
			refs[id].err = true
			return nil // the file just can't be matched by extent
		}
		file.Close()
		idx.add(id, exts)
		if idx.len() > maxRefExtents {
			return fmt.Errorf("the reference folder has more than %d extents; compare a smaller folder", maxRefExtents)
		}
		return nil
	})
	if err != nil {
		return rep, err
	}
	idx.freeze()
	rep.RefFiles = int64(len(refs))
	rep.RefExtents = int64(idx.len())

	// refHash returns the content hash of reference file id, computed once.
	refHash := func(id int32) *[sha256.Size]byte {
		r := &refs[id]
		if r.hash == nil && !r.err {
			p := path.Join(ref, r.rel)
			file, err := f.openRegular(p)
			if err == nil {
				var h *[sha256.Size]byte
				h, err = hashFile(ctx, file)
				file.Close()
				r.hash = h
			}
			r.err = err != nil
		}
		return r.hash
	}

	// 2. Measure each source file against the index.
	root := &ExtentNode{Name: path.Base(src), Type: TypeDir}
	dirs := map[string]*ExtentNode{src: root}
	var segs [][2]uint64
	err = f.walkTree(ctx, src, func(fd int, p string, st *unix.Stat_t) error {
		mode := st.Mode & unix.S_IFMT
		if mode == unix.S_IFDIR && skip(fd, p, src, ref, st) {
			return errSkipDir
		}
		if p == src || (mode != unix.S_IFDIR && mode != unix.S_IFREG) {
			return nil
		}
		parent := dirs[path.Dir(p)]
		if parent == nil {
			return nil
		}
		n := &ExtentNode{Name: path.Base(p), Type: fileType(st.Mode)}
		parent.Children = append(parent.Children, n)
		if mode == unix.S_IFDIR {
			dirs[p] = n
			return nil
		}
		prog.setCurrent(p)
		prog.entryDone()
		prog.addBytes(st.Size)
		n.Size = st.Size
		if id, ok := inodes[[2]uint64{st.Dev, st.Ino}]; ok {
			n.Status, n.Data, n.Shared, n.Match = ExtentShared, st.Size, st.Size, refs[id].rel
			return nil
		}
		file, exts, err := readExtents(fd, p)
		if err != nil {
			n.Status, n.Error = ExtentError, err.Error()
			return nil
		}
		defer file.Close()
		data, shared, unshareable, match := idx.match(exts, st.Size, &segs)
		n.Data, n.Shared = data, shared
		n.Inline = unshareable > 0 && unshareable == data
		if match >= 0 {
			n.Match = refs[match].rel
		}
		switch {
		case st.Size == 0 || data == 0:
			n.Status = ExtentEmpty
			return nil
		case shared == data:
			n.Status = ExtentShared
			return nil
		}
		if cands := bySize[st.Size]; len(cands) > 0 && (o.Copies || unshareable > 0) {
			h, err := hashFile(ctx, file)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				n.Status, n.Error = ExtentError, err.Error()
				return nil
			}
			for _, id := range cands {
				if rh := refHash(id); rh != nil && bytes.Equal(rh[:], h[:]) {
					n.Status, n.Match = ExtentCopy, refs[id].rel
					return nil
				}
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		if shared > 0 {
			n.Status = ExtentPartial
		} else {
			n.Status = ExtentMissing
		}
		return nil
	})
	if err != nil {
		return rep, err
	}
	root.rollup()
	rep.Root = root
	return rep, nil
}

// walkTree walks the tree at p (see walk).
func (f *FS) walkTree(ctx context.Context, p string, fn func(fd int, p string, st *unix.Stat_t) error) error {
	fd, err := f.open(p, unix.O_PATH|unix.O_NOFOLLOW)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return walk(ctx, fd, p, true, fn)
}

// pending reports whether any extent's location is not yet known.
func pending(exts []fileExtent) bool {
	for _, e := range exts {
		if e.Flags&(fiemapExtentDelalloc|fiemapExtentUnknown) != 0 && e.Flags&fiemapExtentDataInline == 0 {
			return true
		}
	}
	return false
}

// hashFile hashes file from the start, stopping if ctx is cancelled.
func hashFile(ctx context.Context, file *os.File) (*[sha256.Size]byte, error) {
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var off int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := file.ReadAt(buf, off)
		h.Write(buf[:n])
		off += int64(n)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return &sum, nil
}
