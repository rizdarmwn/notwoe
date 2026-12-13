package notwoe

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"unicode/utf16"
)

// Minimal synthetic UDF 2.01-style image builder (single type-1 partition):
// AVDP@16 -> MVDS{PVD, PartitionDesc, LVD, Terminating} -> partition@100
// {FSD@0, rootFE@1, rootData@2, helloData@3, subdirFE@4, subdirData@5,
//  subdirFE@6 ...} — offsets verified against the ECMA-167 structures.

func udfTag(id uint16, loc uint32) []byte {
	b := make([]byte, 16)
	put16le(b, 0, id)
	put16le(b, 2, 2)
	put32le(b, 12, loc)
	var sum byte
	for i := range 16 {
		if i == 4 {
			continue
		}
		sum += b[i]
	}
	b[4] = sum
	return b
}

func udfTimestamp() []byte {
	b := make([]byte, 12)
	put16le(b, 0, 0x1000) // local time
	put16le(b, 2, 2024)
	b[4] = 6
	b[5] = 15
	b[6] = 10
	b[7] = 30
	b[8] = 0
	return b
}

func makeUDFFileEntry(loc uint32, fileType byte, dataPos uint32, dataLen uint32, infoLen int64) []byte {
	blk := make([]byte, 2048)
	copy(blk[0:16], udfTag(261, loc))
	blk[27] = fileType  // ICBTag file type
	put16le(blk, 34, 0) // ICB flags: short alloc descs
	put64le(blk, 56, uint64(infoLen))
	copy(blk[84:96], udfTimestamp())
	put32le(blk, 168, 0) // L_EA
	put32le(blk, 172, 8) // L_AD (one short AD)
	put32le(blk, 176, dataLen)
	put32le(blk, 180, dataPos)
	return blk
}

func udfFID(loc uint32, name string, isDir bool, icbBlock uint32) []byte {
	units := utf16.Encode([]rune(name))
	nameBytes := []byte{16} // compression: 16-bit (UTF-16BE)
	for _, u := range units {
		nameBytes = append(nameBytes, byte(u>>8), byte(u))
	}
	total := 38 + len(nameBytes)
	padded := (total + 3) &^ 3
	b := make([]byte, padded)
	copy(b[0:16], udfTag(257, loc))
	put16le(b, 16, 1) // file version
	if isDir {
		b[18] = 0x02
	}
	b[19] = byte(len(nameBytes))
	// ICB LongAD at 20: length, logical block, partition ref
	put32le(b, 20, 2048)
	put32le(b, 24, icbBlock)
	put16le(b, 28, 0)
	put16le(b, 36, 0) // L_IU
	copy(b[38:], nameBytes)
	return b
}

func buildUDFImage(t *testing.T) []byte {
	t.Helper()
	partStart := uint32(100)
	img := make([]byte, 200*2048)
	putBlock := func(lbn uint32, data []byte) {
		copy(img[int(lbn)*2048:], data)
	}
	// AVDP at 16 -> main VDS at 32, length 4 blocks
	avdp := make([]byte, 2048)
	copy(avdp[0:16], udfTag(2, 16))
	put32le(avdp, 16, 4*2048)
	put32le(avdp, 20, 32)
	put32le(avdp, 24, 4*2048)
	put32le(avdp, 28, 32)
	putBlock(16, avdp)
	// PVD at 32
	pvd := make([]byte, 2048)
	copy(pvd[0:16], udfTag(1, 32))
	copy(pvd[16:20], []byte{0, 0, 0, 1})
	copy(pvd[24:56], "SYNTHUDF")
	putBlock(32, pvd)
	// Partition descriptor at 33: number 0, start 100, length 64
	pd := make([]byte, 2048)
	copy(pd[0:16], udfTag(5, 33))
	put16le(pd, 22, 0)
	copy(pd[24:24+6], "+NSR02")
	put32le(pd, 188, partStart)
	put32le(pd, 192, 64)
	putBlock(33, pd)
	// LVD at 34
	lvd := make([]byte, 2048)
	copy(lvd[0:16], udfTag(6, 34))
	copy(lvd[84:84+8], "SYNTHUDF")
	put32le(lvd, 212, 2048) // logical block size
	put32le(lvd, 264, 6)    // map table length
	put32le(lvd, 268, 1)    // num partition maps
	lvd[440] = 1            // type 1
	lvd[441] = 6
	put16le(lvd, 442, 1) // volume sequence number
	put16le(lvd, 444, 0) // partition number
	putBlock(34, lvd)
	// Terminating at 35
	td := make([]byte, 2048)
	copy(td[0:16], udfTag(8, 35))
	putBlock(35, td)

	// Partition contents (logical blocks relative to partStart):
	// 0:FSD 1:rootFE 2:rootData 3:helloData 4..:helloFE? layout:
	//  1 root FE -> data@2 ; 2 rootData ; 3 helloData ; 4 helloFE
	//  5 subdirFE -> data@6 ; 6 subdirData ; 7 binData(2 blocks:7,8) ; 9 binFE
	hello := []byte("hello udf world\n")
	bin := bytes.Repeat([]byte{0x5A, 0xA5}, 2500) // 5000 bytes
	// FSD at logical 0
	fsd := make([]byte, 2048)
	copy(fsd[0:16], udfTag(256, partStart))
	// RootDirectoryICB LongAD at offset 400
	put32le(fsd, 400, 2048)
	put32le(fsd, 404, 1)
	put16le(fsd, 408, 0)
	putBlock(partStart+0, fsd)

	rootData := append(udfFID(partStart+2, "HELLO.TXT", false, 4),
		udfFID(partStart+2, "SUBDIR", true, 5)...)
	putBlock(partStart+1, makeUDFFileEntry(partStart+1, 4, 2, 2048, int64(len(rootData))))
	putBlock(partStart+2, rootData)
	putBlock(partStart+3, hello)
	putBlock(partStart+4, makeUDFFileEntry(partStart+4, 5, 3, 2048, int64(len(hello))))

	subData := udfFID(partStart+6, "DATA.BIN", false, 10)
	putBlock(partStart+5, makeUDFFileEntry(partStart+5, 4, 6, 2048, int64(len(subData))))
	putBlock(partStart+6, subData)
	copy(img[int(partStart+7)*2048:], bin)
	// bin data occupies logical blocks 7,8 and part of 9; its FE is at 10.
	putBlock(partStart+10, makeUDFFileEntry(partStart+10, 5, 7, uint32(len(bin)), int64(len(bin))))
	return img
}

func TestUDFSynthetic(t *testing.T) {
	img := buildUDFImage(t)
	p := writeTempImage(t, "synth-udf.iso", img)
	src, err := OpenSource(p)
	if err != nil {
		t.Fatalf("OpenSource: %v", err)
	}
	defer src.Close()
	if !src.info.UsedUDF {
		t.Fatalf("expected UDF backend, format=%q", src.info.Format)
	}
	if !strings.Contains(strings.ToLower(src.info.Format), "udf") {
		t.Errorf("format %q does not mention UDF", src.info.Format)
	}
	byPath := map[string]SourceFile{}
	for _, f := range src.Files() {
		byPath[strings.ToLower(f.Path)] = f
	}
	for _, want := range []string{"hello.txt", "subdir", "subdir/data.bin"} {
		if _, ok := byPath[want]; !ok {
			t.Errorf("missing %s in %v", want, byPath)
		}
	}
	if got := hashSourceFile(t, src, byPath["hello.txt"]); got != shaHex([]byte("hello udf world\n")) {
		t.Errorf("hello hash %s", got)
	}
	wantBin := shaHex(bytes.Repeat([]byte{0x5A, 0xA5}, 2500))
	if got := hashSourceFile(t, src, byPath["subdir/data.bin"]); got != wantBin {
		t.Errorf("data.bin hash %s want %s", got, wantBin)
	}
}

func TestUDFListFilesErrorsOnUnreadableEntry(t *testing.T) {
	img := buildUDFImage(t)
	// Corrupt the DATA.BIN file-entry tag (partition block 10, absolute
	// block 100+10 in the builder layout). The walk must fail loudly so
	// OpenSource falls back to the ISO view instead of silently dropping
	// the entry from an otherwise "successful" partial listing.
	img[(100+10)*2048] ^= 0xFF
	p := writeTempImage(t, "udf-corrupt.iso", img)
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	udfb, err := tryUDF(f)
	if err != nil {
		t.Fatalf("tryUDF: %v", err)
	}
	if _, err := udfb.listFiles(); err == nil {
		t.Fatalf("expected listFiles error for unreadable DATA.BIN entry")
	}
}

// Regression: FIDs may cross logical block boundaries (oscdimg packs the
// directory as a continuous stream). A per-block parser loses every entry
// after the first straddling FID — on a real modified Win11 ISO that hid
// sources/install.wim and made Auto mode fall back to DD.
func TestParseFIDStreamCrossingBlockBoundary(t *testing.T) {
	filler := func(nameLen int, icb uint32) []byte {
		name := strings.Repeat("A", nameLen-4) + ".TXT"
		return udfFID(0, name, false, icb)
	}
	var stream []byte
	stream = append(stream, filler(42, 100)...) // 124 bytes
	for len(stream) < 2044 {
		stream = append(stream, filler(44, uint32(100+len(stream)))...)
	}
	if len(stream) != 2044 {
		t.Fatalf("test construction: filler stream is %d bytes, want 2044", len(stream))
	}
	target := udfFID(0, "INSTALL.WIM", false, 4242)
	if 2044+len(target) <= 2048 {
		t.Fatalf("test construction: target FID does not cross the block boundary")
	}
	stream = append(stream, target...)

	entries, err := parseFIDStream(stream, 2048)
	if err != nil {
		t.Fatalf("parseFIDStream: %v", err)
	}
	last := entries[len(entries)-1]
	if last.name != "INSTALL.WIM" || last.icb.block != 4242 {
		t.Errorf("last entry = %+v, want INSTALL.WIM@4242", last)
	}
	if len(entries) < 10 {
		t.Errorf("parsed only %d entries, want fillers + target", len(entries))
	}
}

func TestParseFIDStreamBlockPadding(t *testing.T) {
	// Writers that zero-pad to block boundaries mid-stream (e.g. pycdlib)
	// must also parse correctly.
	stream := udfFID(0, "FIRST.TXT", false, 7)
	stream = append(stream, make([]byte, 2048-len(stream))...)
	stream = append(stream, udfFID(0, "SECOND.TXT", false, 8)...)
	entries, err := parseFIDStream(stream, 2048)
	if err != nil {
		t.Fatalf("parseFIDStream: %v", err)
	}
	if len(entries) != 2 || entries[0].name != "FIRST.TXT" || entries[1].name != "SECOND.TXT" {
		t.Errorf("entries = %+v, want FIRST.TXT + SECOND.TXT", entries)
	}
}

func TestUDFMalformedNoPanic(t *testing.T) {
	img := buildUDFImage(t)
	// Corrupt the anchor sector: there is no ISO9660 fallback view in this
	// image and no backup anchor, so opening must fail cleanly (no panic).
	b := append([]byte(nil), img...)
	for i := range 200 {
		b[16*2048+i%2048] = 0xFF
	}
	p := writeTempImage(t, "bad-udf.iso", b)
	src, err := OpenSource(p)
	if err == nil {
		src.Close()
		t.Fatalf("expected error for corrupted UDF image")
	}
}
