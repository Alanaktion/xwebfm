//go:build linux

package fsops

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// btrfsTestDir returns an empty directory on a btrfs filesystem mounted with
// zstd compression: $XWEBFM_TEST_BTRFS if set, otherwise a loopback image
// (root and mkfs.btrfs needed).
func btrfsTestDir(t *testing.T) string {
	t.Helper()
	if d := os.Getenv("XWEBFM_TEST_BTRFS"); d != "" {
		dir, err := os.MkdirTemp(d, "xwebfm-test-")
		must(t, err)
		t.Cleanup(func() { os.RemoveAll(dir) })
		return dir
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root (or XWEBFM_TEST_BTRFS) for a btrfs loopback mount")
	}
	mkfs, err := exec.LookPath("mkfs.btrfs")
	if err != nil {
		t.Skip("mkfs.btrfs not installed")
	}
	tmp := t.TempDir()
	img := filepath.Join(tmp, "fs.img")
	must(t, os.WriteFile(img, nil, 0o600))
	must(t, os.Truncate(img, 256<<20))
	if out, err := exec.Command(mkfs, "-q", img).CombinedOutput(); err != nil {
		t.Skipf("mkfs.btrfs: %v %s", err, out)
	}
	mnt := filepath.Join(tmp, "mnt")
	must(t, os.Mkdir(mnt, 0o755))
	if out, err := exec.Command("mount", "-o", "loop,compress=zstd", img, mnt).CombinedOutput(); err != nil {
		t.Skipf("mount: %v %s", err, out)
	}
	t.Cleanup(func() { exec.Command("umount", mnt).Run() })
	return mnt
}

func reflink(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	must(t, err)
	defer in.Close()
	out, err := os.Create(dst)
	must(t, err)
	defer out.Close()
	must(t, unix.IoctlFileClone(int(out.Fd()), int(in.Fd())))
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func TestExtentCompareBtrfs(t *testing.T) {
	mnt := btrfsTestDir(t)
	f, err := New(mnt, &Owners{})
	must(t, err)
	t.Cleanup(func() { f.Close() })
	src := filepath.Join(mnt, "downloads")
	ref := filepath.Join(src, "curated") // nested: must be skipped in src
	must(t, os.MkdirAll(filepath.Join(ref, "deep"), 0o755))
	must(t, os.MkdirAll(filepath.Join(src, "sub"), 0o755))
	w := func(p string, b []byte) { must(t, os.WriteFile(p, b, 0o644)) }

	w(filepath.Join(ref, "deep/full"), randomBytes(1<<20))
	reflink(t, filepath.Join(ref, "deep/full"), filepath.Join(src, "full"))

	text := bytes.Repeat([]byte("compressible line of text\n"), 40000)
	w(filepath.Join(ref, "text"), text)
	unix.Sync()
	reflink(t, filepath.Join(ref, "text"), filepath.Join(src, "sub/text"))

	// part: the first 256 KiB cloned from ref, the rest unique.
	w(filepath.Join(ref, "half"), randomBytes(512<<10))
	part := filepath.Join(src, "part")
	w(part, randomBytes(512<<10))
	{
		in, _ := os.Open(filepath.Join(ref, "half"))
		out, _ := os.OpenFile(part, os.O_WRONLY, 0)
		must(t, unix.IoctlFileCloneRange(int(out.Fd()), &unix.FileCloneRange{Src_fd: int64(in.Fd()), Src_length: 256 << 10}))
		in.Close()
		out.Close()
	}

	copyData := randomBytes(300 << 10)
	w(filepath.Join(ref, "copy"), copyData)
	w(filepath.Join(src, "copy"), copyData) // same content, separate extents
	w(filepath.Join(ref, "tiny"), []byte("hello"))
	w(filepath.Join(src, "tiny"), []byte("hello"))
	w(filepath.Join(src, "tinyonly"), []byte("unique"))
	w(filepath.Join(src, "new"), randomBytes(64<<10))
	w(filepath.Join(src, "empty"), nil)
	must(t, os.Link(filepath.Join(ref, "copy"), filepath.Join(src, "hard")))
	must(t, os.Symlink("full", filepath.Join(src, "link")))

	// A subvolume inside the source still counts as the same filesystem.
	if btrfs, err := exec.LookPath("btrfs"); err == nil {
		vol := filepath.Join(src, "vol")
		if exec.Command(btrfs, "subvolume", "create", vol).Run() == nil {
			reflink(t, filepath.Join(ref, "deep/full"), filepath.Join(vol, "full"))
		}
	}
	unix.Sync()

	rel := func(p string) string { return "/" + strings.TrimPrefix(p, mnt+"/") }
	run := func(copies bool) map[string]*ExtentNode {
		t.Helper()
		rep, err := f.ExtentCompare(context.Background(), rel(src), rel(ref), ExtentCompareOptions{Copies: copies}, &Progress{})
		must(t, err)
		if rep.FSType != "btrfs" {
			t.Errorf("fsType = %q", rep.FSType)
		}
		got := map[string]*ExtentNode{}
		var visit func(prefix string, n *ExtentNode)
		visit = func(prefix string, n *ExtentNode) {
			for _, c := range n.Children {
				got[prefix+c.Name] = c
				visit(prefix+c.Name+"/", c)
			}
		}
		visit("", rep.Root)
		return got
	}

	got := run(true)
	for k, n := range got {
		t.Logf("%-10s %-8s data=%d shared=%d inline=%v match=%q", k, n.Status, n.Data, n.Shared, n.Inline, n.Match)
	}
	want := map[string]ExtentStatus{
		"full": ExtentShared, "sub/text": ExtentShared, "part": ExtentPartial,
		"copy": ExtentCopy, "tiny": ExtentCopy, "tinyonly": ExtentMissing,
		"new": ExtentMissing, "empty": ExtentEmpty, "hard": ExtentShared,
	}
	if _, ok := got["vol"]; ok {
		want["vol/full"] = ExtentShared
	}
	for name, st := range want {
		n := got[name]
		if n == nil {
			t.Errorf("%s: missing from report", name)
			continue
		}
		if n.Status != st {
			t.Errorf("%s: status %q, want %q (data %d shared %d err %q)", name, n.Status, st, n.Data, n.Shared, n.Error)
		}
	}
	for _, name := range []string{"curated", "link"} {
		if got[name] != nil {
			t.Errorf("%s should not be in the report", name)
		}
	}
	if n := got["part"]; n != nil && (n.Shared != 256<<10 || n.Data != 512<<10) {
		t.Errorf("part: shared %d of %d, want %d of %d", n.Shared, n.Data, 256<<10, 512<<10)
	}
	if n := got["full"]; n != nil && n.Match != "deep/full" {
		t.Errorf("full: match %q", n.Match)
	}
	if n := got["tiny"]; n != nil && !n.Inline {
		t.Error("tiny: not marked inline")
	}
	if n := got["copy"]; n != nil && n.Match != "copy" {
		t.Errorf("copy: match %q", n.Match)
	}

	// Without content comparison, plain copies are missing, but inline
	// files are still compared.
	got = run(false)
	if got["copy"].Status != ExtentMissing || got["tiny"].Status != ExtentCopy {
		t.Errorf("copies off: copy=%q tiny=%q", got["copy"].Status, got["tiny"].Status)
	}

	if _, err := f.CheckExtentCompare(rel(src), rel(src)); err == nil {
		t.Error("same folder accepted")
	}
}

func TestExtentCompareRejectsOtherFS(t *testing.T) {
	f, dir := newTestFS(t)
	must(t, os.Mkdir(filepath.Join(dir, "a"), 0o755))
	must(t, os.Mkdir(filepath.Join(dir, "b"), 0o755))
	var st unix.Statfs_t
	must(t, unix.Statfs(dir, &st))
	if t := fsTypes[int64(st.Type)]; t == "btrfs" || t == "xfs" {
		return
	}
	if _, err := f.CheckExtentCompare("/a", "/b"); err == nil || !strings.Contains(err.Error(), "btrfs or xfs") {
		t.Errorf("err = %v", err)
	}
}
