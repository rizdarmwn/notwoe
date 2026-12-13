package notwoe

import (
	"bytes"
	"os"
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
	res, err := WriteDDImage(srcPath, dev, DDOptions{Verify: true})
	if err != nil {
		t.Fatalf("WriteDDImage: %v", err)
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
	res, err := WriteDDImage(srcPath, dev, DDOptions{Verify: false})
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
