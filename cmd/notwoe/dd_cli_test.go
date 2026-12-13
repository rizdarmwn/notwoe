package main

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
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
