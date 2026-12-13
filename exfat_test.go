package notwoe

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

func writeEXFATToTemp(t *testing.T, files []planFile) string {
	t.Helper()
	opts := exfatOptions{Label: "TESTVOL", VolumeID: 0xABCDEF01}
	plan, err := planEXFAT(files, opts)
	if err != nil {
		t.Fatalf("planEXFAT: %v", err)
	}
	path := filepath.Join(t.TempDir(), "exfat.img")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sectors := plan.requiredSectors
	if err := f.Truncate(int64(sectors) * 512); err != nil {
		t.Fatal(err)
	}
	if err := writeEXFAT(f, 0, sectors, plan, opts, nil); err != nil {
		t.Fatalf("writeEXFAT: %v", err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEXFATRoundTrip(t *testing.T) {
	contents := map[string][]byte{
		"hello.txt":                []byte("hello exfat\n"),
		"dir/nested file (v2).bin": patternBytes(11, 300_000),
		"dir/empty.txt":            nil,
		"exact.bin":                patternBytes(12, 4096),
		"日本語ファイル.bin":              patternBytes(13, 60_000),
		"a/very/long/file/name/that/keeps/going/and/going/deep.bin": patternBytes(14, 12345),
		"UPPER.TXT": []byte("upper"),
	}
	path := writeEXFATToTemp(t, planFilesFromMap(contents))
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	er, err := openEXFAT(f, 0)
	if err != nil {
		t.Fatalf("openEXFAT: %v", err)
	}
	entries, err := er.ListFiles()
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if er.label != "TESTVOL" {
		t.Errorf("label=%q want TESTVOL", er.label)
	}
	byPath := map[string]fsEntry{}
	for _, e := range entries {
		byPath[strings.ToLower(e.Path)] = e
	}
	for p, want := range contents {
		e, ok := byPath[strings.ToLower(p)]
		if !ok {
			t.Errorf("missing %q (have %v)", p, byPath)
			continue
		}
		if e.Size != int64(len(want)) {
			t.Errorf("%s size=%d want %d", p, e.Size, len(want))
		}
		rc, err := er.Open(e)
		if err != nil {
			t.Fatalf("open %s: %v", p, err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s content mismatch (%d bytes)", p, len(got))
		}
	}
	if _, err := exec.LookPath("fsck.exfat"); err == nil {
		out, err := exec.Command("fsck.exfat", path).CombinedOutput()
		if err != nil {
			t.Errorf("fsck.exfat failed: %v\n%s", err, out)
		}
	}
}

// decodeUpcaseTable mirrors the Linux kernel / spec decoder.
func decodeUpcaseTable(data []byte) [65536]uint16 {
	var tbl [65536]uint16
	index := 0
	skip := false
	for i := 0; i+2 <= len(data) && index <= 0xFFFF; i += 2 {
		uni := u16le(data, i)
		if skip {
			index += int(uni)
			skip = false
		} else if int(uni) == index {
			index++
		} else if uni == 0xFFFF {
			skip = true
		} else {
			tbl[index] = uni
			index++
		}
	}
	return tbl
}

func TestEXFATUpcaseTable(t *testing.T) {
	data := buildUpcaseTable()
	tbl := decodeUpcaseTable(data)
	cases := map[uint16]uint16{
		'a': 'A', 'z': 'Z', 'A': 'A', '0': '0', ' ': ' ',
		0xE9:   uint16(unicode.ToUpper(0xE9)), // é -> É
		0xDF:   0xDF,                          // ß has no single-char upper
		0xD800: 0xD800,                        // surrogate unit stays
	}
	for in, want := range cases {
		got := tbl[in]
		if got == 0 {
			got = in // identity encoding
		}
		if got != uint16(want) {
			t.Errorf("upcase(%04x)=%04x want %04x", in, got, want)
		}
	}
	// Every entry must either be identity(0) or the correct upper-case.
	for i := range 65536 {
		v := tbl[i]
		if v == 0 {
			v = uint16(i)
		}
		want := uint16(i)
		if i < 0xD800 || i > 0xDFFF {
			if r := unicode.ToUpper(rune(i)); r <= 0xFFFF {
				want = uint16(r)
			}
		}
		if v != want {
			t.Fatalf("upcase[%04x]=%04x want %04x", i, v, want)
		}
	}
}

func TestEXFATNameHashCaseInsensitive(t *testing.T) {
	if exfatNameHash("hello.txt") != exfatNameHash("HELLO.TXT") {
		t.Errorf("name hash differs by case")
	}
	if exfatNameHash("hello.txt") == exfatNameHash("hellp.txt") {
		t.Errorf("name hash collision for different names")
	}
}

func TestEXFATTooSmall(t *testing.T) {
	files := planFilesFromMap(map[string][]byte{"big.bin": patternBytes(21, 2_000_000)})
	plan, err := planEXFAT(files, exfatOptions{Label: "X"})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "small.img"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(512 * 512); err != nil {
		t.Fatal(err)
	}
	if err := writeEXFAT(f, 0, 512, plan, exfatOptions{Label: "X"}, nil); err == nil {
		t.Fatalf("expected error for undersized exFAT partition")
	}
}

func TestEXFATEntrySetLargeFile(t *testing.T) {
	// A >4 GiB install.wim must encode its full 64-bit size (the reason the
	// data partition is exFAT rather than FAT32).
	const bigSize = (5 << 30) + 12345
	files := []planFile{{
		Path: "sources/install.wim", Size: bigSize,
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(nil)), nil },
	}}
	plan, err := planEXFAT(files, exfatOptions{Label: "X"})
	if err != nil {
		t.Fatal(err)
	}
	var fileNode *planNode
	var find func(n *planNode)
	find = func(n *planNode) {
		for _, c := range n.children {
			if !c.isDir {
				fileNode = c
			}
			find(c)
		}
	}
	find(plan.root)
	if fileNode == nil {
		t.Fatal("file node not found")
	}
	set, err := plan.buildEXFATEntrySet(fileNode)
	if err != nil {
		t.Fatal(err)
	}
	stream := set[32:64]
	if got := u64le(stream, 24); got != bigSize {
		t.Errorf("stream DataLength=%d want %d", got, bigSize)
	}
	if got := u64le(stream, 8); got != bigSize {
		t.Errorf("stream ValidDataLength=%d want %d", got, bigSize)
	}
	if stream[1] != 0x03 {
		t.Errorf("stream flags=%02x want 03 (NoFatChain)", stream[1])
	}
	if plan.requiredBytes() <= bigSize {
		t.Errorf("requiredBytes=%d should exceed the image data size", plan.requiredBytes())
	}
}

func TestExfatClusterSizeOverride(t *testing.T) {
	files := planFilesFromMap(map[string][]byte{"a.bin": patternBytes(62, 200_000)})
	plan, err := planEXFAT(files, exfatOptions{Label: "X", ClusterSize: 65536})
	if err != nil {
		t.Fatal(err)
	}
	if plan.clusterSize != 65536 {
		t.Errorf("clusterSize=%d want 65536", plan.clusterSize)
	}
	for _, bad := range []uint32{1000, 12345, 64 << 20} {
		if _, err := planEXFAT(files, exfatOptions{Label: "X", ClusterSize: bad}); err == nil {
			t.Errorf("cluster=%d: expected error", bad)
		}
	}
}
