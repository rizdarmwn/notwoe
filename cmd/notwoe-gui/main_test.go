package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	a.confirm = func(summary string) bool {
		if confirmSummary != nil {
			*confirmSummary = summary
		}
		return true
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
		if !strings.Contains(got, "byte-for-byte") && c.modeIdx == 0 {
			t.Errorf("%s: DD warnings should mention byte-for-byte copy: %q", c.name, got)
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
		{"auto windows", true, true, true, "Auto-selected: Windows"},
		{"auto dd", true, false, true, "Auto-selected: DD"},
		{"manual", false, true, true, "Selected manually."},
	}
	for _, c := range cases {
		if got := autoModeText(c.modeIsAuto, c.isWindows, c.loaded); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q want substring %q", c.name, got, c.want)
		}
	}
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
		return tt.HasText("Windows installation media") && tt.HasText("Auto-selected: Windows")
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
	if !strings.Contains(summary, "Mode:   windows") {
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
		return tt.HasText("ISO9660") && tt.HasText("may not boot from USB at all") && tt.HasText("Auto-selected: DD")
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
	if !tt.HasText("Warning") {
		t.Errorf("warning heading missing; texts=%q", tt.Texts())
	}

	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })

	if err := tt.Click("DD"); err != nil {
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
	waitFor(t, tt, "auto-selected DD", func() bool { return tt.HasText("Auto-selected: DD") })

	// Manually choosing Windows overrides the auto-selection and switches
	// the warning to the Windows-mode-on-non-Windows text.
	if err := tt.Click("Windows"); err != nil {
		t.Fatalf("choose Windows segment: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "manual Windows mode + warning", func() bool {
		return a.modeIdx.Peek() == 1 && !a.modeIsAuto.Peek() &&
			tt.HasText("Selected manually") && tt.HasText("not detected as one")
	})
	checkClean(t, tt)
}

func TestDeviceListAutoUpdates(t *testing.T) {
	devA := notwoe.DeviceInfo{Path: "/dev/sdb", Size: 8 << 30, Removable: true, Model: "StickA"}
	devB := notwoe.DeviceInfo{Path: "/dev/sdc", Size: 16 << 30, Removable: true, Model: "StickB"}
	devs := []notwoe.DeviceInfo{devA}

	a := newApp()
	a.listDevices = func() ([]notwoe.DeviceInfo, error) { return devs, nil }
	a.confirm = func(string) bool { return true }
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
	if !tt.HasText("Refresh") {
		t.Errorf("refresh button missing; texts=%q", tt.Texts())
	}
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "warning at small size", func() bool {
		return tt.HasText("may not boot from USB at all")
	})
	for _, want := range []string{"Write…", "DD", "Windows", "Warning"} {
		if !tt.HasText(want) {
			t.Errorf("small window missing %q; texts=%q", want, tt.Texts())
		}
	}
	checkClean(t, tt)
}

func TestViewImagePathBasenameReveal(t *testing.T) {
	isoPath := windowsTestISO(t)
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "image inspected, basename shown", func() bool {
		return tt.HasText("Windows installation media") && a.imageDisplay.Peek() == filepath.Base(isoPath)
	})
	// The full path is still the underlying value.
	if a.imagePath.Peek() != isoPath {
		t.Fatalf("imagePath=%q want full %q", a.imagePath.Peek(), isoPath)
	}

	// Alt+hover reveals the full path in the box.
	tt.HoldModifiers(ui.Alt)
	tt.Hover("Image")
	waitFor(t, tt, "full path shown on Alt+hover", func() bool {
		return a.imageDisplay.Peek() == isoPath
	})

	// Releasing Alt collapses back to the basename.
	tt.HoldModifiers(0)
	waitFor(t, tt, "basename again after Alt released", func() bool {
		return a.imageDisplay.Peek() == filepath.Base(isoPath)
	})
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
		return tt.HasText("Auto-selected: Windows")
	})
	if a.dataFormatIdx.Peek() != 0 {
		t.Fatalf("dataFormatIdx=%d want exFAT default (0)", a.dataFormatIdx.Peek())
	}
	if err := tt.Click("FAT32"); err != nil {
		t.Fatalf("choose FAT32 data format: %v (texts=%q)", err, tt.Texts())
	}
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
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (string, error) {
		mu.Lock()
		attempts = append(attempts, password)
		mu.Unlock()
		if password != "secret123" {
			return "", fmt.Errorf("%w: sudo: 1 incorrect password attempt", errAuthFailed)
		}
		if onProgress != nil {
			onProgress(1, "Writing data partition (exFAT)")
		}
		return "Done. Wrote test image (stubbed elevated write)", nil
	}
	tt := ui.NewTester(a.view, 760, 720)

	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Auto-selected: Windows") })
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
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (string, error) {
		calls.Add(1)
		return "should not be called", nil
	}
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Auto-selected: Windows") })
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
		return !a.writing.Peek() && a.statusKind.Peek() == 1 && strings.Contains(a.status.Peek(), "Cancelled")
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
		return !a.authOpen.Peek() && !a.writing.Peek() && a.statusKind.Peek() == 1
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
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (string, error) {
		return "", fmt.Errorf("disk vanished mid-write")
	}
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Auto-selected: Windows") })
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
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Auto-selected: Windows") })
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	if err := tt.Click("ESP size"); err != nil {
		t.Fatalf("focus ESP size: %v (texts=%q)", err, tt.Texts())
	}
	tt.Type("abc")
	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "invalid ESP size error", func() bool {
		return a.statusKind.Peek() == 1 && strings.Contains(a.status.Peek(), "invalid ESP size")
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
	waitFor(t, tt, "windows auto-selected", func() bool { return tt.HasText("Auto-selected: Windows") })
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
	a.confirm = func(string) bool { return true }
	a.pickImage = func() (string, error) { return "", nil }
	tt := ui.NewTester(a.view, 760, 720)

	// First removable device is auto-selected without any interaction;
	// the internal disk is filtered out entirely.
	waitFor(t, tt, "first removable auto-selected", func() bool {
		return a.devicePath.Peek() == usb1.Path && a.deviceChoice.Peek() == deviceLabel(usb1)
	})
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
	a.confirm = func(string) bool { return true }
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
