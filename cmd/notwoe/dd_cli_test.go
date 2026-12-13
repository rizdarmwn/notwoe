package main

import (
	"bytes"
	"github.com/rizdarmwn/notwoe/internal/testimage"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func patternBytesCLI(seed int64, n int) []byte {
	r := rand.New(rand.NewSource(seed))
	b := make([]byte, n)
	r.Read(b)
	return b
}

func writeTempCLI(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDDCLIEndToEnd(t *testing.T) {
	data := patternBytesCLI(43, 500_001)
	srcPath := writeTempCLI(t, "in.iso", data)
	dstPath := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(dstPath, make([]byte, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	code := run([]string{"write", "--image", srcPath, "--device", dstPath, "--mode", "dd", "--yes"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{})
	if code != 0 {
		t.Fatalf("run write dd exit=%d", code)
	}
	got, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:len(data)], data) {
		t.Errorf("DD CLI contents mismatch")
	}
}

func TestWriteCLIBulkRepeatedDevice(t *testing.T) {
	data := patternBytesCLI(47, 300_001)
	srcPath := writeTempCLI(t, "in.iso", data)
	mkDev := func(name string) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, make([]byte, 2<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dev1, dev2 := mkDev("d1.img"), mkDev("d2.img")
	var stdout bytes.Buffer
	// Repeated --device (and its -d alias) form the bulk list; a repeat
	// of dev1 is deduped, so this is a 2-device bulk write.
	code := run([]string{"write", "--image", srcPath, "--device", dev1, "-d", dev2, "--device", dev1, "--mode", "dd", "--yes"},
		bytes.NewReader(nil), &stdout, ioDiscard{})
	if code != 0 {
		t.Fatalf("bulk write exit=%d stdout=%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "Bulk write: 2 of 2 devices succeeded") {
		t.Errorf("bulk summary missing:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "✓ "+dev1+" — done") || !strings.Contains(stdout.String(), "✓ "+dev2+" — done") {
		t.Errorf("per-device done lines missing:\n%s", stdout.String())
	}
	for _, dev := range []string{dev1, dev2} {
		got, err := os.ReadFile(dev)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got[:len(data)], data) {
			t.Errorf("%s: bulk contents mismatch", dev)
		}
	}
}

func TestWriteCLIBulkPreflightAbortsAll(t *testing.T) {
	data := patternBytesCLI(48, 300_001)
	srcPath := writeTempCLI(t, "in.iso", data)
	mkSentinel := func(name string, size int, b byte) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, bytes.Repeat([]byte{b}, size), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	devGood := mkSentinel("good.img", 2<<20, 0x11)
	devSmall := mkSentinel("small.img", 64<<10, 0x22) // undersized for DD without --force
	var stdout, stderr bytes.Buffer
	code := run([]string{"write", "--image", srcPath, "--device", devGood, "--device", devSmall, "--mode", "dd", "--yes"},
		bytes.NewReader(nil), &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected bulk preflight failure, exit=0 stdout=%s", stdout.String())
	}
	// Nothing was written: the good device's sentinel is intact.
	got, _ := os.ReadFile(devGood)
	if !bytes.Equal(got, bytes.Repeat([]byte{0x11}, 2<<20)) {
		t.Errorf("first device was modified despite later preflight failure")
	}
	if !strings.Contains(stderr.String()+stdout.String(), "stopped before writing anything") {
		t.Errorf("missing preflight-abort message:\nstdout=%s\nstderr=%s", stdout.String(), stderr.String())
	}
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }

func TestWriteCLIRefusesSameFile(t *testing.T) {
	data := patternBytesCLI(44, 100_000)
	origLen := len(data)
	p := writeTempCLI(t, "same.iso", data)
	code := run([]string{"write", "--image", p, "--device", p, "--mode", "dd", "--yes"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{})
	if code == 0 {
		t.Fatalf("expected refusal when image == device")
	}
	after, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != origLen || !bytes.Equal(after, data) {
		t.Errorf("source file was modified")
	}
}

func TestWriteCLIRequiresConfirmation(t *testing.T) {
	data := patternBytesCLI(45, 100_000)
	srcPath := writeTempCLI(t, "in.iso", data)
	dstPath := filepath.Join(t.TempDir(), "disk.img")
	sentinel := bytes.Repeat([]byte{0x77}, 1<<20)
	if err := os.WriteFile(dstPath, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	// No --yes, stdin says "no".
	code := run([]string{"write", "--image", srcPath, "--device", dstPath, "--mode", "dd"},
		bytes.NewReader([]byte("no\n")), ioDiscard{}, ioDiscard{})
	if code == 0 {
		t.Fatalf("expected refusal without confirmation")
	}
	after, _ := os.ReadFile(dstPath)
	if !bytes.Equal(after, sentinel) {
		t.Errorf("device modified without confirmation")
	}
	// Typing YES proceeds.
	code = run([]string{"write", "--image", srcPath, "--device", dstPath, "--mode", "dd"},
		bytes.NewReader([]byte("YES\n")), ioDiscard{}, ioDiscard{})
	if code != 0 {
		t.Fatalf("expected success after YES, got %d", code)
	}
	after, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after[:len(data)], data) {
		t.Errorf("contents mismatch after YES")
	}
}

func sparseDeviceFile(t *testing.T, size int64) string {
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

func TestWriteCLIWindowsAuto(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: []byte("EFI")},
		{Path: "sources/boot.wim", Data: []byte("BOOTWIM")},
		{Path: "sources/install.wim", Data: patternBytesCLI(51, 50_000)},
	}, "CLIVOL", true, false)
	isoPath := writeTempCLI(t, "win.iso", img)

	for _, extra := range [][]string{
		{"--mode", "auto"},
		{"--mode", "windows", "--data-format", "fat32"},
	} {
		devPath := sparseDeviceFile(t, 1<<30)
		var stdout bytes.Buffer
		args := append([]string{"write", "--image", isoPath, "--device", devPath, "--yes"}, extra...)
		if code := run(args, bytes.NewReader(nil), &stdout, ioDiscard{}); code != 0 {
			t.Fatalf("args %v: exit=%d stdout=%s", extra, code, stdout.String())
		}
		if !strings.Contains(stdout.String(), "Mode:   windows") {
			t.Errorf("args %v: summary does not show windows mode:\n%s", extra, stdout.String())
		}
		f, err := os.Open(devPath)
		if err != nil {
			t.Fatal(err)
		}
		sig := make([]byte, 8)
		if _, err := f.ReadAt(sig, 512); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if string(sig) != "EFI PART" {
			t.Errorf("args %v: device has no GPT header (%q)", extra, sig)
		}
	}
}

func TestWriteCLIWindowsRejectsLinux(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "README.TXT", Data: []byte("linux")},
	}, "LINVOL", true, false)
	isoPath := writeTempCLI(t, "linux.iso", img)
	devPath := sparseDeviceFile(t, 64<<20)
	sentinel := bytes.Repeat([]byte{0xAB}, 8192)
	if err := os.WriteFile(devPath, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"write", "--image", isoPath, "--device", devPath, "--mode", "windows", "--yes"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{}); code == 0 {
		t.Fatalf("expected refusal of Linux ISO in windows mode")
	}
	raw, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw[:len(sentinel)], sentinel) {
		t.Errorf("device modified despite windows-mode rejection")
	}
}

func TestWriteCLIDDSmallerFileRefusedAndForced(t *testing.T) {
	data := patternBytesCLI(46, 200_000)
	isoPath := writeTempCLI(t, "in.iso", data)
	devPath := filepath.Join(t.TempDir(), "small.img")
	sentinel := bytes.Repeat([]byte{0x77}, 65536)
	if err := os.WriteFile(devPath, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	// Without --force: refused, untouched.
	if code := run([]string{"write", "--image", isoPath, "--device", devPath, "--mode", "dd", "--yes"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{}); code == 0 {
		t.Fatalf("expected refusal for undersized existing file without --force")
	}
	raw, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, sentinel) {
		t.Errorf("device modified despite DD refusal")
	}
	// With --force: resized and written.
	if code := run([]string{"write", "--image", isoPath, "--device", devPath, "--mode", "dd", "--yes", "--force"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{}); code != 0 {
		t.Fatalf("forced DD write exit=%d", code)
	}
	raw, err = os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, data) {
		t.Errorf("forced DD contents mismatch (len=%d)", len(raw))
	}
}

func TestRepairCLI(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: []byte("EFI")},
		{Path: "sources/boot.wim", Data: patternBytesCLI(61, 10_000)},
		{Path: "sources/install.wim", Data: patternBytesCLI(62, 20_000)},
	}, "REPAIRVOL", true, false)
	isoPath := writeTempCLI(t, "win.iso", img)
	devPath := sparseDeviceFile(t, 1<<30)

	if code := run([]string{"write", "--image", isoPath, "--device", devPath, "--mode", "windows", "--yes"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{}); code != 0 {
		t.Fatalf("initial windows write exit=%d", code)
	}
	// Corrupt the ESP boot sector (first partition starts at 1 MiB).
	f, err := os.OpenFile(devPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, 512), 1<<20); err != nil {
		t.Fatal(err)
	}
	f.Close()

	var stdout bytes.Buffer
	if code := run([]string{"repair", "--image", isoPath, "--device", devPath, "--yes"},
		bytes.NewReader(nil), &stdout, ioDiscard{}); code != 0 {
		t.Fatalf("repair exit=%d stdout=%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "Bootloader repaired") {
		t.Errorf("repair output missing result:\n%s", stdout.String())
	}
	raw, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if raw[(1<<20)+510] != 0x55 || raw[(1<<20)+511] != 0xAA {
		t.Errorf("ESP boot sector signature not restored")
	}
}

func TestWriteSingleLegacyCLI(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: []byte("EFI")},
		{Path: "bootmgr", Data: []byte("BOOTMGR")},
		{Path: "sources/boot.wim", Data: patternBytesCLI(71, 10_000)},
		{Path: "sources/install.wim", Data: patternBytesCLI(72, 20_000)},
	}, "SINGLECLI", true, false)
	isoPath := writeTempCLI(t, "win.iso", img)
	devPath := sparseDeviceFile(t, 1<<30)

	var stdout bytes.Buffer
	code := run([]string{"write", "--image", isoPath, "--device", devPath, "--mode", "windows",
		"--layout", "single-fat32", "--boot-mode", "legacy", "--partition-style", "mbr", "--yes"},
		bytes.NewReader(nil), &stdout, ioDiscard{})
	if code != 0 {
		t.Fatalf("single legacy write exit=%d stdout=%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "single FAT32") || !strings.Contains(stdout.String(), "legacy BIOS") {
		t.Errorf("stdout missing single/legacy summary:\n%s", stdout.String())
	}
	raw, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if raw[0x1BE+4] != 0x0C || raw[0x1BE] != 0x80 || raw[0] != 0xFA {
		t.Errorf("MBR p1 type=0x%02x boot=0x%02x first=0x%02x", raw[0x1BE+4], raw[0x1BE], raw[0])
	}
	if raw[(1<<20)+90] != 0xFA {
		t.Errorf("VBR boot code missing")
	}
	// Explicit exFAT with the single-FAT32 layout is rejected up front and
	// leaves the device untouched beyond the earlier write.
	if code := run([]string{"write", "--image", isoPath, "--device", devPath, "--mode", "windows",
		"--layout", "single-fat32", "--data-format", "exfat", "--yes"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{}); code == 0 {
		t.Errorf("single-fat32 with --data-format exfat accepted")
	}
	// Legacy with GPT is rejected by preflight.
	dev2 := sparseDeviceFile(t, 1<<30)
	if code := run([]string{"write", "--image", isoPath, "--device", dev2, "--mode", "windows",
		"--boot-mode", "legacy", "--partition-style", "gpt", "--yes"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{}); code == 0 {
		t.Errorf("legacy+GPT accepted")
	}
}
