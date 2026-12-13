package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestDDWriteAndVerify(t *testing.T) {
	data := patternBytes(41, 3_000_123)
	srcPath := writeTempImage(t, "image.iso", data)
	dev, devPath := makeDeviceFile(t, 8<<20)
	// pre-fill device with junk
	if _, err := dev.file.WriteAt(bytes.Repeat([]byte{0xEE}, 1<<20), 0); err != nil {
		t.Fatal(err)
	}
	res, err := writeDDImage(srcPath, dev, ddOptions{Verify: true})
	if err != nil {
		t.Fatalf("writeDDImage: %v", err)
	}
	if !res.Verified {
		t.Fatalf("not verified")
	}
	if res.BytesWritten != int64(len(data)) {
		t.Errorf("bytes=%d want %d", res.BytesWritten, len(data))
	}
	if res.SourceSHA256 != shaHex(data) || res.DeviceSHA256 != shaHex(data) {
		t.Errorf("hash mismatch src=%s dev=%s want %s", res.SourceSHA256, res.DeviceSHA256, shaHex(data))
	}
	got, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:len(data)], data) {
		t.Errorf("device contents differ from source")
	}
}

func TestDDWriteSkipVerify(t *testing.T) {
	data := patternBytes(42, 100_001)
	srcPath := writeTempImage(t, "image.iso", data)
	dev, _ := makeDeviceFile(t, 1<<20)
	res, err := writeDDImage(srcPath, dev, ddOptions{Verify: false})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verified {
		t.Errorf("Verified should be false")
	}
	if res.SourceSHA256 != shaHex(data) {
		t.Errorf("source hash mismatch")
	}
}

func TestDDCLIEndToEnd(t *testing.T) {
	data := patternBytes(43, 500_001)
	srcPath := writeTempImage(t, "in.iso", data)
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
	data := patternBytes(44, 100_000)
	origLen := len(data)
	p := writeTempImage(t, "same.iso", data)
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
	data := patternBytes(45, 100_000)
	srcPath := writeTempImage(t, "in.iso", data)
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
