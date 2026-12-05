package fsops

import (
	"sort"
)

// ExtentStatus says how much of a source file's data is present under the
// reference root.
type ExtentStatus string

const (
	// ExtentShared: all of the file's data is in extents shared with
	// reference files (reflinks, dedupe, or a hard link).
	ExtentShared ExtentStatus = "shared"
	// ExtentCopy: a reference file has identical content, but the data is
	// stored separately (a plain copy, or a small inline file).
	ExtentCopy ExtentStatus = "copy"
	// ExtentPartial: some, not all, of the data is shared.
	ExtentPartial ExtentStatus = "partial"
	// ExtentMissing: nothing is shared and no identical copy was found.
	ExtentMissing ExtentStatus = "missing"
	// ExtentEmpty: the file has no data.
	ExtentEmpty ExtentStatus = "empty"
	// ExtentError: the file couldn't be read.
	ExtentError ExtentStatus = "error"
)

// ExtentCompareOptions controls ExtentCompare.
type ExtentCompareOptions struct {
	// Copies compares the content of source files that aren't fully shared
	// with reference files of the same size, to find plain copies. Small
	// files stored inline (which can never share extents) are always
	// compared by content.
	Copies bool `json:"copies"`
}

// ExtentNode is a file or directory of the source tree in an ExtentReport.
type ExtentNode struct {
	Name   string       `json:"name"`
	Type   FileType     `json:"type"`
	Status ExtentStatus `json:"status,omitempty"` // files only
	Size   int64        `json:"size,omitempty"`
	// Data counts the bytes in data extents (holes excluded), Shared those
	// in extents shared with reference files.
	Data   int64 `json:"data,omitempty"`
	Shared int64 `json:"shared,omitempty"`
	// Match is a reference file (relative to the reference root) sharing
	// data with this one, or holding a copy of it.
	Match string `json:"match,omitempty"`
	// Inline is set for small files whose data is stored in metadata.
	Inline   bool          `json:"inline,omitempty"`
	Error    string        `json:"error,omitempty"`
	Totals   *ExtentTotals `json:"totals,omitempty"` // directories only
	Children []*ExtentNode `json:"children,omitempty"`
}

// ExtentTotals summarises the files beneath a directory.
type ExtentTotals struct {
	Files   int64 `json:"files"`
	Shared  int64 `json:"shared"`
	Copy    int64 `json:"copy"`
	Partial int64 `json:"partial"`
	Missing int64 `json:"missing"`
	Empty   int64 `json:"empty"`
	Errors  int64 `json:"errors"`
	// Bytes is the apparent size of all files. SharedBytes counts data in
	// shared extents, CopyBytes the size of files with an identical copy,
	// and MissingBytes the data that is neither.
	Bytes        int64 `json:"bytes"`
	SharedBytes  int64 `json:"sharedBytes"`
	CopyBytes    int64 `json:"copyBytes"`
	MissingBytes int64 `json:"missingBytes"`
}

func (t *ExtentTotals) add(o *ExtentTotals) {
	t.Files += o.Files
	t.Shared += o.Shared
	t.Copy += o.Copy
	t.Partial += o.Partial
	t.Missing += o.Missing
	t.Empty += o.Empty
	t.Errors += o.Errors
	t.Bytes += o.Bytes
	t.SharedBytes += o.SharedBytes
	t.CopyBytes += o.CopyBytes
	t.MissingBytes += o.MissingBytes
}

func (t *ExtentTotals) addFile(n *ExtentNode) {
	t.Files++
	t.Bytes += n.Size
	switch n.Status {
	case ExtentShared:
		t.Shared++
		t.SharedBytes += n.Shared
	case ExtentCopy:
		t.Copy++
		t.CopyBytes += n.Size
	case ExtentPartial:
		t.Partial++
		t.SharedBytes += n.Shared
		t.MissingBytes += n.Data - n.Shared
	case ExtentMissing:
		t.Missing++
		t.MissingBytes += max(n.Data, n.Size)
	case ExtentEmpty:
		t.Empty++
	case ExtentError:
		t.Errors++
	}
}

// rollup fills in Totals for n and every directory beneath it and sorts
// children by name.
func (n *ExtentNode) rollup() *ExtentTotals {
	t := &ExtentTotals{}
	for _, c := range n.Children {
		if c.Type == TypeDir {
			t.add(c.rollup())
		} else {
			t.addFile(c)
		}
	}
	sort.Slice(n.Children, func(i, j int) bool { return n.Children[i].Name < n.Children[j].Name })
	n.Totals = t
	return t
}

// ExtentReport is the result of ExtentCompare.
type ExtentReport struct {
	Source    string `json:"source"`
	Reference string `json:"reference"`
	FSType    string `json:"fsType"`
	// RefFiles and RefExtents describe the indexed reference tree.
	RefFiles   int64       `json:"refFiles"`
	RefExtents int64       `json:"refExtents"`
	Root       *ExtentNode `json:"root"`
}

// FIEMAP extent flags (linux/fiemap.h).
const (
	fiemapExtentLast       = 0x1
	fiemapExtentUnknown    = 0x2
	fiemapExtentDelalloc   = 0x4
	fiemapExtentEncoded    = 0x8
	fiemapExtentDataInline = 0x200
	fiemapExtentDataTail   = 0x400
)

// fileExtent is one data extent of a file as reported by FIEMAP.
type fileExtent struct {
	Logical, Physical, Length uint64
	Flags                     uint32
}

// maxRefExtents caps the reference index (~32 bytes per extent).
const maxRefExtents = 50_000_000

// extentIndex maps physical extent ranges of the reference tree to files.
type extentIndex struct {
	ranges []physRange // plain extents, sorted by start once frozen
	maxEnd []uint64    // maxEnd[i] = max(ranges[:i+1].end)
	// encoded (compressed) extents are matched by their start address:
	// btrfs reports the same address for every reference into one.
	encoded map[uint64]int32
}

type physRange struct {
	start, end uint64
	file       int32
}

func newExtentIndex() *extentIndex {
	return &extentIndex{encoded: map[uint64]int32{}}
}

func (x *extentIndex) len() int { return len(x.ranges) + len(x.encoded) }

// add indexes the shareable extents of file id.
func (x *extentIndex) add(id int32, exts []fileExtent) {
	for _, e := range exts {
		switch {
		case !shareable(e):
		case e.Flags&fiemapExtentEncoded != 0:
			if _, ok := x.encoded[e.Physical]; !ok {
				x.encoded[e.Physical] = id
			}
		default:
			x.ranges = append(x.ranges, physRange{e.Physical, e.Physical + e.Length, id})
		}
	}
}

// freeze sorts the index; call it once after the last add.
func (x *extentIndex) freeze() {
	sort.Slice(x.ranges, func(i, j int) bool { return x.ranges[i].start < x.ranges[j].start })
	x.maxEnd = make([]uint64, len(x.ranges))
	var m uint64
	for i, r := range x.ranges {
		m = max(m, r.end)
		x.maxEnd[i] = m
	}
}

// overlap returns how many bytes of [start, end) are covered by indexed
// ranges, and one file covering some of it (-1 if none).
func (x *extentIndex) overlap(start, end uint64, segs *[][2]uint64) (uint64, int32) {
	// Ranges starting at or after end can't overlap; walk back from there
	// while an earlier range could still reach start.
	i := sort.Search(len(x.ranges), func(i int) bool { return x.ranges[i].start >= end }) - 1
	file := int32(-1)
	*segs = (*segs)[:0]
	for ; i >= 0 && x.maxEnd[i] > start; i-- {
		r := x.ranges[i]
		if r.end <= start {
			continue
		}
		file = r.file
		*segs = append(*segs, [2]uint64{max(r.start, start), min(r.end, end)})
	}
	return unionLen(*segs), file
}

// unionLen returns the total length of the union of segments (sorting them).
func unionLen(segs [][2]uint64) uint64 {
	if len(segs) == 0 {
		return 0
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i][0] < segs[j][0] })
	var total uint64
	cur := segs[0]
	for _, s := range segs[1:] {
		if s[0] <= cur[1] {
			cur[1] = max(cur[1], s[1])
			continue
		}
		total += cur[1] - cur[0]
		cur = s
	}
	return total + cur[1] - cur[0]
}

// shareable reports whether an extent has an address that other files can
// reference: not inline, not delayed allocation, not of unknown location.
func shareable(e fileExtent) bool {
	return e.Flags&(fiemapExtentDataInline|fiemapExtentDelalloc|fiemapExtentUnknown|fiemapExtentDataTail) == 0 && e.Physical != 0
}

// extentMatch measures a source file's extents against the index. size is
// the file's apparent size, which caps the block-rounded last extent.
// unshareable counts data bytes that can only be matched by content.
func (x *extentIndex) match(exts []fileExtent, size int64, segs *[][2]uint64) (data, shared, unshareable int64, file int32) {
	file = -1
	for _, e := range exts {
		if int64(e.Logical) >= size {
			continue
		}
		length := min(e.Length, uint64(size)-e.Logical)
		data += int64(length)
		switch {
		case !shareable(e):
			unshareable += int64(length)
		case e.Flags&fiemapExtentEncoded != 0:
			if f, ok := x.encoded[e.Physical]; ok {
				shared += int64(length)
				file = f
			}
		default:
			n, f := x.overlap(e.Physical, e.Physical+length, segs)
			shared += int64(n)
			if f >= 0 {
				file = f
			}
		}
	}
	return data, shared, unshareable, file
}
