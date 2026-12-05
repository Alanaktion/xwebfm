package fsops

import "testing"

func TestExtentIndexMatch(t *testing.T) {
	x := newExtentIndex()
	x.add(0, []fileExtent{{Logical: 0, Physical: 1000, Length: 100}})
	x.add(1, []fileExtent{
		{Logical: 0, Physical: 1050, Length: 100}, // overlaps file 0
		{Logical: 100, Physical: 5000, Length: 64, Flags: fiemapExtentEncoded},
		{Logical: 0, Physical: 0, Length: 4096, Flags: fiemapExtentDataInline}, // not indexed
	})
	x.add(2, []fileExtent{{Logical: 0, Physical: 100, Length: 10}})
	x.freeze()
	if x.len() != 4 {
		t.Fatalf("len = %d, want 4", x.len())
	}
	var segs [][2]uint64
	cases := []struct {
		name                      string
		exts                      []fileExtent
		size                      int64
		data, shared, unshareable int64
		matched                   bool
	}{
		{"inside", []fileExtent{{Physical: 1010, Length: 50}}, 50, 50, 50, 0, true},
		{"union of overlapping ranges", []fileExtent{{Physical: 990, Length: 200}}, 200, 200, 150, 0, true},
		{"disjoint", []fileExtent{{Physical: 2000, Length: 50}}, 50, 50, 0, 0, false},
		{"before a long range", []fileExtent{{Physical: 50, Length: 60}}, 60, 60, 10, 0, true},
		{"encoded hit", []fileExtent{{Physical: 5000, Length: 128, Flags: fiemapExtentEncoded}}, 128, 128, 128, 0, true},
		{"encoded miss", []fileExtent{{Physical: 5004, Length: 128, Flags: fiemapExtentEncoded}}, 128, 128, 0, 0, false},
		{"inline", []fileExtent{{Length: 4096, Flags: fiemapExtentDataInline}}, 5, 5, 0, 5, false},
		{"last extent capped by size", []fileExtent{{Physical: 1000, Length: 4096}}, 30, 30, 30, 0, true},
		{"extent past EOF ignored", []fileExtent{{Logical: 100, Physical: 9000, Length: 10}}, 50, 0, 0, 0, false},
	}
	for _, c := range cases {
		data, shared, un, f := x.match(c.exts, c.size, &segs)
		if data != c.data || shared != c.shared || un != c.unshareable || (f >= 0) != c.matched {
			t.Errorf("%s: got data=%d shared=%d unshareable=%d file=%d, want %d/%d/%d matched=%v",
				c.name, data, shared, un, f, c.data, c.shared, c.unshareable, c.matched)
		}
	}
}

func TestExtentRollup(t *testing.T) {
	root := &ExtentNode{Type: TypeDir, Children: []*ExtentNode{
		{Name: "b", Type: TypeFile, Status: ExtentMissing, Size: 10, Data: 10},
		{Name: "a", Type: TypeDir, Children: []*ExtentNode{
			{Name: "x", Type: TypeFile, Status: ExtentShared, Size: 5, Data: 5, Shared: 5},
			{Name: "y", Type: TypeFile, Status: ExtentPartial, Size: 8, Data: 8, Shared: 3},
			{Name: "z", Type: TypeFile, Status: ExtentCopy, Size: 4, Data: 4},
		}},
	}}
	tot := root.rollup()
	want := ExtentTotals{Files: 4, Shared: 1, Copy: 1, Partial: 1, Missing: 1, Bytes: 27, SharedBytes: 8, CopyBytes: 4, MissingBytes: 15}
	if *tot != want {
		t.Errorf("totals = %+v, want %+v", *tot, want)
	}
	if root.Children[0].Name != "a" || root.Children[0].Totals.Files != 3 {
		t.Errorf("children not sorted or rolled up: %+v", root.Children[0])
	}
}
