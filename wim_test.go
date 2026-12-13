package notwoe

import (
	"bytes"
	"crypto/sha1"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type wimTestBlob struct {
	metadata   bool
	compressed bool
	stored     []byte
	uncomp     []byte // defaults to stored
	refcnt     uint32
}

func (b wimTestBlob) flags() byte {
	var f byte
	if b.metadata {
		f |= wimResFlagMetadata
	}
	if b.compressed {
		f |= wimResFlagCompressed
	}
	return f
}

func (b wimTestBlob) hash() [20]byte {
	data := b.uncomp
	if data == nil {
		data = b.stored
	}
	return sha1.Sum(data)
}

func (b wimTestBlob) uncompressedSize() uint64 {
	if b.uncomp != nil {
		return uint64(len(b.uncomp))
	}
	return uint64(len(b.stored))
}

// buildWIMForTest lays out blobs in slice order after the header, then the
// blob table in tableOrder (indices into blobs), then xml. Image count is
// the number of metadata blobs; bootIdx is 1-based (0 = none).
func buildWIMForTest(blobs []wimTestBlob, tableOrder []int, xml []byte, bootIdx uint32) []byte {
	offsets := make([]uint64, len(blobs))
	off := uint64(wimHeaderSize)
	for i, b := range blobs {
		offsets[i] = off
		off += uint64(len(b.stored))
	}
	tableOffset := off
	tableSize := uint64(len(tableOrder) * wimBlobEntrySize)
	xmlOffset := tableOffset + tableSize
	total := xmlOffset + uint64(len(xml))

	img := make([]byte, total)
	copy(img[0:8], "MSWIM\x00\x00\x00")
	put32le(img, 8, wimHeaderSize)
	put32le(img, 12, wimVersionDefault)
	put32le(img, 16, wimFlagRPfix)
	copy(img[24:40], []byte("0123456789abcdef"))
	put16le(img, 40, 1)
	put16le(img, 42, 1)
	metaCount := 0
	for _, b := range blobs {
		if b.metadata {
			metaCount++
		}
	}
	put32le(img, 44, uint32(metaCount))
	wimResourceHeader{SizeInWIM: tableSize, Flags: wimResFlagMetadata, Offset: tableOffset, UncompressedSize: tableSize}.encode(img, 48)
	wimResourceHeader{SizeInWIM: uint64(len(xml)), Flags: wimResFlagMetadata, Offset: xmlOffset, UncompressedSize: uint64(len(xml))}.encode(img, 72)
	metaSeen := 0
	for i, b := range blobs {
		copy(img[offsets[i]:], b.stored)
		if b.metadata {
			metaSeen++
			if uint32(metaSeen) == bootIdx {
				wimResourceHeader{SizeInWIM: uint64(len(b.stored)), Flags: b.flags(), Offset: offsets[i], UncompressedSize: b.uncompressedSize()}.encode(img, 96)
			}
		}
	}
	put32le(img, 120, bootIdx)
	for pos, idx := range tableOrder {
		b := blobs[idx]
		o := pos * wimBlobEntrySize
		wimResourceHeader{SizeInWIM: uint64(len(b.stored)), Flags: b.flags(), Offset: offsets[idx], UncompressedSize: b.uncompressedSize()}.encode(img, int(tableOffset)+o)
		put16le(img, int(tableOffset)+o+24, 1)
		rc := b.refcnt
		if rc == 0 {
			rc = 1
		}
		put32le(img, int(tableOffset)+o+26, rc)
		h := b.hash()
		copy(img[int(tableOffset)+o+30:int(tableOffset)+o+50], h[:])
	}
	copy(img[xmlOffset:], xml)
	return img
}

func readEntryBytes(r io.ReaderAt, e wimBlobEntry) ([]byte, error) {
	buf := make([]byte, e.reshdr.SizeInWIM)
	_, err := r.ReadAt(buf, int64(e.reshdr.Offset))
	return buf, err
}

func TestSplitWIM(t *testing.T) {
	meta1 := wimTestBlob{metadata: true, stored: patternBytes(41, 200)}
	meta2 := wimTestBlob{metadata: true, stored: patternBytes(42, 200)}
	data1 := wimTestBlob{stored: patternBytes(43, 1000), refcnt: 3}
	data2 := wimTestBlob{compressed: true, stored: patternBytes(44, 900), uncomp: patternBytes(45, 5000)}
	data3 := wimTestBlob{stored: patternBytes(46, 1000)}
	data4 := wimTestBlob{stored: patternBytes(47, 900)}
	// Physical layout order and blob-table order deliberately shuffled.
	blobs := []wimTestBlob{meta2, data3, meta1, data1, data4, data2}
	tableOrder := []int{5, 2, 4, 0, 3, 1} // data2, meta1, data4, meta2, data1, data3
	xml := []byte("<WIM><TOTALBYTES>12345</TOTALBYTES></WIM>")
	for len(xml) < 100 {
		xml = append(xml, ' ')
	}
	orig := buildWIMForTest(blobs, tableOrder, xml, 2)

	guid := mustGUID("11111111-2222-3333-4444-555555555555")
	parts, err := splitWIMWithGUID(bytes.NewReader(orig), int64(len(orig)), 2000, guid)
	if err != nil {
		t.Fatalf("splitWIM: %v", err)
	}
	if len(parts) != 4 {
		t.Fatalf("got %d parts, want 4", len(parts))
	}
	// Assignment follows original offsets: data3, data1, data4, data2.
	wantStored := [][]byte{data3.stored, data1.stored, data4.stored, data2.stored}
	for i, part := range parts {
		if part.size > 2000 {
			t.Errorf("part %d size %d exceeds 2000", i+1, part.size)
		}
		if part.number != i+1 || part.total != 4 {
			t.Errorf("part %d: number/total=%d/%d", i+1, part.number, part.total)
		}
		if part.guid != guid {
			t.Errorf("part %d guid=%s want shared %s", i+1, part.guid, guid)
		}
		hdr := part.header
		if u32le(hdr, 16)&wimFlagSpanned == 0 {
			t.Errorf("part %d: SPANNED flag not set (flags %#x)", i+1, u32le(hdr, 16))
		}
		if u32le(hdr, 120) != 0 {
			t.Errorf("part %d: boot_idx=%d want 0 for split set", i+1, u32le(hdr, 120))
		}
		raw, err := part.bytes()
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parseWIM(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatalf("part %d reparse: %v", i+1, err)
		}
		if !bytes.Equal(raw[parsed.xmlOffset:parsed.xmlOffset+parsed.xmlSize], xml) {
			t.Errorf("part %d: XML not copied verbatim", i+1)
		}
		if len(parsed.data) != 1 {
			t.Fatalf("part %d: %d data entries, want 1", i+1, len(parsed.data))
		}
		got, err := readEntryBytes(bytes.NewReader(raw), parsed.data[0])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, wantStored[i]) {
			t.Errorf("part %d: blob content mismatch", i+1)
		}
		if parsed.data[0].partNumber != uint16(i+1) {
			t.Errorf("part %d: table part_number=%d", i+1, parsed.data[0].partNumber)
		}
		if i == 0 {
			if len(parsed.metadata) != 2 {
				t.Fatalf("part 1 metadata=%d want 2", len(parsed.metadata))
			}
			for _, me := range parsed.metadata {
				mb, err := readEntryBytes(bytes.NewReader(raw), me)
				if err != nil {
					t.Fatal(err)
				}
				ok := bytes.Equal(mb, meta1.stored) || bytes.Equal(mb, meta2.stored)
				if !ok {
					t.Errorf("part 1: metadata content mismatch")
				}
			}
		} else if len(parsed.metadata) != 0 {
			t.Errorf("part %d: unexpected metadata entries", i+1)
		}
	}
	// Reference counts survive (data1 is in part 2 with refcnt 3).
	raw2, _ := parts[1].bytes()
	p2, _ := parseWIM(bytes.NewReader(raw2), int64(len(raw2)))
	if len(p2.data) == 1 && p2.data[0].refcnt != 3 {
		t.Errorf("refcnt=%d want 3", p2.data[0].refcnt)
	}
}

func TestSplitWIMSinglePartPreservesBoot(t *testing.T) {
	meta1 := wimTestBlob{metadata: true, stored: patternBytes(51, 120)}
	meta2 := wimTestBlob{metadata: true, stored: patternBytes(52, 130)}
	data1 := wimTestBlob{stored: patternBytes(53, 300)}
	blobs := []wimTestBlob{data1, meta2, meta1}
	orig := buildWIMForTest(blobs, []int{2, 0, 1}, []byte("<WIM/>"), 2)
	parts, err := splitWIM(bytes.NewReader(orig), int64(len(orig)), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 1 {
		t.Fatalf("got %d parts want 1", len(parts))
	}
	hdr := parts[0].header
	if u32le(hdr, 16)&wimFlagSpanned != 0 {
		t.Errorf("single part must not be spanned")
	}
	if u32le(hdr, 120) != 2 {
		t.Fatalf("boot_idx=%d want 2", u32le(hdr, 120))
	}
	bm := parseWIMResourceHeader(hdr, 96)
	raw, _ := parts[0].bytes()
	got := raw[bm.Offset : bm.Offset+bm.SizeInWIM]
	if !bytes.Equal(got, meta2.stored) {
		t.Errorf("boot metadata does not point at image 2 metadata")
	}
}

func TestSplitWIMRejects(t *testing.T) {
	meta := wimTestBlob{metadata: true, stored: patternBytes(61, 100)}
	data := wimTestBlob{stored: patternBytes(62, 1000)}
	orig := buildWIMForTest([]wimTestBlob{meta, data}, []int{0, 1}, []byte("<WIM/>"), 1)

	if _, err := splitWIM(bytes.NewReader(orig), int64(len(orig)), 0); err == nil {
		t.Errorf("maxPartSize 0 accepted")
	}
	if _, err := splitWIM(bytes.NewReader(orig), int64(len(orig)), 400); err == nil {
		t.Errorf("oversized blob accepted")
	} else if !strings.Contains(err.Error(), "cannot fit") && !strings.Contains(err.Error(), "needs") {
		t.Errorf("unexpected oversize error: %v", err)
	}
	bad := append([]byte(nil), orig...)
	bad[0] = 'X'
	if _, err := splitWIM(bytes.NewReader(bad), int64(len(bad)), 1<<20); err == nil || !strings.Contains(err.Error(), "magic") {
		t.Errorf("bad magic err=%v", err)
	}
	solid := append([]byte(nil), orig...)
	put32le(solid, 12, wimVersionSolid)
	if _, err := splitWIM(bytes.NewReader(solid), int64(len(solid)), 1<<20); err == nil || !strings.Contains(err.Error(), "solid") {
		t.Errorf("solid err=%v", err)
	}
	// A generated part is not a standalone WIM.
	d1 := wimTestBlob{stored: patternBytes(63, 800)}
	d2 := wimTestBlob{stored: patternBytes(64, 800)}
	orig2 := buildWIMForTest([]wimTestBlob{meta, d1, d2}, []int{0, 1, 2}, []byte("<WIM/>"), 1)
	parts, err := splitWIM(bytes.NewReader(orig2), int64(len(orig2)), 1300)
	if err != nil {
		t.Fatalf("two-blob split: %v", err)
	}
	if len(parts) != 2 {
		t.Fatalf("got %d parts want 2", len(parts))
	}
	raw, _ := parts[0].bytes()
	if _, err := splitWIM(bytes.NewReader(raw), int64(len(raw)), 1<<20); err == nil {
		t.Errorf("re-splitting a part accepted")
	}
}

func TestSplitWIMPartNames(t *testing.T) {
	names := splitWIMPartNames("sources/install.wim", 3)
	want := []string{"sources/install.swm", "sources/install2.swm", "sources/install3.swm"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("names=%v want %v", names, want)
	}
	if got := splitWIMPartNames("install.esd", 2); got[0] != "install.swm" || got[1] != "install2.swm" {
		t.Errorf("root names=%v", got)
	}
	for _, tc := range []struct {
		f, first string
		want     bool
	}{
		{"sources/install.swm", "sources/install.swm", true},
		{"sources/install2.swm", "sources/install.swm", true},
		{"sources/install10.swm", "sources/install.swm", true},
		{"sources/install.swm", "sources/install2.swm", true},
		{"sources/installx.swm", "sources/install.swm", false},
		{"other/install2.swm", "sources/install.swm", false},
		{"sources/install.wim", "sources/install.swm", false},
	} {
		if got := isWIMSplitPartOf(tc.f, tc.first); got != tc.want {
			t.Errorf("isWIMSplitPartOf(%q,%q)=%v want %v", tc.f, tc.first, got, tc.want)
		}
	}
}

// TestSplitWIMExternalFixture splits a real WIM (NOTWOE_TEST_WIMLIB_WIM) and
// verifies every blob survives exactly once. Set NOTWOE_TEST_WIMLIB_OUT to
// also write the parts there for validation with wimlib-imagex.
func TestSplitWIMExternalFixture(t *testing.T) {
	path := os.Getenv("NOTWOE_TEST_WIMLIB_WIM")
	if path == "" {
		t.Skip("set NOTWOE_TEST_WIMLIB_WIM to a real .wim file")
	}
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	maxPart := int64(1 << 20)
	if v := os.Getenv("NOTWOE_TEST_WIMLIB_MAX_PART"); v != "" {
		var parsed int64
		for _, r := range v {
			if r < '0' || r > '9' {
				t.Fatalf("bad NOTWOE_TEST_WIMLIB_MAX_PART %q", v)
			}
			parsed = parsed*10 + int64(r-'0')
		}
		maxPart = parsed
	}
	parts, err := splitWIM(bytes.NewReader(orig), int64(len(orig)), maxPart)
	if err != nil {
		t.Fatalf("splitWIM: %v", err)
	}
	origParsed, err := parseWIM(bytes.NewReader(orig), int64(len(orig)))
	if err != nil {
		t.Fatal(err)
	}
	byHash := map[[20]byte]wimBlobEntry{}
	for _, e := range origParsed.data {
		byHash[e.hash] = e
	}
	seen := map[[20]byte]int{}
	for i, part := range parts {
		raw, err := part.bytes()
		if err != nil {
			t.Fatal(err)
		}
		pp, err := parseWIM(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatalf("part %d reparse: %v", i+1, err)
		}
		for _, e := range pp.data {
			seen[e.hash]++
			oe, ok := byHash[e.hash]
			if !ok {
				t.Fatalf("part %d has unknown blob %x", i+1, e.hash[:4])
			}
			want, _ := readEntryBytes(bytes.NewReader(orig), oe)
			got, _ := readEntryBytes(bytes.NewReader(raw), e)
			if !bytes.Equal(got, want) {
				t.Errorf("part %d blob %x content mismatch", i+1, e.hash[:4])
			}
		}
		if out := os.Getenv("NOTWOE_TEST_WIMLIB_OUT"); out != "" {
			name := splitWIMPartNames("sources/install.wim", len(parts))[i]
			if err := os.WriteFile(filepath.Join(out, filepath.Base(name)), raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for h, e := range byHash {
		if seen[h] != 1 {
			t.Errorf("blob at %d seen %d times, want 1", e.reshdr.Offset, seen[h])
		}
	}
}
