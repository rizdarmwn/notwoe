package notwoe

import (
	"bytes"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func patternBytes(seed int64, n int) []byte {
	r := rand.New(rand.NewSource(seed))
	b := make([]byte, n)
	r.Read(b)
	return b
}

func planFilesFromMap(m map[string][]byte) []planFile {
	var out []planFile
	for p, data := range m {
		out = append(out, planFile{
			Path: p, Size: int64(len(data)), ModTime: time.Date(2024, 5, 4, 3, 2, 0, 0, time.UTC),
			Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		})
	}
	return out
}

func writeFAT32ToTemp(t *testing.T, files []planFile, allowSmall bool) (string, uint64) {
	t.Helper()
	opts := fat32Options{Label: "TESTVOL", VolumeID: 0x12345678, AllowSmall: allowSmall}
	plan, err := planFAT32(files, opts)
	if err != nil {
		t.Fatalf("planFAT32: %v", err)
	}
	path := filepath.Join(t.TempDir(), "fat32.img")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sectors := plan.requiredSectors
	if err := f.Truncate(int64(sectors) * 512); err != nil {
		t.Fatal(err)
	}
	if err := writeFAT32(f, 0, sectors, plan, opts, nil); err != nil {
		t.Fatalf("writeFAT32: %v", err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	return path, sectors
}

func TestFAT32RoundTrip(t *testing.T) {
	contents := map[string][]byte{
		"hello.txt":                      []byte("hello fat32\n"),
		"dir/sub dir/long file name.bin": patternBytes(1, 200_000),
		"dir/empty.txt":                  nil,
		"exact.bin":                      patternBytes(2, 8192),
		"one.bin":                        {0x42},
		"café/日本語ファイル.bin":               patternBytes(3, 50_000),
		"UPPER.TXT":                      []byte("upper"),
	}
	path, _ := writeFAT32ToTemp(t, planFilesFromMap(contents), true)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fr, err := openFAT32(f, 0)
	if err != nil {
		t.Fatalf("openFAT32: %v", err)
	}
	if fr.label != "TESTVOL" {
		t.Errorf("label=%q want TESTVOL", fr.label)
	}
	entries, err := fr.ListFiles()
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	byPath := map[string]fsEntry{}
	for _, e := range entries {
		byPath[strings.ToLower(e.Path)] = e
	}
	for p, want := range contents {
		e, ok := byPath[strings.ToLower(p)]
		if !ok {
			t.Errorf("missing file %q (have %v)", p, byPath)
			continue
		}
		if e.Size != int64(len(want)) {
			t.Errorf("%s size=%d want %d", p, e.Size, len(want))
		}
		rc, err := fr.Open(e)
		if err != nil {
			t.Fatalf("open %s: %v", p, err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s content mismatch (%d bytes read)", p, len(got))
		}
	}
	// External validation when fsck.fat is available.
	if _, err := exec.LookPath("fsck.fat"); err == nil {
		out, err := exec.Command("fsck.fat", "-n", path).CombinedOutput()
		if err != nil {
			t.Errorf("fsck.fat failed: %v\n%s", err, out)
		}
	}
}

func TestFAT32ShortNameCollisions(t *testing.T) {
	contents := map[string][]byte{
		"longfilename-one.txt": []byte("one"),
		"longfilename-two.txt": []byte("two-two"),
		"LONGFI~1.TXT":         []byte("literal tilde"),
	}
	path, _ := writeFAT32ToTemp(t, planFilesFromMap(contents), true)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fr, err := openFAT32(f, 0)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fr.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		rc, _ := fr.Open(e)
		b, _ := io.ReadAll(rc)
		rc.Close()
		seen[strings.ToLower(e.Path)] = string(b)
	}
	for p, want := range contents {
		if seen[strings.ToLower(p)] != string(want) {
			t.Errorf("%s: got %q want %q (all=%v)", p, seen[strings.ToLower(p)], want, seen)
		}
	}
}

func TestFAT32TooSmall(t *testing.T) {
	files := planFilesFromMap(map[string][]byte{"big.bin": patternBytes(9, 1_000_000)})
	plan, err := planFAT32(files, fat32Options{Label: "X", AllowSmall: true})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "small.img"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(1024 * 512); err != nil {
		t.Fatal(err)
	}
	if err := writeFAT32(f, 0, 1024, plan, fat32Options{Label: "X", AllowSmall: true}, nil); err == nil {
		t.Fatalf("expected error for undersized partition")
	}
}

func TestFAT32RequiredSizeNotSmall(t *testing.T) {
	// Without AllowSmall the plan must reserve at least 65525 clusters.
	files := planFilesFromMap(map[string][]byte{"a.txt": []byte("hi")})
	plan, err := planFAT32(files, fat32Options{Label: "X"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.requiredBytes() < 65525*512 {
		t.Errorf("required=%d want >= %d", plan.requiredBytes(), 65525*512)
	}
}

func TestFAT32RejectsHugeFile(t *testing.T) {
	files := []planFile{{
		Path: "huge.bin", Size: (5 << 30) + 1,
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(nil)), nil },
	}}
	if _, err := planFAT32(files, fat32Options{Label: "X", AllowSmall: true}); err == nil {
		t.Fatalf("expected error for >4GiB file on FAT32")
	}
}

func TestFat32ClusterSizeOverride(t *testing.T) {
	files := planFilesFromMap(map[string][]byte{"a.txt": patternBytes(61, 100_000)})
	plan, err := planFAT32(files, fat32Options{Label: "X", AllowSmall: true, SectorsPerCluster: 8})
	if err != nil {
		t.Fatal(err)
	}
	if plan.sectorsPerCluster != 8 {
		t.Errorf("sectorsPerCluster=%d want 8", plan.sectorsPerCluster)
	}
	for _, bad := range []uint32{3, 256, 6} {
		if _, err := planFAT32(files, fat32Options{Label: "X", AllowSmall: true, SectorsPerCluster: bad}); err == nil {
			t.Errorf("spc=%d: expected error", bad)
		}
	}
	// Round-trip at the forced cluster size.
	path := filepath.Join(t.TempDir(), "fat32spc.img")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(int64(plan.requiredSectors) * 512); err != nil {
		t.Fatal(err)
	}
	if err := writeFAT32(f, 0, plan.requiredSectors, plan, fat32Options{Label: "X", AllowSmall: true, SectorsPerCluster: 8}, nil); err != nil {
		t.Fatal(err)
	}
	fr, err := openFAT32(f, 0)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fr.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Size != 100_000 {
		t.Fatalf("entries=%+v", entries)
	}
	rc, _ := fr.Open(entries[0])
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, patternBytes(61, 100_000)) {
		t.Errorf("content mismatch at forced cluster size")
	}
}
