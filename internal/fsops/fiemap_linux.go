//go:build linux

package fsops

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

// FIEMAP ioctl ABI (linux/fiemap.h); golang.org/x/sys doesn't define it.
const (
	fsIocFiemap = 0xC020660B // _IOWR('f', 11, struct fiemap)

	fiemapFlagSync = 0x1

	fiemapBatch = 256
)

type fiemapHeader struct {
	Start         uint64
	Length        uint64
	Flags         uint32
	MappedExtents uint32
	ExtentCount   uint32
	Reserved      uint32
}

type fiemapExtent struct {
	Logical    uint64
	Physical   uint64
	Length     uint64
	Reserved64 [2]uint64
	Flags      uint32
	Reserved   [3]uint32
}

// fiemapBuf is a reusable FIEMAP request buffer.
type fiemapBuf struct {
	hdr     fiemapHeader
	extents [fiemapBatch]fiemapExtent
}

// fiemap returns the data extents of the open file fd, appending to out.
// Holes are not reported. flags may include fiemapFlagSync.
func (b *fiemapBuf) fiemap(fd int, flags uint32, out []fileExtent) ([]fileExtent, error) {
	var start uint64
	for {
		b.hdr = fiemapHeader{Start: start, Length: ^uint64(0) - start, Flags: flags, ExtentCount: fiemapBatch}
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), fsIocFiemap, uintptr(unsafe.Pointer(b)))
		if errno != 0 {
			return out, errno
		}
		n := int(b.hdr.MappedExtents)
		if n == 0 {
			return out, nil
		}
		for _, e := range b.extents[:n] {
			out = append(out, fileExtent{Logical: e.Logical, Physical: e.Physical, Length: e.Length, Flags: e.Flags})
		}
		last := b.extents[n-1]
		if last.Flags&fiemapExtentLast != 0 {
			return out, nil
		}
		next := last.Logical + last.Length
		if next <= start {
			return out, nil // no progress; shouldn't happen
		}
		start = next
	}
}

// btrfsIocFsInfo is _IOR(0x94, 31, struct btrfs_ioctl_fs_info_args).
const btrfsIocFsInfo = 0x8400941F

type btrfsFsInfo struct {
	MaxID          uint64
	NumDevices     uint64
	FSID           [16]byte
	NodeSize       uint32
	SectorSize     uint32
	CloneAlignment uint32
	CsumType       uint16
	CsumSize       uint16
	Flags          uint64
	Generation     uint64
	MetadataUUID   [16]byte
	Reserved       [944]byte
}

// btrfsFSID returns the filesystem UUID of the btrfs holding the open file
// fd. Unlike st_dev and f_fsid it's the same for every subvolume.
func btrfsFSID(fd int) ([16]byte, error) {
	var info btrfsFsInfo
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), btrfsIocFsInfo, uintptr(unsafe.Pointer(&info)))
	if errno != 0 {
		return [16]byte{}, errno
	}
	return info.FSID, nil
}
