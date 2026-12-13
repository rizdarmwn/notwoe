package notwoe

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/rizdarmwn/notwoe/internal/testimage"
)

type memRW struct {
	data []byte
}

func newMemRW(size int) *memRW { return &memRW{data: make([]byte, size)} }

func (m *memRW) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(m.data)) {
		return 0, fmt.Errorf("read out of range at %d", off)
	}
	n := copy(p, m.data[off:])
	if n < len(p) {
		return n, fmt.Errorf("short read")
	}
	return n, nil
}

func (m *memRW) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(m.data)) {
		return 0, fmt.Errorf("write out of range at %d", off)
	}
	n := copy(m.data[off:], p)
	if n < len(p) {
		return n, fmt.Errorf("short write")
	}
	return n, nil
}

func (m *memRW) Sync() error { return nil }

// corruptRW flips one byte inside writes that touch corruptAt.
type corruptRW struct {
	inner     *memRW
	corruptAt int64
}

func (c *corruptRW) WriteAt(p []byte, off int64) (int, error) {
	buf := append([]byte(nil), p...)
	if c.corruptAt >= off && c.corruptAt < off+int64(len(p)) {
		buf[c.corruptAt-off] ^= 0xFF
	}
	return c.inner.WriteAt(buf, off)
}

func (c *corruptRW) ReadAt(p []byte, off int64) (int, error) { return c.inner.ReadAt(p, off) }
func (c *corruptRW) Sync() error                             { return nil }

// wrapRW simulates fake-capacity flash: addresses alias onto a small backing.
type wrapRW struct {
	backing []byte
}

func (w *wrapRW) phys(off int64) int64 { return off % int64(len(w.backing)) }

func (w *wrapRW) WriteAt(p []byte, off int64) (int, error) {
	start := w.phys(off)
	n := copy(w.backing[start:], p)
	if n < len(p) {
		// Continue into the wrapped-around start, like real aliasing flash.
		n += copy(w.backing, p[n:])
	}
	return len(p), nil
}

func (w *wrapRW) ReadAt(p []byte, off int64) (int, error) {
	start := w.phys(off)
	n := copy(p, w.backing[start:])
	if n < len(p) {
		n += copy(p[n:], w.backing)
	}
	return len(p), nil
}

func (w *wrapRW) Sync() error { return nil }

type readErrRW struct {
	inner   *memRW
	failOff int64
}

func (r *readErrRW) WriteAt(p []byte, off int64) (int, error) { return r.inner.WriteAt(p, off) }
func (r *readErrRW) ReadAt(p []byte, off int64) (int, error) {
	if off >= r.failOff {
		return 0, fmt.Errorf("simulated read failure")
	}
	return r.inner.ReadAt(p, off)
}
func (r *readErrRW) Sync() error { return nil }

func TestFlashIntegrityOK(t *testing.T) {
	size := int64(5<<20 + 12345)
	rw := newMemRW(int(size))
	res, err := runFlashIntegrityCheck(rw, "mem", size, IntegrityOptions{Passes: 2})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !res.OK || res.BadRangeCount != 0 {
		t.Errorf("res=%+v", res)
	}
	if res.BytesChecked != 2*size {
		t.Errorf("BytesChecked=%d want %d", res.BytesChecked, 2*size)
	}
	if !strings.Contains(res.Summary(), "OK") {
		t.Errorf("summary=%q", res.Summary())
	}
}

func TestFlashIntegrityDetectsCorruption(t *testing.T) {
	size := int64(integrityChunkBytes + 100_000)
	rw := &corruptRW{inner: newMemRW(int(size)), corruptAt: integrityChunkBytes + 5000}
	res, err := runFlashIntegrityCheck(rw, "fake0", size, IntegrityOptions{Passes: 1})
	if err == nil {
		t.Fatalf("expected failure error")
	}
	if res.OK {
		t.Fatalf("expected not-OK result: %+v", res)
	}
	if len(res.BadRanges) == 0 || res.BadRanges[0].Offset != integrityChunkBytes {
		t.Errorf("bad ranges=%+v, want first at second chunk", res.BadRanges)
	}
	if !strings.Contains(res.Summary(), "FAILED") || !strings.Contains(err.Error(), "FAILED") {
		t.Errorf("summary=%q err=%v", res.Summary(), err)
	}
}

func TestFlashIntegrityDetectsCapacityWrap(t *testing.T) {
	// Logical 3 MiB device backed by 256 KiB of aliasing flash.
	rw := &wrapRW{backing: make([]byte, 256<<10)}
	size := int64(3 << 20)
	res, err := runFlashIntegrityCheck(rw, "wrap0", size, IntegrityOptions{Passes: 1})
	if err == nil || res.OK {
		t.Fatalf("capacity wrap not detected: res=%+v err=%v", res, err)
	}
	if res.BadRangeCount == 0 || res.BadBytes == 0 {
		t.Errorf("res=%+v", res)
	}
}

func TestFlashIntegrityDetectsReadError(t *testing.T) {
	size := int64(integrityChunkBytes + 5000)
	rw := &readErrRW{inner: newMemRW(int(size)), failOff: integrityChunkBytes}
	res, err := runFlashIntegrityCheck(rw, "fake0", size, IntegrityOptions{Passes: 1})
	if err == nil || res.OK {
		t.Fatalf("read error not detected: %+v err=%v", res, err)
	}
	found := false
	for _, b := range res.BadRanges {
		if strings.Contains(b.Reason, "read error") {
			found = true
		}
	}
	if !found {
		t.Errorf("no read-error range in %+v", res.BadRanges)
	}
}

func TestFlashIntegrityValidation(t *testing.T) {
	rw := newMemRW(1024)
	if _, err := runFlashIntegrityCheck(rw, "x", 1024, IntegrityOptions{Passes: 99}); err == nil {
		t.Errorf("passes=99 accepted")
	}
	if _, err := runFlashIntegrityCheck(rw, "x", 0, IntegrityOptions{}); err == nil {
		t.Errorf("size 0 accepted")
	}
	// Default passes = 1.
	res, err := runFlashIntegrityCheck(rw, "x", 1024, IntegrityOptions{})
	if err != nil || res.Passes != 1 {
		t.Errorf("default passes: res=%+v err=%v", res, err)
	}
}

func TestFillIntegrityPatternPositionsDiffer(t *testing.T) {
	a := make([]byte, 4096)
	b := make([]byte, 4096)
	fillIntegrityPattern(a, integritySeed(0, 0))
	fillIntegrityPattern(b, integritySeed(4096, 0))
	if bytes.Equal(a, b) {
		t.Errorf("patterns for different offsets are identical (capacity wrap would pass)")
	}
	c := make([]byte, 4096)
	fillIntegrityPattern(c, integritySeed(0, 1))
	if bytes.Equal(a, c) {
		t.Errorf("patterns for different passes are identical")
	}
}

func TestWindowsWriteWithIntegrityCheck(t *testing.T) {
	isoFiles, _ := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dev, _ := makeDeviceFile(t, 512<<20)
	res, err := WriteWindowsImage(src, dev, WindowsOptions{CheckIntegrity: true, IntegrityPasses: 1, Verify: false})
	if err != nil {
		t.Fatalf("WriteWindowsImage with integrity check: %v", err)
	}
	if !res.IntegrityChecked || res.IntegrityPasses != 1 {
		t.Errorf("res integrity=%v/%d", res.IntegrityChecked, res.IntegrityPasses)
	}
	if res.IntegrityBytes != dev.Size() {
		t.Errorf("IntegrityBytes=%d want device size %d", res.IntegrityBytes, dev.Size())
	}
}

func TestDDWriteWithIntegrityCheck(t *testing.T) {
	srcPath := writeTempImage(t, "src.img", patternBytes(91, 100_000))
	dev, _ := makeDeviceFile(t, 16<<20)
	res, err := WriteDDImage(srcPath, dev, DDOptions{CheckIntegrity: true})
	if err != nil {
		t.Fatalf("WriteDDImage with integrity check: %v", err)
	}
	if !res.IntegrityChecked || res.IntegrityPasses != 1 || res.IntegrityBytes != dev.Size() {
		t.Errorf("res=%+v devSize=%d", res, dev.Size())
	}
}
