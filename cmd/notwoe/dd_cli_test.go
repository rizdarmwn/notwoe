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
