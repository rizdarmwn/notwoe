package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/rizdarmwn/notwoe"
	"github.com/rizdarmwn/notwoe/internal/testimage"
)

// permDenied reports whether opening path read-write is actually denied
// (false when running as root or on a platform without POSIX modes).
func permDenied(path string) bool {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return true
	}
	f.Close()
	return false
}

// permDeniedInit reports whether the current user is actually denied by
// file permissions (false as root / on Windows), for tests that chmod
// a device file to 0000 before interacting with the view.
func permDeniedInit(t *testing.T) bool {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "permprobe-*")
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	f.Close()
	if err := os.Chmod(name, 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(name, 0o644)
	probe, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return true
	}
	probe.Close()
	return false
}

func fillPattern(n int, b byte) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b + byte(i%251)
	}
	return out
}

func windowsTestISO(t *testing.T) string {
	t.Helper()
	img := testimage.Build([]testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: fillPattern(4096, 0xA0)},
		{Path: "efi/microsoft/boot/bcd", Data: []byte("BCD")},
		{Path: "bootmgr.efi", Data: []byte("BOOTMGR")},
		{Path: "sources/boot.wim", Data: fillPattern(8192, 0xB0)},
		{Path: "sources/install.wim", Data: fillPattern(32768, 0xC0)},
	}, "WINTEST", true, false)
	p := filepath.Join(t.TempDir(), "win.iso")
	if err := os.WriteFile(p, img, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func makeSparseFile(t *testing.T, size int64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "disk.img")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return p
}

func newTestApp(devicePath string, deviceSize int64, confirmSummary *string) *guiApp {
	a := newApp()
	fake := notwoe.DeviceInfo{Name: "fake0", Path: devicePath, Size: deviceSize, Removable: true, Model: "FakeDisk"}
	a.listDevices = func() ([]notwoe.DeviceInfo, error) { return []notwoe.DeviceInfo{fake}, nil }
	a.pickImage = func() (string, error) { return "", nil }
	a.confirm = func(_ *ui.Context, kind string, summaryRender func() string, _ bool) (string, bool) {
		if confirmSummary != nil && summaryRender != nil {
			*confirmSummary = summaryRender()
		}
		return "", true
	}
	return a
}

func waitFor(t *testing.T, tt *ui.Tester, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s; texts=%q status=%q", what, tt.Texts(), "")
}

func TestWarningFor(t *testing.T) {
	// modeIdx: 0 = DD, 1 = Windows.
	cases := []struct {
		name                       string
		modeIdx                    int
		isWindows, hasBoot, loaded bool
		wantSubstr                 string
	}{
		{"nothing loaded (dd)", 0, false, true, false, ""},
		{"nothing loaded (windows)", 1, true, true, false, ""},
		{"windows mode on windows", 1, true, true, true, ""},
		{"dd on windows", 0, true, true, true, "no EFI System Partition"},
		{"dd linux hybrid", 0, false, true, true, "hybrid bootable ISOs"},
		{"dd linux no boot entry", 0, false, false, true, "may not boot from USB at all"},
		{"windows mode on linux", 1, false, true, true, "not detected as one"},
		{"windows mode on linux no boot", 1, false, false, true, "not detected as one"},
	}
	for _, c := range cases {
		got := warningFor(c.modeIdx, c.isWindows, c.hasBoot, c.loaded)
		if c.wantSubstr == "" {
			if got != "" {
				t.Errorf("%s: got %q want empty", c.name, got)
			}
			continue
		}
		if !strings.Contains(got, c.wantSubstr) {
			t.Errorf("%s: got %q want substring %q", c.name, got, c.wantSubstr)
		}
		if !strings.Contains(got, "byte for byte") && c.modeIdx == 0 {
			t.Errorf("%s: DD warnings should mention byte for byte copy: %q", c.name, got)
		}
	}
}

func TestRemovableOnly(t *testing.T) {
	devs := []notwoe.DeviceInfo{
		{Path: "/dev/sda", Removable: false},
		{Path: "/dev/sdb", Removable: true},
		{Path: "/dev/sdc", Removable: true},
		{Path: "/dev/nvme0n1", Removable: false},
	}
	got := removableOnly(devs)
	if len(got) != 2 || got[0].Path != "/dev/sdb" || got[1].Path != "/dev/sdc" {
		t.Errorf("removableOnly = %+v, want sdb+sdc", got)
	}
	if got := removableOnly(nil); got != nil {
		t.Errorf("removableOnly(nil) = %+v, want nil", got)
	}
}

func TestAutoModeText(t *testing.T) {
	cases := []struct {
		name                          string
		modeIsAuto, isWindows, loaded bool
		want                          string
	}{
		{"not loaded", false, false, false, "Choose an image"},
		{"auto windows", true, true, true, "Automatic: Windows mode"},
		{"auto dd", true, false, true, "Automatic: DD mode"},
		{"manual", false, true, true, "selected manually"},
	}
	for _, c := range cases {
		if got := autoModeText(c.modeIsAuto, c.isWindows, c.loaded); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q want substring %q", c.name, got, c.want)
		}
	}
}

// openAdvanced expands the "Advanced options" spoiler that hides the
// Windows options, verify/flash checkboxes and overrides.
func openAdvanced(t *testing.T, tt *ui.Tester) {
	t.Helper()
	// The trigger sits below the fold; where exactly it becomes
	// clickable varies with footer state (Retry button vs slim link),
	// so search for it, then normalize the scroll offset to 320 DIPs
	// so callers' own scroll amounts stay deterministic.
	pt := ui.Point{X: 380, Y: 300}
	tt.Scroll(pt, 0, -100000)
	opened := false
	for i := 0; i < 16 && !opened; i++ {
		if err := tt.Click("Advanced options"); err == nil {
			opened = true
			break
		}
		tt.Scroll(pt, 0, 60)
	}
	if !opened {
		t.Fatalf("open advanced options: trigger never clickable (texts=%q)", tt.Texts())
	}
	tt.Scroll(pt, 0, -100000)
	tt.Scroll(pt, 0, 320)
	// Let the panel's open animation settle before callers scroll/click
	// to controls deep inside it.
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
}

// scrollClick clicks name, scrolling down in steps until it becomes
// clickable. Fixed scroll amounts tuned on one platform's font metrics
// miss on another (CI runs Linux/macOS/Windows), so search instead.
func scrollClick(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	for i := 0; i < 48; i++ {
		if err := tt.Click(name); err == nil {
			return
		}
		tt.Scroll(ui.Point{X: 380, Y: 300}, 0, 60)
	}
	t.Fatalf("scrollClick %q: never clickable (texts=%q)", name, tt.Texts())
}

func checkClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
	if u := tt.OwnedWrites(); len(u) > 0 {
		t.Errorf("owned writes: %v", u)
	}
}

func TestViewWindowsAutoWrite(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 1<<30)
	var summary string
	a := newTestApp(devicePath, 1<<30, &summary)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows detection + auto-selected Windows mode", func() bool {
		return tt.HasText("Windows installation media") && tt.HasText("Automatic: Windows mode")
	})
	if a.modeIdx.Peek() != 1 {
		t.Errorf("modeIdx=%d want Windows (1) auto-selected", a.modeIdx.Peek())
	}
	if a.espSize.Peek() != "256MiB" || a.deviceSize.Peek() != "1GiB" {
		t.Errorf("size defaults esp=%q device=%q want 256MiB/1GiB", a.espSize.Peek(), a.deviceSize.Peek())
	}
	if tt.HasText("DD mode copies") || tt.HasText("may not boot") {
		t.Errorf("unexpected warning for Windows media in Windows mode; texts=%q", tt.Texts())
	}

	// Pick the fake device from the Select popup.
	fake := notwoe.DeviceInfo{Path: devicePath, Size: 1 << 30, Removable: true, Model: "FakeDisk"}
	if err := tt.Click("Device"); err != nil {
		t.Fatalf("open device select: %v (texts=%q)", err, tt.Texts())
	}
	tt.Frame()
	if err := tt.Click(deviceLabel(fake)); err != nil {
		t.Fatalf("choose device: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "device path from select", func() bool { return a.devicePath.Peek() == devicePath })

	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "write completion", func() bool { return !a.writing.Peek() && a.statusKind.Peek() == 2 })
	if !tt.HasText("Done") {
		t.Fatalf("expected Done status, texts=%q status=%q", tt.Texts(), a.status.Peek())
	}
	if !tt.HasText("100%") {
		t.Errorf("progress percentage not shown after completion; texts=%q", tt.Texts())
	}
	if !strings.Contains(summary, "Mode:   Windows (partitioned)") {
		t.Errorf("auto mode did not resolve to windows; summary:\n%s", summary)
	}
	if !strings.Contains(summary, "Format: ESP FAT32 + data exFAT") {
		t.Errorf("summary does not show the default exFAT data format:\n%s", summary)
	}
	if !strings.Contains(summary, "WIPED CLEAN") {
		t.Errorf("summary does not carry the wipe warning:\n%s", summary)
	}
	if a.dataFormatIdx.Peek() != 0 {
		t.Errorf("dataFormatIdx=%d want exFAT default (0)", a.dataFormatIdx.Peek())
	}
	raw, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 1024 || string(raw[512:520]) != "EFI PART" {
		t.Errorf("device does not start with a GPT header")
	}
	checkClean(t, tt)
}

func TestViewDDWrite(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello dd\n")},
		{Path: "BIG.BIN", Data: fillPattern(100_000, 0x44)},
	}, "DDVOL", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	// This synthetic image has no El Torito boot entry, so the DD warning
	// must be the strong form, and DD must be auto-selected.
	waitFor(t, tt, "image inspected + DD warning + auto DD", func() bool {
		return tt.HasText("ISO9660") && tt.HasText("may not boot from USB at all") && tt.HasText("Automatic: DD mode")
	})
	if a.modeIdx.Peek() != 0 || !a.modeIsAuto.Peek() {
		t.Errorf("modeIdx=%d modeIsAuto=%v want DD auto-selected", a.modeIdx.Peek(), a.modeIsAuto.Peek())
	}
	if a.deviceSize.Peek() != "1MiB" {
		t.Errorf("device size default=%q want 1MiB (image rounded up)", a.deviceSize.Peek())
	}
	if a.espSize.Peek() != "" {
		t.Errorf("ESP size default=%q want empty for DD image", a.espSize.Peek())
	}
	if !tt.HasText("This image may not boot from USB at all") {
		t.Errorf("plain warning lead missing; texts=%q", tt.Texts())
	}

	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })

	tt.Scroll(ui.Point{X: 380, Y: 300}, 0, 240)
	if err := tt.Click("DD (raw copy)"); err != nil {
		t.Fatalf("choose DD segment: %v (texts=%q)", err, tt.Texts())
	}
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v", err)
	}
	waitFor(t, tt, "dd completion", func() bool { return !a.writing.Peek() && a.statusKind.Peek() == 2 })
	got, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:len(img)], img) {
		t.Errorf("device bytes do not match image")
	}
	if !tt.HasText("DD mode") {
		t.Errorf("expected DD mode status, texts=%q", tt.Texts())
	}
	checkClean(t, tt)
}

func TestViewInvalidImageShowsError(t *testing.T) {
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(filepath.Join(t.TempDir(), "does-not-exist.iso"))
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "error status", func() bool { return a.statusKind.Peek() == 1 })
	if a.status.Peek() == "" {
		t.Fatalf("expected an error status message")
	}
	checkClean(t, tt)
}

func TestViewManualModeOverride(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello\n")},
	}, "LINVOL", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "auto-selected DD", func() bool { return tt.HasText("Automatic: DD mode") })

	// Manually choosing Windows overrides the auto-selection and switches
	// the warning to the Windows-mode-on-non-Windows text.
	tt.Scroll(ui.Point{X: 380, Y: 300}, 0, 240)
	if err := tt.Click("Windows (partitioned)"); err != nil {
		t.Fatalf("choose Windows segment: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "manual Windows mode + warning", func() bool {
		return a.modeIdx.Peek() == 1 && !a.modeIsAuto.Peek() &&
			tt.HasText("selected manually") && tt.HasText("not detected as one")
	})
	checkClean(t, tt)
}

func TestDeviceListAutoUpdates(t *testing.T) {
	devA := notwoe.DeviceInfo{Path: "/dev/sdb", Size: 8 << 30, Removable: true, Model: "StickA"}
	devB := notwoe.DeviceInfo{Path: "/dev/sdc", Size: 16 << 30, Removable: true, Model: "StickB"}
	devs := []notwoe.DeviceInfo{devA}

	a := newApp()
	a.listDevices = func() ([]notwoe.DeviceInfo, error) { return devs, nil }
	a.confirm = func(*ui.Context, string, func() string, bool) (string, bool) { return "", true }
	a.pickImage = func() (string, error) { return "", nil }
	tt := ui.NewTester(a.view, 760, 720)

	// Initial list shows A in the opened selector.
	if err := tt.Click("Device"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, "device A in selector", func() bool { return tt.HasText(deviceLabel(devA)) })
	// Choose A so the stale-selection path is exercised.
	if err := tt.Click(deviceLabel(devA)); err != nil {
		t.Fatalf("choose A: %v (texts=%q)", err, tt.Texts())
	}
	if a.devicePath.Peek() != devA.Path {
		t.Fatalf("devicePath=%q want %q after choosing A", a.devicePath.Peek(), devA.Path)
	}

	// Unplug A, plug in B. The 10s poll must pick both changes up without
	// any manual refresh: A's stale selection clears and, since A was the
	// auto-selected device (never manually overridden), B — now the first
	// device — is auto-selected in its place.
	devs = []notwoe.DeviceInfo{devB}
	tt.Advance(11 * time.Second)
	waitFor(t, tt, "first remaining device auto-selected", func() bool {
		return a.deviceChoice.Peek() == deviceLabel(devB) && a.devicePath.Peek() == devB.Path
	})

	if err := tt.Click("Device"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText(deviceLabel(devB)) {
		t.Errorf("newly plugged device B not in selector; texts=%q", tt.Texts())
	}
	if tt.HasText(deviceLabel(devA)) {
		t.Errorf("removed device A still in selector; texts=%q", tt.Texts())
	}
	checkClean(t, tt)
}

func TestViewSmallWindowResponsive(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello\n")},
	}, "SMALLVOL", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	// A small window: layout must adapt (compact padding, wrapping rows,
	// scrolling form) without losing controls.
	tt := ui.NewTester(a.view, 400, 520)

	if !tt.HasText("Write ISOs to drives") {
		t.Errorf("subtitle missing at small size; texts=%q", tt.Texts())
	}
	// The Refresh button exists only once the device list has loaded
	// (before that the section shows its loading placeholder).
	waitFor(t, tt, "refresh button after devices load", func() bool { return tt.HasText("Refresh") })
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "warning at small size", func() bool {
		return tt.HasText("may not boot from USB at all")
	})
	for _, want := range []string{"Write…", "DD (raw copy)", "Windows (partitioned)", "This image may not boot from USB at all"} {
		if !tt.HasText(want) {
			t.Errorf("small window missing %q; texts=%q", want, tt.Texts())
		}
	}
	checkClean(t, tt)
}

func TestViewImagePathShowsFullPath(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	// The box holds (and shows) the full path: no basename-only display
	// that would leave two same-named images indistinguishable.
	waitFor(t, tt, "image inspected, full path shown", func() bool {
		if !tt.HasText("Windows installation media") {
			return false
		}
		info, ok := tt.AccessByRole(ui.RoleTextField, "Image")
		return ok && info.Value == isoPath
	})
	if a.imagePath.Peek() != isoPath {
		t.Fatalf("imagePath=%q want full %q", a.imagePath.Peek(), isoPath)
	}
	checkClean(t, tt)
}

func TestViewFAT32DataSelection(t *testing.T) {
	isoPath := windowsTestISO(t) // small install.wim, FAT32-capable
	devicePath := makeSparseFile(t, 1<<30)
	a := newTestApp(devicePath, 1<<30, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "auto-selected Windows mode", func() bool {
		return tt.HasText("Automatic: Windows mode")
	})
	if a.dataFormatIdx.Peek() != 0 {
		t.Fatalf("dataFormatIdx=%d want exFAT default (0)", a.dataFormatIdx.Peek())
	}
	openAdvanced(t, tt)
	scrollClick(t, tt, "FAT32")
	waitFor(t, tt, "FAT32 selected without size warning", func() bool {
		return a.dataFormatIdx.Peek() == 1 && !tt.HasText("cannot store files over 4 GiB")
	})
	checkClean(t, tt)
}

func TestServicePrepareRejectsNonWindows(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "README.TXT", Data: []byte("hello")},
	}, "LINUXVOL", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devicePath := makeSparseFile(t, 512<<20)
	f, err := os.OpenFile(devicePath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xAB}, 2048), 0); err != nil {
		t.Fatal(err)
	}
	f.Close()

	prep, err := prepareWrite(writeRequest{
		imagePath: isoPath, devicePath: devicePath, mode: "windows",
		partitionStyle: "gpt", verify: true,
	})
	if err == nil {
		prep.close()
		t.Fatalf("expected rejection of non-Windows image in windows mode")
	}
	if !strings.Contains(err.Error(), "Windows installation") {
		t.Errorf("unexpected error: %v", err)
	}
	raw, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw[:2048], bytes.Repeat([]byte{0xAB}, 2048)) {
		t.Errorf("device modified despite rejection")
	}
}

func TestServiceExecutePermissionDenied(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	if err := os.Chmod(devicePath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(devicePath, 0o644) })
	if !permDenied(devicePath) {
		t.Skip("file permissions not enforced for this user/platform")
	}

	prep, err := prepareWrite(writeRequest{
		imagePath: isoPath, devicePath: devicePath, mode: "windows",
		partitionStyle: "gpt", verify: false,
	})
	if err != nil {
		t.Fatalf("prepareWrite: %v", err)
	}
	defer prep.close()
	if _, err := prep.execute(nil); err == nil {
		t.Fatalf("expected permission error from execute")
	} else if !isPermissionError(err) {
		t.Fatalf("error %T %v is not a permission error", err, err)
	}
}

func TestViewWrongPasswordReopensDialog(t *testing.T) {
	if !permDeniedInit(t) {
		t.Skip("file permissions not enforced for this user/platform")
	}
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	if err := os.Chmod(devicePath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(devicePath, 0o644) })

	a := newTestApp(devicePath, 512<<20, nil)
	var mu sync.Mutex
	var attempts []string
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (opResult, error) {
		mu.Lock()
		attempts = append(attempts, password)
		mu.Unlock()
		if password != "secret123" {
			return opResult{}, fmt.Errorf("%w: sudo: 1 incorrect password attempt", errAuthFailed)
		}
		if onProgress != nil {
			onProgress(1, "Writing data partition (exFAT)")
		}
		return opResult{text: "Done. Wrote test image (stubbed elevated write)"}, nil
	}
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	if err := tt.Click("Write\u2026"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "password dialog open", func() bool {
		return tt.HasText("Administrator password needed") && a.authOpen.Peek()
	})

	// Wrong password: dialog reopens with an inline error, field cleared.
	if err := tt.Click("Administrator password"); err != nil {
		t.Fatal(err)
	}
	tt.Type("wrongpw")
	if err := tt.Click("Authenticate & write"); err != nil {
		t.Fatalf("click authenticate: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "dialog reopened after wrong password", func() bool {
		return a.authOpen.Peek() && tt.HasText("Incorrect password")
	})
	if a.authPassword.Peek() != "" {
		t.Errorf("password field not cleared after failed attempt: %q", a.authPassword.Peek())
	}
	if !a.writing.Peek() {
		t.Errorf("writing should stay true across a password retry")
	}

	// Correct password on the retry succeeds.
	if err := tt.Click("Administrator password"); err != nil {
		t.Fatal(err)
	}
	tt.Type("secret123")
	if err := tt.Click("Authenticate & write"); err != nil {
		t.Fatalf("click authenticate (retry): %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "elevated success after retry", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2
	})
	mu.Lock()
	gotAttempts := append([]string(nil), attempts...)
	mu.Unlock()
	if len(gotAttempts) != 2 || gotAttempts[0] != "wrongpw" || gotAttempts[1] != "secret123" {
		t.Errorf("elevated attempts = %v, want [wrongpw secret123]", gotAttempts)
	}
	if !strings.Contains(a.status.Peek(), "stubbed elevated write") {
		t.Errorf("status=%q, want stubbed elevated result", a.status.Peek())
	}
	checkClean(t, tt)
}

func TestViewAuthCancelAndEscape(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	if err := os.Chmod(devicePath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(devicePath, 0o644) })
	if !permDenied(devicePath) {
		t.Skip("file permissions not enforced for this user/platform")
	}

	a := newTestApp(devicePath, 512<<20, nil)
	var calls atomic.Int32
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (opResult, error) {
		calls.Add(1)
		return opResult{text: "should not be called"}, nil
	}
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	if err := tt.Click("Write\u2026"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "password dialog open", func() bool { return a.authOpen.Peek() })

	// Cancel button path.
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("click cancel: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "cancelled via button", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 0 && strings.Contains(a.status.Peek(), "Cancelled. Nothing was written")
	})
	if calls.Load() != 0 {
		t.Errorf("elevated writer called %d times after Cancel, want 0", calls.Load())
	}

	// Escape path: reopen via a fresh Write, then Escape closes as cancel.
	if err := tt.Click("Write\u2026"); err != nil {
		t.Fatalf("click write again: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "password dialog reopened", func() bool { return a.authOpen.Peek() })
	tt.Key(0, ui.KeyEscape)
	waitFor(t, tt, "cancelled via Escape", func() bool {
		return !a.authOpen.Peek() && !a.writing.Peek() && a.statusKind.Peek() == 0 && strings.Contains(a.status.Peek(), "Nothing was written")
	})
	if calls.Load() != 0 {
		t.Errorf("elevated writer called %d times after Escape, want 0", calls.Load())
	}
	checkClean(t, tt)
}

func TestViewElevatedGenericErrorNoReopen(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	if err := os.Chmod(devicePath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(devicePath, 0o644) })
	if !permDenied(devicePath) {
		t.Skip("file permissions not enforced for this user/platform")
	}

	a := newTestApp(devicePath, 512<<20, nil)
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (opResult, error) {
		return opResult{}, fmt.Errorf("disk vanished mid-write")
	}
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	if err := tt.Click("Write\u2026"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "password dialog open", func() bool { return a.authOpen.Peek() })
	if err := tt.Click("Administrator password"); err != nil {
		t.Fatal(err)
	}
	tt.Type("secret123")
	if err := tt.Click("Authenticate & write"); err != nil {
		t.Fatalf("click authenticate: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "terminal elevated error", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 1 && strings.Contains(a.status.Peek(), "disk vanished")
	})
	if a.authOpen.Peek() {
		t.Errorf("password dialog reopened after a non-auth elevated error")
	}
	checkClean(t, tt)
}

func TestRunWriteHelperDirect(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	reqPath := filepath.Join(t.TempDir(), "req.json")
	progPath := filepath.Join(t.TempDir(), "prog.jsonl")
	req := writeRequest{
		imagePath:      isoPath,
		devicePath:     devicePath,
		mode:           "windows",
		partitionStyle: "gpt",
		dataFormat:     "exfat",
		verify:         true,
	}
	data, err := json.Marshal(fromRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reqPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runWriteHelper(reqPath, progPath); code != 0 {
		t.Fatalf("runWriteHelper exit=%d", code)
	}
	raw, err := os.ReadFile(progPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"finished":true`) || !strings.Contains(string(raw), "Wrote Windows image") {
		t.Errorf("progress file missing finished/result lines:\n%s", raw)
	}
	dev, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(dev) < 520 || string(dev[512:520]) != "EFI PART" {
		t.Errorf("device written by helper has no GPT header")
	}
}

func TestRunWriteHelperErrors(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "prog.jsonl")

	// Missing request file.
	if code := runWriteHelper(filepath.Join(dir, "missing.json"), prog); code != 1 {
		t.Fatalf("missing request: exit=%d want 1", code)
	}
	raw, err := os.ReadFile(prog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"error"`) {
		t.Errorf("progress file does not contain error line:\n%s", raw)
	}

	// Corrupt JSON request.
	badReq := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badReq, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	prog2 := filepath.Join(dir, "prog2.jsonl")
	if code := runWriteHelper(badReq, prog2); code != 1 {
		t.Fatalf("corrupt request: exit=%d want 1", code)
	}
	raw, err = os.ReadFile(prog2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"error"`) {
		t.Errorf("progress file does not contain error line:\n%s", raw)
	}
}

func TestViewInvalidESPSizeShowsError(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	a := newTestApp(devicePath, 512<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	openAdvanced(t, tt)
	scrollClick(t, tt, "ESP size")
	tt.Type("abc")
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "invalid ESP size error", func() bool {
		return a.espSizeErr.Peek() != "" && tt.HasText("Invalid ESP size")
	})
	checkClean(t, tt)
}

func TestViewDeviceTooSmallShowsError(t *testing.T) {
	// A 20 MiB install.wim cannot fit a 16 MiB device in Windows mode.
	img := testimage.Build([]testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: []byte("EFI")},
		{Path: "sources/boot.wim", Data: []byte("BOOTWIM")},
		{Path: "sources/install.wim", Data: fillPattern(20<<20, 0xC0)},
	}, "BIGVOL", true, false)
	isoPath := filepath.Join(t.TempDir(), "big.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "device too small error", func() bool {
		return a.statusKind.Peek() == 1 && strings.Contains(a.status.Peek(), "too small")
	})
	raw, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range raw[:4096] {
		if b != 0 {
			t.Fatalf("device byte %d = %02x, want untouched zeros", i, b)
		}
	}
	checkClean(t, tt)
}

func TestViewAutoSelectsFirstRemovableDevice(t *testing.T) {
	internal := notwoe.DeviceInfo{Path: "/dev/sda", Size: 512 << 30, Removable: false, Model: "InternalSSD"}
	usb1 := notwoe.DeviceInfo{Path: "/dev/sdb", Size: 16 << 30, Removable: true, Model: "StickOne"}
	usb2 := notwoe.DeviceInfo{Path: "/dev/sdc", Size: 32 << 30, Removable: true, Model: "StickTwo"}
	a := newApp()
	a.listDevices = func() ([]notwoe.DeviceInfo, error) {
		return []notwoe.DeviceInfo{internal, usb1, usb2}, nil
	}
	a.confirm = func(*ui.Context, string, func() string, bool) (string, bool) { return "", true }
	a.pickImage = func() (string, error) { return "", nil }
	tt := ui.NewTester(a.view, 760, 720)

	// First removable device is auto-selected without any interaction;
	// the internal disk is filtered out entirely. The auto-selection is
	// announced in the status line, never silent.
	waitFor(t, tt, "first removable auto-selected", func() bool {
		return a.devicePath.Peek() == usb1.Path && a.deviceChoice.Peek() == deviceLabel(usb1)
	})
	if !strings.Contains(a.status.Peek(), "Auto-selected device:") || !strings.Contains(a.status.Peek(), usb1.Path) {
		t.Errorf("auto-selection not announced; status=%q", a.status.Peek())
	}
	if tt.HasText("Select device here") {
		t.Errorf("placeholder shown despite available devices; texts=%q", tt.Texts())
	}
	checkClean(t, tt)
}

func TestViewNoDevicesPlaceholderAndManualPath(t *testing.T) {
	a := newApp()
	a.listDevices = func() ([]notwoe.DeviceInfo, error) {
		return []notwoe.DeviceInfo{{Path: "/dev/sda", Size: 512 << 30, Removable: false, Model: "InternalSSD"}}, nil
	}
	a.confirm = func(*ui.Context, string, func() string, bool) (string, bool) { return "", true }
	a.pickImage = func() (string, error) { return "", nil }
	tt := ui.NewTester(a.view, 760, 720)

	// No removable device: selector shows the placeholder sentinel.
	waitFor(t, tt, "no-device placeholder", func() bool {
		return a.deviceChoice.Peek() == noDevicePlaceholder && tt.HasText("Select device here")
	})
	if a.devicePath.Peek() != "" {
		t.Fatalf("devicePath=%q want empty with no devices", a.devicePath.Peek())
	}

	// Manual typing still works for a disk-image file path.
	manual := filepath.Join(t.TempDir(), "manual.img")
	if err := tt.Click("Device path"); err != nil {
		t.Fatal(err)
	}
	tt.Type(manual)
	waitFor(t, tt, "manual path typed", func() bool { return a.devicePath.Peek() == manual })
	checkClean(t, tt)
}

func TestViewInvalidClusterSizeShowsError(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	a := newTestApp(devicePath, 512<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	openAdvanced(t, tt)
	scrollClick(t, tt, "ESP cluster size")
	tt.Type("1000")
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	// "1000" parses as a size, so this is a backend layout refusal,
	// which surfaces in the status line (field errors are for values
	// that do not parse at all).
	waitFor(t, tt, "invalid cluster size error", func() bool {
		return a.statusKind.Peek() == 1 && strings.Contains(a.status.Peek(), "cluster")
	})
	checkClean(t, tt)
}

func TestViewUpdateAvailable(t *testing.T) {
	oldVersion := notwoe.Version
	notwoe.Version = "v0.1.0"
	t.Cleanup(func() { notwoe.Version = oldVersion })

	nextTag := "v9.9.9"
	a := newTestApp(makeSparseFile(t, 16<<20), 16<<20, nil)
	a.checkUpdate = func(ctx context.Context) (notwoe.ReleaseInfo, error) {
		return notwoe.ReleaseInfo{TagName: nextTag, HTMLURL: "https://example.invalid/releases/" + nextTag}, nil
	}
	tt := ui.NewTester(a.view, 760, 720)

	waitFor(t, tt, "update available shown", func() bool {
		return tt.HasText("Update available: v9.9.9")
	})
	// An available update links to its release page instead of sitting
	// as inert text.
	if !tt.HasText("Open release page") {
		t.Errorf("no release-page affordance for available update; texts=%q", tt.Texts())
	}
	if a.updateURL.Peek() == "" {
		t.Errorf("update URL not recorded for the release page button")
	}

	// Re-checking after the stubbed latest becomes the current version
	// flips the header to up-to-date.
	nextTag = "v0.1.0"
	if err := tt.Click("Check for updates"); err != nil {
		t.Fatalf("click check for updates: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "up to date after re-check", func() bool {
		return tt.HasText("Up to date (v0.1.0)")
	})
	checkClean(t, tt)
}

func TestViewRepairBootloader(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)

	// Pre-write a Windows layout with the backend, then corrupt the ESP.
	srcW, err := notwoe.OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	devW, err := notwoe.OpenBlockDevice(devicePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := notwoe.WriteWindowsImage(srcW, devW, notwoe.WindowsOptions{PartitionStyle: "gpt"}); err != nil {
		t.Fatal(err)
	}
	srcW.Close()
	devW.Close()
	f, err := os.OpenFile(devicePath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, 512), 1<<20); err != nil {
		t.Fatal(err)
	}
	f.Close()

	var summary string
	a := newTestApp(devicePath, 512<<20, &summary)
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected + device auto-selected", func() bool {
		return tt.HasText("Automatic: Windows mode") && a.devicePath.Peek() == devicePath
	})
	if err := tt.Click("Repair bootloader"); err != nil {
		t.Fatalf("click repair: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "bootloader repaired", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2 && tt.HasText("Bootloader repaired")
	})
	if !strings.Contains(summary, "EFI SYSTEM PARTITION") || !strings.Contains(summary, "untouched") {
		t.Errorf("repair summary does not scope the rewrite:\n%s", summary)
	}
	raw, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if raw[(1<<20)+510] != 0x55 || raw[(1<<20)+511] != 0xAA {
		t.Errorf("ESP boot sector signature not restored after GUI repair")
	}
	checkClean(t, tt)
}

func TestRunWriteHelperRepairDirect(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	srcW, err := notwoe.OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	devW, err := notwoe.OpenBlockDevice(devicePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := notwoe.WriteWindowsImage(srcW, devW, notwoe.WindowsOptions{PartitionStyle: "gpt"}); err != nil {
		t.Fatal(err)
	}
	srcW.Close()
	devW.Close()
	f, err := os.OpenFile(devicePath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, 512), 1<<20); err != nil {
		t.Fatal(err)
	}
	f.Close()

	reqPath := filepath.Join(t.TempDir(), "req.json")
	progPath := filepath.Join(t.TempDir(), "prog.jsonl")
	data, err := json.Marshal(fromRequest(writeRequest{
		imagePath: isoPath, devicePath: devicePath, mode: "windows",
		partitionStyle: "gpt", verify: true, action: "repair",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reqPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runWriteHelper(reqPath, progPath); code != 0 {
		t.Fatalf("runWriteHelper(repair) exit=%d", code)
	}
	raw, err := os.ReadFile(progPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "Bootloader repaired") {
		t.Errorf("progress file missing repair result:\n%s", raw)
	}
	devRaw, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if devRaw[(1<<20)+510] != 0x55 || devRaw[(1<<20)+511] != 0xAA {
		t.Errorf("ESP boot sector signature not restored by helper repair")
	}
}

func TestViewSingleFAT32Write(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 1<<30)
	var summary string
	a := newTestApp(devicePath, 1<<30, &summary)
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool {
		return tt.HasText("Automatic: Windows mode") && a.devicePath.Peek() == devicePath
	})
	openAdvanced(t, tt)
	scrollClick(t, tt, "Single FAT32")
	if a.dataFormatIdx.Peek() != 2 {
		t.Fatalf("dataFormatIdx=%d want 2 (Single FAT32)", a.dataFormatIdx.Peek())
	}
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "single-fat32 write completion", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2
	})
	if !strings.Contains(summary, "Format: single FAT32 partition") {
		t.Errorf("summary does not show single-FAT32 format:\n%s", summary)
	}
	raw, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 1024 || string(raw[512:520]) != "EFI PART" {
		t.Fatalf("device does not start with a GPT header")
	}
	// Exactly one partition, of ESP type.
	f, err := os.Open(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	parts, _, err := notwoe.ReadGPT(f, uint64(1<<30)/512)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 1 {
		t.Errorf("GPT partitions=%d want 1", len(parts))
	}
	checkClean(t, tt)
}

func TestViewLegacyBIOSWrite(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 1<<30)
	var summary string
	a := newTestApp(devicePath, 1<<30, &summary)
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool {
		return tt.HasText("Automatic: Windows mode") && a.devicePath.Peek() == devicePath
	})
	openAdvanced(t, tt)
	scrollClick(t, tt, "Legacy BIOS")
	if a.bootIdx.Peek() != 1 || a.partStyleIdx.Peek() != 1 {
		t.Fatalf("bootIdx=%d partStyleIdx=%d want legacy+MBR (1,1)", a.bootIdx.Peek(), a.partStyleIdx.Peek())
	}
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "legacy write completion", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2
	})
	if !strings.Contains(summary, "legacy BIOS") {
		t.Errorf("summary does not mention legacy boot:\n%s", summary)
	}
	raw, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	// MBR: partition 1 type 0x0C (FAT32), bootable, signature present, and
	// the first boot-code byte is CLI (0xFA) as assembled.
	if raw[0x1BE+4] != 0x0C || raw[0x1BE] != 0x80 {
		t.Errorf("MBR p1 type=0x%02x bootflag=0x%02x want 0x0c/0x80", raw[0x1BE+4], raw[0x1BE])
	}
	if raw[510] != 0x55 || raw[511] != 0xAA || raw[0] != 0xFA {
		t.Errorf("MBR signature/bootcode bytes wrong: sig=%02x%02x first=%02x", raw[510], raw[511], raw[0])
	}
	// ESP VBR boot code present at partition-1 offset + 90.
	if raw[(1<<20)+90] != 0xFA {
		t.Errorf("VBR boot code missing at ESP+90 (byte=%02x)", raw[(1<<20)+90])
	}
	checkClean(t, tt)
}

func TestViewUpdateCheckFailedRetry(t *testing.T) {
	oldVersion := notwoe.Version
	notwoe.Version = "v0.1.0"
	t.Cleanup(func() { notwoe.Version = oldVersion })

	failing := true
	a := newTestApp(makeSparseFile(t, 16<<20), 16<<20, nil)
	a.checkUpdate = func(ctx context.Context) (notwoe.ReleaseInfo, error) {
		if failing {
			return notwoe.ReleaseInfo{}, fmt.Errorf("network unreachable (stub)")
		}
		return notwoe.ReleaseInfo{TagName: "v0.1.0"}, nil
	}
	tt := ui.NewTester(a.view, 760, 720)

	waitFor(t, tt, "update check failed shown", func() bool {
		return tt.HasText("Update check failed")
	})
	// The failed state offers its own Retry right where the failure is.
	if !tt.HasText("Retry") {
		t.Fatalf("update failure shows no Retry button; texts=%q", tt.Texts())
	}

	failing = false
	if err := tt.Click("Retry"); err != nil {
		t.Fatalf("click retry: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "up to date after re-check", func() bool {
		return tt.HasText("Up to date (v0.1.0)")
	})
	checkClean(t, tt)
}

func TestViewModeControlsAccessible(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 1<<30)
	a := newTestApp(devicePath, 1<<30, nil)
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected + device auto-selected", func() bool {
		return tt.HasText("Automatic: Windows mode") && a.devicePath.Peek() == devicePath
	})

	// The Windows options live in the (closed-by-default) spoiler.
	openAdvanced(t, tt)

	// Every radio group in the MODE section has an accessible name.
	for _, group := range []string{"Write mode", "Partition style", "Boot mode", "Data format"} {
		if _, ok := tt.AccessByRole(ui.RoleRadioGroup, group); !ok {
			t.Errorf("radio group %q not found in accessibility tree", group)
		}
	}
	// Segment choices carry descriptive names.
	for _, seg := range []string{"DD (raw copy)", "Windows (partitioned)", "GPT", "MBR", "UEFI", "Legacy BIOS", "exFAT", "FAT32", "Single FAT32"} {
		if _, ok := tt.AccessNamed(seg); !ok {
			t.Errorf("segment %q not found in accessibility tree", seg)
		}
	}
	// The write-mode group explains the automatic selection.
	if info, ok := tt.AccessByRole(ui.RoleRadioGroup, "Write mode"); ok {
		if !strings.Contains(info.Description, "byte for byte") {
			t.Errorf("write mode description=%q, want byte for byte explanation", info.Description)
		}
	}
	// Inputs: names come from their visible labels; descriptions spell out
	// what the ISO-derived label and every "auto" default mean.
	fields := map[string]string{
		"Volume label":      "ISO's volume ID",
		"ESP size":          "automatic recommendation",
		"Device size":       "disk image file",
		"ESP cluster size":  "automatic recommended",
		"Data cluster size": "automatic recommended",
	}
	for name, wantDesc := range fields {
		info, ok := tt.AccessByRole(ui.RoleTextField, name)
		if !ok {
			t.Errorf("text field %q not found in accessibility tree", name)
			continue
		}
		if !strings.Contains(info.Description, wantDesc) {
			t.Errorf("field %q description=%q, want substring %q", name, info.Description, wantDesc)
		}
	}
	// The flash-check checkbox is named and explains fake-capacity detection.
	if info, ok := tt.AccessByRole(ui.RoleCheckBox, "Bad-block / flash integrity check before writing (slow)"); !ok {
		t.Errorf("flash check checkbox not found in accessibility tree")
	} else if !strings.Contains(info.Description, "fake-capacity") {
		t.Errorf("flash check description=%q", info.Description)
	}
	// Headings and action buttons are named.
	if info, ok := tt.AccessByRole(ui.RoleHeading, "MODE"); !ok {
		t.Errorf("MODE heading not found (info=%+v)", info)
	}
	for _, btn := range []string{"Browse…", "Refresh", "Check flash only", "Repair bootloader", "Write…"} {
		if _, ok := tt.AccessByRole(ui.RoleButton, btn); !ok {
			t.Errorf("button %q not found/named in accessibility tree", btn)
		}
	}
	// The footer re-check is a slim link, not a full button.
	if _, ok := tt.AccessByRole(ui.RoleLink, "Check for updates"); !ok {
		t.Errorf("check-for-updates link not found in accessibility tree")
	}
	// No button, text field, checkbox or radio group is unnamed.
	for _, n := range tt.AccessAll() {
		switch n.Role {
		case ui.RoleButton, ui.RoleTextField, ui.RoleCheckBox, ui.RoleRadioGroup:
			if n.Name == "" {
				t.Errorf("unnamed %v element (bounds=%v placeholder=%q)", n.Role, n.Bounds, n.Placeholder)
			}
		}
	}
	checkClean(t, tt)
}

func TestViewCheckFlashStandalone(t *testing.T) {
	devicePath := makeSparseFile(t, 16<<20)
	var summary string
	a := newTestApp(devicePath, 16<<20, &summary)
	tt := ui.NewTester(a.view, 760, 720)
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })

	if err := tt.Click("Check flash only"); err != nil {
		t.Fatalf("click check flash only: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "flash check completion", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2
	})
	if !tt.HasText("Flash integrity check OK") {
		t.Fatalf("expected OK status, texts=%q status=%q", tt.Texts(), a.status.Peek())
	}
	if !strings.Contains(summary, "FLASH INTEGRITY CHECK WILL OVERWRITE") {
		t.Errorf("check summary lacks destructive warning:\n%s", summary)
	}
	// The device was actually patterned (first bytes are not the old zeros).
	raw, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	allZero := true
	for _, b := range raw[:4096] {
		if b != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		t.Errorf("device still all zeros after flash check")
	}
	checkClean(t, tt)
}

func TestViewWriteWithFlashCheckCheckbox(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	var summary string
	a := newTestApp(devicePath, 512<<20, &summary)
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected + device auto-selected", func() bool {
		return tt.HasText("Automatic: Windows mode") && a.devicePath.Peek() == devicePath
	})
	openAdvanced(t, tt)
	scrollClick(t, tt, "Bad-block / flash integrity check before writing (slow)")
	if !a.checkFlash.Peek() {
		t.Fatalf("checkFlash signal not set by checkbox click")
	}
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "write with flash check completion", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2
	})
	if !strings.Contains(summary, "Flash check:") {
		t.Errorf("summary does not mention flash check:\n%s", summary)
	}
	if !strings.Contains(a.status.Peek(), "Flash integrity: OK") {
		t.Errorf("status=%q, want flash integrity result", a.status.Peek())
	}
	raw, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 1024 || string(raw[512:520]) != "EFI PART" {
		t.Errorf("device does not start with a GPT header after checked write")
	}
	checkClean(t, tt)
}

func TestRunWriteHelperCheckDirect(t *testing.T) {
	devicePath := makeSparseFile(t, 16<<20)
	reqPath := filepath.Join(t.TempDir(), "req.json")
	progPath := filepath.Join(t.TempDir(), "prog.jsonl")
	data, err := json.Marshal(fromRequest(writeRequest{
		devicePath: devicePath, checkIntegrity: true, integrityPasses: 1, action: "check",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reqPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runWriteHelper(reqPath, progPath); code != 0 {
		t.Fatalf("runWriteHelper(check) exit=%d", code)
	}
	raw, err := os.ReadFile(progPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "Flash integrity check OK") {
		t.Errorf("progress file missing check result:\n%s", raw)
	}
}

// The helper-side half of write cancellation: a cancel file next to the
// progress file stops a helper DD write with ErrCancelled.
func TestRunWriteHelperCancelled(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: fillPattern(100_000, 0x44)},
		{Path: "BIG.BIN", Data: fillPattern(8<<20, 0x45)},
	}, "CANCELVOL", true, false)
	isoPath := filepath.Join(t.TempDir(), "cancel.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devicePath := makeSparseFile(t, 16<<20)
	reqPath := filepath.Join(t.TempDir(), "req.json")
	progPath := filepath.Join(t.TempDir(), "prog.jsonl")
	data, err := json.Marshal(fromRequest(writeRequest{
		imagePath: isoPath, devicePath: devicePath, mode: "dd", verify: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reqPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	// Cancel before the helper starts copying; its first chunk check
	// must stop the write.
	if err := os.WriteFile(progPath+".cancel", []byte("cancel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runWriteHelper(reqPath, progPath); code != 1 {
		t.Fatalf("runWriteHelper(cancelled) exit=%d want 1", code)
	}
	raw, err := os.ReadFile(progPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "cancelled") {
		t.Errorf("progress file does not report the cancellation:\n%s", raw)
	}
}

func TestViewCancelWriteElevated(t *testing.T) {
	if !permDeniedInit(t) {
		t.Skip("file permissions not enforced for this user/platform")
	}
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	if err := os.Chmod(devicePath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(devicePath, 0o644) })
	if !permDenied(devicePath) {
		t.Skip("file permissions not enforced for this user/platform")
	}

	a := newTestApp(devicePath, 512<<20, nil)
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (opResult, error) {
		// Block until the user cancels, like a long elevated write.
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if a.cancelOp.Load() {
				return opResult{}, fmt.Errorf("writing ESP partition: %w", notwoe.ErrCancelled)
			}
			time.Sleep(5 * time.Millisecond)
		}
		return opResult{}, fmt.Errorf("stub elevated writer was never cancelled")
	}
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	if err := tt.Click("Write\u2026"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "password dialog open", func() bool { return a.authOpen.Peek() })
	if err := tt.Click("Administrator password"); err != nil {
		t.Fatal(err)
	}
	tt.Type("secret123")
	if err := tt.Click("Authenticate & write"); err != nil {
		t.Fatalf("click authenticate: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "cancel button visible while writing", func() bool {
		return a.writing.Peek() && tt.HasText("Cancel write")
	})
	if err := tt.Click("Cancel write"); err != nil {
		t.Fatalf("click cancel write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "cancelled status", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 1 && strings.Contains(a.status.Peek(), "partially written")
	})
	if a.authOpen.Peek() {
		t.Errorf("password dialog reopened after cancellation")
	}
	checkClean(t, tt)
}

func TestViewManualModePreservedAcrossImages(t *testing.T) {
	mkLinux := func(name string) string {
		img := testimage.Build([]testimage.File{
			{Path: "HELLO.TXT", Data: []byte("hello\n")},
		}, "LINVOL", true, false)
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, img, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first, second := mkLinux("one.iso"), mkLinux("two.iso")
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	// Before any image is loaded the MODE section is disabled.
	if info, ok := tt.AccessByRole(ui.RoleRadioGroup, "Write mode"); !ok {
		t.Fatalf("write mode group not found")
	} else if !info.Disabled {
		t.Errorf("write mode should be disabled before an image is loaded")
	}

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(first)
	waitFor(t, tt, "auto-selected DD", func() bool { return tt.HasText("Automatic: DD mode") })

	// Choose Windows manually, then load a different image: the manual
	// choice must survive (with its warning), not silently reset.
	tt.Scroll(ui.Point{X: 380, Y: 300}, 0, 240)
	if err := tt.Click("Windows (partitioned)"); err != nil {
		t.Fatalf("choose Windows segment: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "manual Windows mode", func() bool {
		return a.modeIdx.Peek() == 1 && !a.modeIsAuto.Peek()
	})
	a.imagePath.Set(second)
	waitFor(t, tt, "second image inspected, manual mode kept", func() bool {
		return tt.HasText("selected manually") && tt.HasText("not detected as one") &&
			a.modeIdx.Peek() == 1 && !a.modeIsAuto.Peek()
	})
	checkClean(t, tt)
}

func TestViewEditedSizesSurviveImageReload(t *testing.T) {
	first := windowsTestISO(t)
	second := windowsTestISO(t)
	devicePath := makeSparseFile(t, 1<<30)
	a := newTestApp(devicePath, 1<<30, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(first)
	waitFor(t, tt, "windows auto-selected with size defaults", func() bool {
		return tt.HasText("Automatic: Windows mode") && a.espSize.Peek() == "256MiB"
	})

	// Edit the ESP size, then load another image: the edit stands.
	openAdvanced(t, tt)
	scrollClick(t, tt, "ESP size")
	tt.Type("512MiB")
	edited := a.espSize.Peek()
	if edited == "256MiB" || edited == "" {
		t.Fatalf("ESP size edit did not register: %q", edited)
	}
	a.imagePath.Set(second)
	waitFor(t, tt, "second image inspected", func() bool {
		return tt.HasText("Windows installation media") && a.imagePath.Peek() == second
	})
	// Give the watch a frame to (wrongly) overwrite, then check.
	tt.Frame()
	if a.espSize.Peek() != edited {
		t.Errorf("ESP size overwritten on reload: got %q want edited %q", a.espSize.Peek(), edited)
	}
	checkClean(t, tt)
}

func TestForceHintText(t *testing.T) {
	cases := []struct {
		name              string
		modeIdx           int
		isWindows, loaded bool
		wantSubstr        string
	}{
		{"not loaded", 0, false, false, "mounted device"},
		{"windows on non-windows", 1, false, true, "will not boot as Windows Setup"},
		{"windows on windows", 1, true, true, "mounted device"},
		{"dd", 0, false, true, "smaller than the image"},
	}
	for _, c := range cases {
		if got := forceHintText(c.modeIdx, c.isWindows, c.loaded); !strings.Contains(got, c.wantSubstr) {
			t.Errorf("%s: got %q want substring %q", c.name, got, c.wantSubstr)
		}
	}
	// No image selected yet: the readiness line must say so.
	if got := readinessText("", "", 0, false); !strings.Contains(got, "Step 1") {
		t.Errorf("readinessText empty = %q", got)
	}
	if got := readinessText("/tmp/a.iso", "/dev/sdb", 1, true); !strings.Contains(got, "Ready: a.iso") || !strings.Contains(got, "Windows mode") {
		t.Errorf("readinessText ready = %q", got)
	}
}

func TestGuiVersion(t *testing.T) {
	manifest := []byte(`{"name":"notwoe","version":"0.2.1"}`)
	cases := []struct{ current, want string }{
		{"dev", "v0.2.1"},    // GUI build: fall back to mygo.json
		{"", "v0.2.1"},       // unset: same fallback
		{"v9.9.9", "v9.9.9"}, // link-time stamp wins
	}
	for _, c := range cases {
		if got := guiVersion(c.current, manifest); got != c.want {
			t.Errorf("guiVersion(%q) = %q, want %q", c.current, got, c.want)
		}
	}
	if got := guiVersion("dev", []byte("not json")); got != "dev" {
		t.Errorf("broken manifest: guiVersion = %q, want dev", got)
	}
	// The embedded manifest carries the packaged version.
	if got := guiVersion("dev", mygoJSON); !strings.HasPrefix(got, "v") || got == "v" {
		t.Errorf("embedded manifest version = %q, want a v-prefixed version", got)
	}
}

func TestUpdateButtonLabel(t *testing.T) {
	if got := updateButtonLabel("https://example.invalid/r", true); got != "Download AppImage update" {
		t.Errorf("AppImage label = %q", got)
	}
	if got := updateButtonLabel("https://example.invalid/r", false); got != "Open release page" {
		t.Errorf("regular label = %q", got)
	}
	if got := updateButtonLabel("", true); got != "Open release page" {
		t.Errorf("no-URL label = %q", got)
	}
}

// The auto appearance itself is set in main's WhenReady (calling
// Theme.SetSource needs the running app loop, so it cannot be
// exercised here); this pins that the view renders under a simulated
// dark desktop appearance.
// Regression: a helper that writes its finished line and exits
// between the GUI's progress poll and its done-channel check used to
// be reported as "elevated writer exited without a result".
func TestRunElevatedHelperFastFinishRace(t *testing.T) {
	orig := startElevatedHelper
	defer func() { startElevatedHelper = orig }()
	startElevatedHelper = func(reqFile, progFile, password string) (func() error, bool, error) {
		wrote := make(chan struct{})
		go func() {
			defer close(wrote)
			_ = os.WriteFile(progFile, []byte("{\"fraction\":1,\"phase\":\"done\",\"finished\":true,\"result\":\"Done. Wrote stubbed fast\"}\n"), 0o644)
		}()
		wait := func() error {
			<-wrote // exit only after the finished line is on disk
			return nil
		}
		return wait, true, nil
	}
	a := newApp()
	res, err := a.runElevatedHelper(writeRequest{imagePath: "x.iso", devicePath: "y.img"}, "pw", nil)
	if err != nil {
		t.Fatalf("runElevatedHelper err=%v, want the finished result", err)
	}
	if !strings.Contains(res.text, "stubbed fast") {
		t.Errorf("result=%q, want stubbed fast result", res.text)
	}
}

func TestIpcTempDir(t *testing.T) {
	// Even with TMPDIR pointing at a private dir (AppImage-style),
	// the IPC dir for the elevated helper must land in shared /tmp
	// on Unix, or the helper cannot open the progress file.
	t.Setenv("TMPDIR", "/nonexistent-private-tmpdir")
	dir, err := ipcTempDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if runtime.GOOS != "windows" && !strings.HasPrefix(dir, "/tmp/") {
		t.Errorf("ipc dir = %q, want under /tmp (ignoring TMPDIR)", dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o001 == 0 {
		t.Errorf("ipc dir mode %v: want other-traversable for the elevated helper", info.Mode().Perm())
	}
}

func TestViewDarkThemeRenders(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)
	tt.SetDark(true) // simulate a dark desktop appearance
	tt.Frame()
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected in dark appearance", func() bool {
		return tt.HasText("Automatic: Windows mode") && tt.HasText("Check for updates")
	})
	checkClean(t, tt)
}

func TestWindowsOptionsSummary(t *testing.T) {
	cases := []struct {
		name               string
		part, boot, format int
		esp                string
		verify             bool
		want               string
	}{
		{"defaults", 0, 0, 0, "", true, "Layout: GPT · UEFI boot · exFAT data · ESP auto · verify on"},
		{"mbr legacy fat32", 1, 1, 1, "512MiB", false, "Layout: MBR · legacy BIOS boot · FAT32 data · ESP 512MiB · verify off"},
		{"single has no ESP", 0, 0, 2, "512MiB", true, "Layout: GPT · UEFI boot · single FAT32 · verify on"},
	}
	for _, c := range cases {
		if got := windowsOptionsSummary(c.part, c.boot, c.format, c.esp, c.verify); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestConfirmText(t *testing.T) {
	cases := []struct{ kind, headline, verb string }{
		{"write", "Wipe this device clean and write the image?", "Write"},
		{"repair", "Rewrite only the EFI System Partition?", "Repair"},
		{"check", "Overwrite the whole device with test patterns?", "Check flash"},
		{"bulk", "Wipe these devices clean and write the image to each?", "Write all"},
		{"anything-else", "Wipe this device clean and write the image?", "Write"},
	}
	for _, c := range cases {
		h, v := confirmText(c.kind)
		if h != c.headline || v != c.verb {
			t.Errorf("confirmText(%q) = (%q, %q), want (%q, %q)", c.kind, h, v, c.headline, c.verb)
		}
	}
}

func TestPartitionFracAndParseSizeOr(t *testing.T) {
	if got := partitionFrac(256<<20, 1<<30); got != 0.25 {
		t.Errorf("partitionFrac quarter = %v, want 0.25", got)
	}
	if got := partitionFrac(2<<30, 1<<30); got != 1 {
		t.Errorf("partitionFrac oversize = %v, want 1", got)
	}
	if got := partitionFrac(0, 0); got != 0 {
		t.Errorf("partitionFrac zero = %v, want 0", got)
	}
	if got := parseSizeOr("512MiB", 1); got != 512<<20 {
		t.Errorf("parseSizeOr valid = %v", got)
	}
	if got := parseSizeOr("junk", 42); got != 42 {
		t.Errorf("parseSizeOr invalid = %v, want fallback 42", got)
	}
	if got := parseSizeOr("", 42); got != 42 {
		t.Errorf("parseSizeOr empty = %v, want fallback 42", got)
	}
}

func TestWarningLeadFor(t *testing.T) {
	cases := []struct {
		name                       string
		modeIdx                    int
		isWindows, hasBoot, loaded bool
		want                       string
	}{
		{"not loaded", 0, false, true, false, ""},
		{"windows mode on non-windows", 1, false, true, true, "will not boot as Windows Setup"},
		{"windows mode on windows", 1, true, true, true, ""},
		{"dd on windows", 0, true, true, true, "may not boot from USB in DD mode"},
		{"dd linux hybrid", 0, false, true, true, "whole device will be overwritten"},
		{"dd linux no boot entry", 0, false, false, true, "may not boot from USB at all"},
	}
	for _, c := range cases {
		if got := warningLeadFor(c.modeIdx, c.isWindows, c.hasBoot, c.loaded); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q want substring %q", c.name, got, c.want)
		}
	}
}

func TestSuccessLead(t *testing.T) {
	cases := []struct {
		name, result, want string
	}{
		{"windows verified", "Done. Wrote Windows image to /dev/sdb (gpt).\nVerification: SHA-256 read-back OK", "verified by SHA-256"},
		{"windows unverified", "Done. Wrote Windows image to /dev/sdb (gpt).", "verification was off"},
		{"dd verified", "Done. Wrote 1 GiB to /dev/sdb (DD mode).\nDevice SHA-256: abc (verified)", "byte for byte and verified"},
		{"dd unverified", "Done. Wrote 1 GiB to /dev/sdb (DD mode).", "verification was off"},
		{"repair verified", "Bootloader repaired: rewrote the ESP.\nVerification: SHA-256 read-back OK", "rewritten and verified"},
		{"repair unverified", "Bootloader repaired: rewrote the ESP.", "was rewritten"},
		{"flash ok", "Flash integrity check OK: 16 GiB checked in 1 pass(es), no bad blocks found", "No bad blocks were found"},
	}
	for _, c := range cases {
		if got := successLead(c.result); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q want substring %q", c.name, got, c.want)
		}
	}
}

func TestViewSizeFieldErrorAndFocus(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 512<<20)
	a := newTestApp(devicePath, 512<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	openAdvanced(t, tt)
	scrollClick(t, tt, "ESP size")
	tt.Type("abc")
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "ESP size field error", func() bool { return a.espSizeErr.Peek() != "" })
	if !strings.Contains(sizeErrText(a.espSizeErr.Peek(), "ESP size"), "512MiB") {
		t.Errorf("field error lacks the next step: %q (raw value %q)", sizeErrText(a.espSizeErr.Peek(), "ESP size"), a.espSizeErr.Peek())
	}
	info, ok := tt.AccessByRole(ui.RoleTextField, "ESP size")
	if !ok {
		t.Fatalf("ESP size field not found in accessibility tree")
	}
	if !info.Invalid {
		t.Errorf("ESP size field not marked invalid; info=%+v", info)
	}
	if !strings.Contains(info.Description, "Invalid ESP size") {
		t.Errorf("field description lacks the error message: %q", info.Description)
	}
	if !info.Focused {
		t.Errorf("offending field was not focused after the failed write")
	}

	// Typing in the field clears its error immediately.
	tt.Type("MiB")
	tt.Frame()
	if a.espSizeErr.Peek() != "" {
		t.Errorf("field error not cleared on edit: %q", a.espSizeErr.Peek())
	}
	checkClean(t, tt)
}

func TestViewSuccessPanelCopyResult(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 1<<30)
	a := newTestApp(devicePath, 1<<30, nil)
	var copied string
	a.copyText = func(s string) { copied = s }
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "success panel with verified lead", func() bool {
		return a.statusKind.Peek() == 2 && tt.HasText("Done. Written and verified by SHA-256 read-back. Bootable Windows media.")
	})
	if err := tt.Click("Copy result"); err != nil {
		t.Fatalf("click copy result: %v (texts=%q)", err, tt.Texts())
	}
	if copied != a.status.Peek() || copied == "" {
		t.Errorf("copied %q, want the full result %q", copied, a.status.Peek())
	}
	if !tt.HasText("Copied") {
		t.Errorf("copy feedback missing; texts=%q", tt.Texts())
	}
	checkClean(t, tt)
}

func TestViewKeyboardShortcuts(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 1<<30)
	a := newTestApp(devicePath, 1<<30, nil)
	a.pickImage = func() (string, error) { return isoPath, nil }
	tt := ui.NewTester(a.view, 760, 720)

	// Cmd/Ctrl+O opens the image picker (stubbed to pick our ISO).
	tt.Key(ui.Cmd, ui.KeyO)
	waitFor(t, tt, "image picked via shortcut", func() bool {
		return a.imagePath.Peek() == isoPath && tt.HasText("Automatic: Windows mode")
	})
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })

	// Cmd/Ctrl+Enter starts the write (confirm stubbed to accept).
	tt.Key(ui.Cmd, ui.KeyEnter)
	waitFor(t, tt, "write via shortcut completed", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2
	})
	checkClean(t, tt)
}

func TestViewRepairGatedForNonWindows(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello\n")},
	}, "LINVOL", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "linux image inspected + device auto-selected", func() bool {
		return tt.HasText("Automatic: DD mode") && a.devicePath.Peek() == devicePath
	})
	info, ok := tt.AccessByRole(ui.RoleButton, "Repair bootloader")
	if !ok {
		t.Fatalf("repair button not found")
	}
	if !info.Disabled {
		t.Errorf("repair should be disabled for a non-Windows image")
	}
	if !tt.HasText("Repair bootloader needs a Windows image") {
		t.Errorf("no visible reason for the disabled repair button; texts=%q", tt.Texts())
	}
	checkClean(t, tt)
}

func TestViewAdvancedSpoilerClosedByDefault(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 1<<30)
	a := newTestApp(devicePath, 1<<30, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Automatic: Windows mode") })

	// Closed by default: the normal flow (image, device, Write) needs
	// none of this, so ESP/cluster sizes and the overrides are absent.
	if a.advancedOpen.Peek() {
		t.Fatalf("advanced spoiler should start closed")
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "ESP size"); ok {
		t.Errorf("ESP size field present while spoiler is closed")
	}
	if _, ok := tt.AccessByRole(ui.RoleCheckBox, "Force system disk"); ok {
		t.Errorf("Force system disk present while spoiler is closed")
	}
	if _, ok := tt.AccessByRole(ui.RoleRadioGroup, "Data format"); ok {
		t.Errorf("data format group present while spoiler is closed")
	}
	// Verify stays in the main flow (it is a safety feature, not an
	// advanced tweak), even with the spoiler closed.
	if _, ok := tt.AccessByRole(ui.RoleCheckBox, "Verify written data (SHA-256 read-back)"); !ok {
		t.Errorf("Verify checkbox should be visible while spoiler is closed")
	}
	// The effective choices stay visible above the spoiler even while
	// their controls are collapsed (ESP size was auto-filled from the
	// image, so it reads as the concrete size, not "auto").
	if !tt.HasText("Layout: GPT · UEFI boot · exFAT data · ESP 256MiB · verify on") {
		t.Errorf("layout summary missing while spoiler closed; texts=%q", tt.Texts())
	}

	openAdvanced(t, tt)
	if _, ok := tt.AccessByRole(ui.RoleTextField, "ESP size"); !ok {
		t.Errorf("ESP size field missing after opening the spoiler")
	}
	if _, ok := tt.AccessByRole(ui.RoleCheckBox, "Force system disk"); !ok {
		t.Errorf("Force system disk missing after opening the spoiler")
	}
	checkClean(t, tt)
}

func TestBulkTargetsAndSummary(t *testing.T) {
	a := newApp()
	a.addBulkTarget("/dev/sdb")
	a.addBulkTarget("/dev/sdb") // duplicate ignored
	a.addBulkTarget("  /dev/sdc  ")
	a.addBulkTarget("") // empty ignored
	if got := a.bulkTargets.Peek(); len(got) != 2 || got[0] != "/dev/sdb" || got[1] != "/dev/sdc" {
		t.Fatalf("targets=%v, want [/dev/sdb /dev/sdc]", got)
	}
	a.removeBulkTarget("/dev/sdb")
	if got := a.bulkTargets.Peek(); len(got) != 1 || got[0] != "/dev/sdc" {
		t.Fatalf("after remove targets=%v", got)
	}
	// A removed device must be addable again.
	a.addBulkTarget("/dev/sdb")
	if got := a.bulkTargets.Peek(); len(got) != 2 || got[1] != "/dev/sdb" {
		t.Fatalf("after re-add targets=%v, want [/dev/sdc /dev/sdb]", got)
	}
	if got := bulkReadinessText("/x/ubuntu.iso", []string{"/dev/sdb"}, 0, true); !strings.Contains(got, "Ready: ubuntu.iso → 1 device (DD mode)") {
		t.Errorf("bulk readiness=%q", got)
	}
	if got := bulkReadinessText("/x/ubuntu.iso", nil, 1, true); !strings.Contains(got, "Step 2: tick at least one device") {
		t.Errorf("bulk readiness empty=%q", got)
	}
	text, kind := bulkSummary([]string{"/dev/sdb", "/dev/sdc"}, []string{"Done (verified)", ""}, []bool{true, false}, []error{nil, errTestBulk})
	if kind != 1 || !strings.Contains(text, "Bulk write complete: 1 of 2 devices succeeded") || !strings.Contains(text, "✗ /dev/sdc") {
		t.Errorf("bulkSummary=(%q,%d)", text, kind)
	}
}

var errTestBulk = errorString("boom")

type errorString string

func (e errorString) Error() string { return string(e) }

func TestViewBulkModeRemoveAndReadd(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello\n")},
	}, "READDVOL", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "DD auto + device staged", func() bool {
		return tt.HasText("Automatic: DD mode") && a.devicePath.Peek() == devicePath
	})
	if err := tt.Click("Bulk mode: write this image to several devices"); err != nil {
		t.Fatalf("enable bulk mode: %v (texts=%q)", err, tt.Texts())
	}
	// The "Partition layout" subheading belongs to Windows mode only:
	// it must not show in DD mode even with the spoiler open.
	openAdvanced(t, tt)
	if tt.HasText("Partition layout") {
		t.Errorf("partition layout heading visible in DD mode; texts=%q", tt.Texts())
	}
	// Back to the top so the tick clicks below search from offset 0.
	tt.Scroll(ui.Point{X: 380, Y: 300}, 0, -100000)
	// Tick the device: that alone selects it (no Add step).
	scrollClick(t, tt, devicePath)
	waitFor(t, tt, "device ticked", func() bool { return len(a.bulkTargets.Peek()) == 1 })

	scrollClick(t, tt, devicePath)
	waitFor(t, tt, "device unticked", func() bool { return len(a.bulkTargets.Peek()) == 0 })

	// Regression: re-ticking the just-unticked device must work.
	scrollClick(t, tt, devicePath)
	waitFor(t, tt, "device re-added", func() bool {
		got := a.bulkTargets.Peek()
		return len(got) == 1 && got[0] == devicePath
	})
	checkClean(t, tt)
}

func TestViewBulkModeWrite(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello bulk\n")},
	}, "BULKVOL", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devA := makeSparseFile(t, 16<<20)
	devB := makeSparseFile(t, 16<<20)
	// makeSparseFile uses the same name in fresh temp dirs per call.
	a := newApp()
	fakeA := notwoe.DeviceInfo{Path: devA, Size: 16 << 20, Removable: true, Model: "StickA"}
	fakeB := notwoe.DeviceInfo{Path: devB, Size: 16 << 20, Removable: true, Model: "StickB"}
	a.listDevices = func() ([]notwoe.DeviceInfo, error) { return []notwoe.DeviceInfo{fakeA, fakeB}, nil }
	a.pickImage = func() (string, error) { return "", nil }
	var confirmKind, confirmSummary string
	var confirmNeedsPw bool
	a.confirm = func(_ *ui.Context, kind string, summaryRender func() string, needsPw bool) (string, bool) {
		confirmKind, confirmSummary = kind, summaryRender()
		confirmNeedsPw = needsPw
		return "", true
	}
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "DD auto + first device staged", func() bool {
		return tt.HasText("Automatic: DD mode") && a.devicePath.Peek() == devA
	})
	if err := tt.Click("Bulk mode: write this image to several devices"); err != nil {
		t.Fatalf("enable bulk mode: %v (texts=%q)", err, tt.Texts())
	}
	// Tick both devices directly in the checklist.
	scrollClick(t, tt, devA)
	scrollClick(t, tt, devB)
	waitFor(t, tt, "bulk ready line", func() bool {
		return tt.HasText("Ready: linux.iso → 2 devices (DD mode)") && len(a.bulkTargets.Peek()) == 2
	})
	if err := tt.Click("Write to 2 devices…"); err != nil {
		t.Fatalf("click bulk write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "bulk completion", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2 && strings.Contains(a.status.Peek(), "Bulk write complete: 2 of 2")
	})
	if confirmKind != "bulk" || !strings.Contains(confirmSummary, devA) || !strings.Contains(confirmSummary, devB) {
		t.Errorf("bulk confirm kind=%q summary missing a device:\n%s", confirmKind, confirmSummary)
	}
	if confirmNeedsPw {
		t.Errorf("regular disk image files must not ask for a password in the warning dialog")
	}
	for _, dev := range []string{devA, devB} {
		got, err := os.ReadFile(dev)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got[:len(img)], img) {
			t.Errorf("%s: bulk contents mismatch", dev)
		}
	}
	checkClean(t, tt)
}

func TestViewBulkModeElevated(t *testing.T) {
	if !permDeniedInit(t) {
		t.Skip("file permissions not enforced for this user/platform")
	}
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello bulk elevated\n")},
	}, "BULKELEV", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devA := makeSparseFile(t, 16<<20)
	devB := makeSparseFile(t, 16<<20)
	for _, d := range []string{devA, devB} {
		if err := os.Chmod(d, 0o000); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = os.Chmod(devA, 0o644)
		_ = os.Chmod(devB, 0o644)
	})
	if !permDenied(devA) || !permDenied(devB) {
		t.Skip("file permissions not enforced for this user/platform")
	}
	a := newApp()
	fakeA := notwoe.DeviceInfo{Path: devA, Size: 16 << 20, Removable: true, Model: "StickA"}
	fakeB := notwoe.DeviceInfo{Path: devB, Size: 16 << 20, Removable: true, Model: "StickB"}
	a.listDevices = func() ([]notwoe.DeviceInfo, error) { return []notwoe.DeviceInfo{fakeA, fakeB}, nil }
	a.pickImage = func() (string, error) { return "", nil }
	a.confirm = func(*ui.Context, string, func() string, bool) (string, bool) { return "", true }
	var mu sync.Mutex
	var elevatedPaths []string
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (opResult, error) {
		mu.Lock()
		elevatedPaths = append(elevatedPaths, req.devicePath)
		mu.Unlock()
		if password != "secret123" {
			return opResult{}, fmt.Errorf("%w: sudo: 1 incorrect password attempt", errAuthFailed)
		}
		if onProgress != nil {
			onProgress(1, "Writing image (DD)")
		}
		return opResult{text: "Done. Wrote stubbed bulk image (DD mode, verified)", verified: true}, nil
	}
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "DD auto + first device staged", func() bool {
		return tt.HasText("Automatic: DD mode") && a.devicePath.Peek() == devA
	})
	if err := tt.Click("Bulk mode: write this image to several devices"); err != nil {
		t.Fatalf("enable bulk mode: %v (texts=%q)", err, tt.Texts())
	}
	scrollClick(t, tt, devA)
	scrollClick(t, tt, devB)
	if err := tt.Click("Write to 2 devices…"); err != nil {
		t.Fatalf("click bulk write: %v (texts=%q)", err, tt.Texts())
	}
	// Both in-process attempts fail on permissions; one password prompt
	// then covers both elevated writes.
	waitFor(t, tt, "password dialog open", func() bool { return a.authOpen.Peek() && a.pendingBulk != nil })
	if err := tt.Click("Administrator password"); err != nil {
		t.Fatal(err)
	}
	tt.Type("secret123")
	if err := tt.Click("Authenticate & write"); err != nil {
		t.Fatalf("authenticate: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "bulk elevated completion", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2 && strings.Contains(a.status.Peek(), "Bulk write complete: 2 of 2")
	})
	mu.Lock()
	defer mu.Unlock()
	if len(elevatedPaths) != 2 || elevatedPaths[0] != devA || elevatedPaths[1] != devB {
		t.Errorf("elevated paths=%v, want [%s %s]", elevatedPaths, devA, devB)
	}
	checkClean(t, tt)
}

func TestViewWindows11DownloadLink(t *testing.T) {
	a := newTestApp(makeSparseFile(t, 16<<20), 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)
	if _, ok := tt.AccessByRole(ui.RoleLink, "Need Windows 11? Download it from Microsoft ↗"); !ok {
		t.Errorf("Windows 11 download link missing; texts=%q", tt.Texts())
	}
	if !strings.Contains(windows11DownloadURL, "microsoft.com") || !strings.Contains(windows11DownloadURL, "windows11") {
		t.Errorf("unexpected download URL %q", windows11DownloadURL)
	}
	// Once an image is chosen the link retires: it earns its place only
	// for users who still need to fetch the ISO.
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type("/tmp/some-image.iso")
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleLink, "Need Windows 11? Download it from Microsoft ↗"); ok {
		t.Errorf("Windows 11 download link still visible after choosing an image")
	}
	checkClean(t, tt)
}

func TestViewBulkAuthEscapeCancelsBatch(t *testing.T) {
	if !permDeniedInit(t) {
		t.Skip("file permissions not enforced for this user/platform")
	}
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello bulk escape\n")},
	}, "BULKESC", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devA := makeSparseFile(t, 16<<20)
	devB := makeSparseFile(t, 16<<20)
	for _, d := range []string{devA, devB} {
		if err := os.Chmod(d, 0o000); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = os.Chmod(devA, 0o644)
		_ = os.Chmod(devB, 0o644)
	})
	if !permDenied(devA) || !permDenied(devB) {
		t.Skip("file permissions not enforced for this user/platform")
	}
	a := newApp()
	fakeA := notwoe.DeviceInfo{Path: devA, Size: 16 << 20, Removable: true, Model: "StickA"}
	fakeB := notwoe.DeviceInfo{Path: devB, Size: 16 << 20, Removable: true, Model: "StickB"}
	a.listDevices = func() ([]notwoe.DeviceInfo, error) { return []notwoe.DeviceInfo{fakeA, fakeB}, nil }
	a.pickImage = func() (string, error) { return "", nil }
	a.confirm = func(*ui.Context, string, func() string, bool) (string, bool) { return "", true }
	a.runElevated = func(writeRequest, string, func(float64, string)) (opResult, error) {
		return opResult{}, fmt.Errorf("elevated writer must not run after Escape")
	}
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "DD auto + first device staged", func() bool {
		return tt.HasText("Automatic: DD mode") && a.devicePath.Peek() == devA
	})
	if err := tt.Click("Bulk mode: write this image to several devices"); err != nil {
		t.Fatalf("enable bulk mode: %v (texts=%q)", err, tt.Texts())
	}
	scrollClick(t, tt, devA)
	scrollClick(t, tt, devB)
	if err := tt.Click("Write to 2 devices…"); err != nil {
		t.Fatalf("click bulk write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "password dialog open", func() bool { return a.authOpen.Peek() && a.pendingBulk != nil })
	// The dialog names the queued devices, not the hidden single path.
	if !tt.HasText(devA) {
		t.Errorf("auth dialog does not name queued device A; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	waitFor(t, tt, "batch cancelled via Escape, app responsive", func() bool {
		return !a.writing.Peek() && !a.authOpen.Peek() &&
			strings.Contains(a.status.Peek(), "Bulk write complete: 0 of 2") &&
			strings.Contains(a.status.Peek(), "cancelled while waiting")
	})
	checkClean(t, tt)
}

func TestViewBulkPreflightAbortsAll(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello bulk preflight\n")},
	}, "BULKPRE", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devGood := makeSparseFile(t, 16<<20)
	sentinel := bytes.Repeat([]byte{0xAB}, 4096)
	if err := os.WriteFile(devGood, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	devSmall := makeSparseFile(t, 8<<10) // undersized for the 48 KiB image, no Force
	a := newTestApp(devGood, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "DD auto + device staged", func() bool {
		return tt.HasText("Automatic: DD mode") && a.devicePath.Peek() == devGood
	})
	if err := tt.Click("Bulk mode: write this image to several devices"); err != nil {
		t.Fatalf("enable bulk mode: %v (texts=%q)", err, tt.Texts())
	}
	// Single-device tools are disabled in bulk mode, with a note.
	if info, ok := tt.AccessByRole(ui.RoleButton, "Repair bootloader"); !ok || !info.Disabled {
		t.Errorf("repair should be disabled in bulk mode (info=%+v ok=%v)", info, ok)
	}
	if !tt.HasText("unavailable in Bulk mode") {
		t.Errorf("bulk tools note missing; texts=%q", tt.Texts())
	}
	scrollClick(t, tt, devGood)
	// Add the undersized file via the manual disk-image row.
	scrollClick(t, tt, "Disk image file path")
	tt.Type(devSmall)
	scrollClick(t, tt, "Add device")
	waitFor(t, tt, "two targets", func() bool { return len(a.bulkTargets.Peek()) == 2 })
	// Keep the device-size field below the image size: with the usual
	// auto-filled suggestion the small file would legitimately be
	// resized up instead of refused.
	a.deviceSize.Set("1KiB")
	if err := tt.Click("Write to 2 devices…"); err != nil {
		t.Fatalf("click bulk write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "preflight abort reported", func() bool {
		s := a.status.Peek()
		return !a.writing.Peek() && a.statusKind.Peek() == 1 &&
			strings.Contains(s, "stopped before writing anything") && strings.Contains(s, devSmall)
	})
	got, err := os.ReadFile(devGood)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:len(sentinel)], sentinel) {
		t.Errorf("good device was modified despite preflight abort")
	}
	checkClean(t, tt)
}

func TestViewHelpDialog(t *testing.T) {
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Help"); err != nil {
		t.Fatalf("click help: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "help dialog content", func() bool {
		return tt.HasText("Choosing a write mode") && tt.HasText("Write vs. repair") && tt.HasText("Flash check")
	})
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("close help: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "help dialog closed", func() bool { return !a.helpOpen.Peek() })
	checkClean(t, tt)
}
