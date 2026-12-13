package notwoe

// WIM splitting for the single-FAT32 Windows layout.
//
// A standalone .wim/.esd larger than FAT32's 4 GiB-1 file limit cannot be
// stored intact on a FAT32 volume. Windows Setup understands split WIMs
// (install.swm, install2.swm, ...), so the splitter rewrites the image as a
// set of parts that each fit the limit. The format follows wimlib's
// split.c/write.c (verified empirically against wimlib-imagex output):
//
//   - every part starts with the 208-byte WIM header, then its assigned
//     data blobs verbatim, then (part 1 only) the metadata resources
//     verbatim, then the blob table and the XML data verbatim;
//   - all parts share one fresh GUID, carry the SPANNED flag, and are
//     numbered 1..N with the total in the header;
//   - split parts have boot_idx 0 and no boot-metadata resource (the boot
//     metadata lives in part 1's blob table); the integrity table is
//     dropped;
//   - blobs are assigned greedily in original offset order: metadata counts
//     toward part 1, and a new part starts when the next blob would push
//     the part past the size budget (a single oversized blob still gets its
//     own part, which the caller then rejects as too large).
//
// Blob data is copied as stored bytes, so compressed (non-solid) resources
// split correctly. Solid resources (LZMS ESDs) cannot be split this way and
// are rejected, matching wimlib.

import (
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

const (
	wimHeaderSize     = 208
	wimBlobEntrySize  = 50
	wimVersionDefault = 0x10d00
	wimVersionSolid   = 0xe00

	wimFlagCompression     = 0x00000002
	wimFlagReadonly        = 0x00000004
	wimFlagSpanned         = 0x00000008
	wimFlagWriteInProg     = 0x00000040
	wimFlagRPfix           = 0x00000080
	wimFlagCompressXpress  = 0x00020000
	wimFlagCompressLZX     = 0x00040000
	wimFlagCompressLZMS    = 0x00080000
	wimFlagCompressXpress2 = 0x00200000

	wimResFlagMetadata   = 0x02
	wimResFlagCompressed = 0x04
	wimResFlagSolid      = 0x10

	// fat32MaxFileSize is the largest file a FAT32 directory entry can name.
	fat32MaxFileSize = 0xFFFFFFFF
)

// wimResourceHeader is a WIM resource header (size+flags, offset,
// uncompressed size) as stored in the WIM header and blob table.
type wimResourceHeader struct {
	SizeInWIM        uint64
	Flags            byte
	Offset           uint64
	UncompressedSize uint64
}

func parseWIMResourceHeader(b []byte, off int) wimResourceHeader {
	var r wimResourceHeader
	v := u64le(b, off)
	r.SizeInWIM = v & 0x00FFFFFFFFFFFFFF
	r.Flags = byte(v >> 56)
	r.Offset = u64le(b, off+8)
	r.UncompressedSize = u64le(b, off+16)
	return r
}

func (r wimResourceHeader) encode(dst []byte, off int) {
	put64le(dst, off, r.SizeInWIM|uint64(r.Flags)<<56)
	put64le(dst, off+8, r.Offset)
	put64le(dst, off+16, r.UncompressedSize)
}

func (r wimResourceHeader) isMetadata() bool { return r.Flags&wimResFlagMetadata != 0 }

type wimBlobEntry struct {
	reshdr     wimResourceHeader
	partNumber uint16
	refcnt     uint32
	hash       [20]byte
	index      int // original blob-table position
}

type parsedWIM struct {
	raw        [wimHeaderSize]byte
	version    uint32
	flags      uint32
	chunkSize  uint32
	guid       GUID
	partNumber uint16
	totalParts uint16
	imageCount uint32
	blobTable  wimResourceHeader
	xml        wimResourceHeader
	bootMeta   wimResourceHeader
	bootIdx    uint32
	entries    []wimBlobEntry // nonzero-size, nonzero-hash, in table order
	metadata   []wimBlobEntry // subset, table order (= image order)
	data       []wimBlobEntry // subset, sorted by original offset
	xmlOffset  int64
	xmlSize    int64
}

func readAtFull(ra io.ReaderAt, buf []byte, off int64) error {
	for len(buf) > 0 {
		n, err := ra.ReadAt(buf, off)
		buf = buf[n:]
		off += int64(n)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrUnexpectedEOF
		}
	}
	return nil
}

func checkRange(off, size, total uint64, what string) error {
	if off > total || size > total-off {
		return fmt.Errorf("WIM %s (offset %d, size %d) extends past end of file (%d bytes)", what, off, size, total)
	}
	return nil
}

// parseWIM reads a WIM header and blob table from ra (size bytes). Blob and
// XML contents are not loaded; only the (small) table is read fully.
func parseWIM(ra io.ReaderAt, size int64) (*parsedWIM, error) {
	if size < wimHeaderSize {
		return nil, fmt.Errorf("file too small to be a WIM (%d bytes)", size)
	}
	p := &parsedWIM{}
	if err := readAtFull(ra, p.raw[:], 0); err != nil {
		return nil, fmt.Errorf("reading WIM header: %w", err)
	}
	if string(p.raw[0:8]) != "MSWIM\x00\x00\x00" {
		return nil, fmt.Errorf("not a WIM file (bad magic %q)", string(p.raw[0:8]))
	}
	if hs := u32le(p.raw[:], 8); hs != wimHeaderSize {
		return nil, fmt.Errorf("unsupported WIM header size %d (want %d)", hs, wimHeaderSize)
	}
	p.version = u32le(p.raw[:], 12)
	p.flags = u32le(p.raw[:], 16)
	p.chunkSize = u32le(p.raw[:], 20)
	copy(p.guid[:], p.raw[24:40])
	p.partNumber = u16le(p.raw[:], 40)
	p.totalParts = u16le(p.raw[:], 42)
	p.imageCount = u32le(p.raw[:], 44)
	p.blobTable = parseWIMResourceHeader(p.raw[:], 48)
	p.xml = parseWIMResourceHeader(p.raw[:], 72)
	p.bootMeta = parseWIMResourceHeader(p.raw[:], 96)
	p.bootIdx = u32le(p.raw[:], 120)

	if p.blobTable.Flags&wimResFlagCompressed != 0 {
		return nil, fmt.Errorf("compressed WIM blob table is not supported")
	}
	if p.blobTable.Flags&wimResFlagSolid != 0 {
		return nil, fmt.Errorf("solid WIM blob table is not supported")
	}
	if p.xml.Flags&wimResFlagCompressed != 0 {
		return nil, fmt.Errorf("compressed WIM XML data is not supported")
	}
	if p.blobTable.SizeInWIM > 128<<20 {
		return nil, fmt.Errorf("WIM blob table too large (%d bytes)", p.blobTable.SizeInWIM)
	}
	if p.xml.SizeInWIM > 128<<20 {
		return nil, fmt.Errorf("WIM XML data too large (%d bytes)", p.xml.SizeInWIM)
	}
	if err := checkRange(p.blobTable.Offset, p.blobTable.SizeInWIM, uint64(size), "blob table"); err != nil {
		return nil, err
	}
	if err := checkRange(p.xml.Offset, p.xml.SizeInWIM, uint64(size), "XML data"); err != nil {
		return nil, err
	}
	if p.blobTable.SizeInWIM%wimBlobEntrySize != 0 {
		return nil, fmt.Errorf("WIM blob table size %d is not a multiple of %d", p.blobTable.SizeInWIM, wimBlobEntrySize)
	}
	p.xmlOffset = int64(p.xml.Offset)
	p.xmlSize = int64(p.xml.SizeInWIM)

	table := make([]byte, p.blobTable.SizeInWIM)
	if err := readAtFull(ra, table, int64(p.blobTable.Offset)); err != nil {
		return nil, fmt.Errorf("reading WIM blob table: %w", err)
	}
	n := len(table) / wimBlobEntrySize
	for i := range n {
		off := i * wimBlobEntrySize
		e := wimBlobEntry{
			reshdr:     parseWIMResourceHeader(table, off),
			partNumber: u16le(table, off+24),
			refcnt:     u32le(table, off+26),
			index:      i,
		}
		copy(e.hash[:], table[off+30:off+50])
		if e.reshdr.SizeInWIM == 0 || e.hash == ([20]byte{}) {
			continue // padding / zero-length entries carry no data
		}
		if e.reshdr.Flags&wimResFlagSolid != 0 {
			return nil, fmt.Errorf("WIM contains solid resources, which cannot be split (export it in non-solid format first)")
		}
		if e.reshdr.Flags&wimResFlagCompressed == 0 && e.reshdr.SizeInWIM != e.reshdr.UncompressedSize {
			return nil, fmt.Errorf("uncompressed WIM resource at offset %d has mismatched sizes (%d stored, %d uncompressed)", e.reshdr.Offset, e.reshdr.SizeInWIM, e.reshdr.UncompressedSize)
		}
		if e.reshdr.Offset < wimHeaderSize {
			return nil, fmt.Errorf("WIM resource at offset %d overlaps the WIM header", e.reshdr.Offset)
		}
		if err := checkRange(e.reshdr.Offset, e.reshdr.SizeInWIM, uint64(size), "blob"); err != nil {
			return nil, err
		}
		p.entries = append(p.entries, e)
		if e.reshdr.isMetadata() {
			p.metadata = append(p.metadata, e)
		} else {
			p.data = append(p.data, e)
		}
	}
	sort.SliceStable(p.data, func(i, j int) bool {
		if p.data[i].reshdr.Offset != p.data[j].reshdr.Offset {
			return p.data[i].reshdr.Offset < p.data[j].reshdr.Offset
		}
		return p.data[i].index < p.data[j].index
	})
	return p, nil
}

// --- concatenated ReaderAt over part segments -------------------------------

type readerAtSegment struct {
	ra   io.ReaderAt // nil when data is used
	data []byte
	off  int64 // offset within ra (ignored when data != nil)
	size int64
}

type concatReaderAt struct {
	segments []readerAtSegment
	starts   []int64
	size     int64
}

func newConcatReaderAt(segments []readerAtSegment) *concatReaderAt {
	c := &concatReaderAt{segments: segments, starts: make([]int64, len(segments))}
	for i, s := range segments {
		c.starts[i] = c.size
		c.size += s.size
	}
	return c
}

func (c *concatReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}
	if off >= c.size {
		return 0, io.EOF
	}
	var done int
	pos := off
	for done < len(p) {
		// locate segment containing pos
		i := sort.Search(len(c.starts), func(i int) bool { return c.starts[i] > pos }) - 1
		if i < 0 {
			return done, io.EOF
		}
		seg := c.segments[i]
		local := pos - c.starts[i]
		want := int(min(seg.size-local, int64(len(p)-done)))
		if want <= 0 {
			return done, io.EOF
		}
		dst := p[done : done+want]
		var n int
		var err error
		if seg.data != nil {
			n = copy(dst, seg.data[local:local+int64(want)])
		} else {
			for n < want {
				var m int
				m, err = seg.ra.ReadAt(dst[n:], seg.off+local+int64(n))
				n += m
				if err != nil {
					break
				}
				if m == 0 {
					err = io.ErrUnexpectedEOF
					break
				}
			}
		}
		done += n
		pos += int64(n)
		if err != nil {
			if done > 0 && err == io.EOF {
				err = nil
			}
			if err != nil {
				return done, err
			}
		}
		if n == 0 {
			return done, io.ErrUnexpectedEOF
		}
	}
	if done < len(p) {
		return done, io.EOF
	}
	return done, nil
}

// --- split planning ----------------------------------------------------------

type wimSplitPart struct {
	number   int
	total    int
	size     int64
	guid     GUID
	segments []readerAtSegment
	readerAt *concatReaderAt
	header   []byte
	table    []byte
	data     []wimBlobEntry
	metadata []wimBlobEntry
}

type wimPartAssignment struct {
	data      []wimBlobEntry
	dataBytes int64
}

// splitWIM splits the standalone WIM in ra (size bytes) into parts of at
// most maxPartSize bytes each, wimlib-style (see file comment).
func splitWIM(ra io.ReaderAt, size int64, maxPartSize int64) ([]*wimSplitPart, error) {
	return splitWIMWithGUID(ra, size, maxPartSize, GUID{})
}

func splitWIMWithGUID(ra io.ReaderAt, size int64, maxPartSize int64, guid GUID) ([]*wimSplitPart, error) {
	if maxPartSize <= 0 {
		return nil, fmt.Errorf("invalid WIM part size %d", maxPartSize)
	}
	p, err := parseWIM(ra, size)
	if err != nil {
		return nil, err
	}
	if p.version == wimVersionSolid {
		return nil, fmt.Errorf("solid WIM (version %#x) cannot be split (export it in non-solid format first)", p.version)
	}
	if p.version != wimVersionDefault {
		return nil, fmt.Errorf("unsupported WIM version %#x", p.version)
	}
	if p.partNumber != 1 || p.totalParts != 1 {
		return nil, fmt.Errorf("WIM is part %d of %d, not a standalone WIM; cannot split it here", p.partNumber, p.totalParts)
	}
	for _, e := range p.entries {
		if e.partNumber != 1 {
			return nil, fmt.Errorf("WIM blob table references part %d of a split WIM; cannot split it here", e.partNumber)
		}
	}
	if len(p.metadata) == 0 {
		return nil, fmt.Errorf("WIM has no metadata resources; cannot split it")
	}
	if guid == (GUID{}) {
		guid = randomGUID()
	}

	var metadataBytes int64
	for _, e := range p.metadata {
		metadataBytes += int64(e.reshdr.SizeInWIM)
	}
	// projected physical size of a part holding dataEntries (count n, bytes
	// b) plus the metadata (part 1 only), blob table and XML.
	projected := func(first bool, n int, b int64) int64 {
		metaBytes, metaCount := int64(0), 0
		if first {
			metaBytes, metaCount = metadataBytes, len(p.metadata)
		}
		tableBytes := int64(n+metaCount) * wimBlobEntrySize
		return wimHeaderSize + b + metaBytes + tableBytes + p.xmlSize
	}

	parts := []wimPartAssignment{{}}
	for _, e := range p.data {
		last := &parts[len(parts)-1]
		sz := int64(e.reshdr.SizeInWIM)
		// wimlib starts a new part when the current part already holds
		// bytes (metadata counts for part 1) and the next blob would
		// overflow it; an empty part always accepts the blob.
		curBytes := last.dataBytes
		if len(parts) == 1 {
			curBytes += metadataBytes
		}
		if curBytes > 0 && projected(len(parts) == 1, len(last.data)+1, last.dataBytes+sz) > maxPartSize {
			parts = append(parts, wimPartAssignment{})
			last = &parts[len(parts)-1]
		}
		last.data = append(last.data, e)
		last.dataBytes += sz
	}
	if len(parts) > 0xFFFF {
		return nil, fmt.Errorf("WIM would need %d parts (limit 65535)", len(parts))
	}

	out := make([]*wimSplitPart, 0, len(parts))
	for idx, a := range parts {
		part, err := buildWIMPart(p, ra, idx+1, len(parts), a, maxPartSize, guid)
		if err != nil {
			return nil, err
		}
		out = append(out, part)
	}
	return out, nil
}

func buildWIMPart(p *parsedWIM, ra io.ReaderAt, number, total int, a wimPartAssignment, maxPartSize int64, guid GUID) (*wimSplitPart, error) {
	part := &wimSplitPart{number: number, total: total, guid: guid, data: a.data}
	if number == 1 {
		part.metadata = p.metadata
	}
	// Assign output offsets: header, data blobs, metadata, table, XML.
	type placed struct {
		entry  wimBlobEntry
		offset uint64
	}
	var placedData, placedMeta []placed
	off := uint64(wimHeaderSize)
	for _, e := range a.data {
		placedData = append(placedData, placed{e, off})
		off += e.reshdr.SizeInWIM
	}
	for _, e := range part.metadata {
		placedMeta = append(placedMeta, placed{e, off})
		off += e.reshdr.SizeInWIM
	}
	tableOffset := off
	tableSize := uint64((len(placedData) + len(placedMeta)) * wimBlobEntrySize)
	xmlOffset := tableOffset + tableSize
	totalSize := int64(xmlOffset) + p.xmlSize
	part.size = totalSize
	if totalSize > maxPartSize {
		if len(a.data) == 1 && len(part.metadata) == 0 {
			return nil, fmt.Errorf("WIM blob of %s at offset %d cannot fit in a %s split part (a single blob cannot be divided); use the standard exFAT layout, which needs no splitting", FormatBytes(int64(a.data[0].reshdr.SizeInWIM)), a.data[0].reshdr.Offset, FormatBytes(maxPartSize))
		}
		return nil, fmt.Errorf("WIM part %d needs %s but the limit is %s (metadata and per-part overhead do not fit); use the standard exFAT layout, which needs no splitting", number, FormatBytes(totalSize), FormatBytes(maxPartSize))
	}

	// Header.
	hdr := make([]byte, wimHeaderSize)
	copy(hdr[0:8], "MSWIM\x00\x00\x00")
	put32le(hdr, 8, wimHeaderSize)
	put32le(hdr, 12, p.version)
	flags := p.flags & (wimFlagRPfix | wimFlagReadonly | wimFlagCompression |
		wimFlagCompressXpress | wimFlagCompressLZX | wimFlagCompressLZMS | wimFlagCompressXpress2)
	if total != 1 {
		flags |= wimFlagSpanned
	}
	put32le(hdr, 16, flags)
	put32le(hdr, 20, p.chunkSize)
	copy(hdr[24:40], guid[:])
	put16le(hdr, 40, uint16(number))
	put16le(hdr, 42, uint16(total))
	put32le(hdr, 44, p.imageCount)
	wimResourceHeader{SizeInWIM: tableSize, Flags: wimResFlagMetadata, Offset: tableOffset, UncompressedSize: tableSize}.encode(hdr, 48)
	wimResourceHeader{SizeInWIM: uint64(p.xmlSize), Flags: wimResFlagMetadata, Offset: xmlOffset, UncompressedSize: uint64(p.xmlSize)}.encode(hdr, 72)
	if total == 1 && p.bootIdx >= 1 && int(p.bootIdx) <= len(placedMeta) {
		e := placedMeta[p.bootIdx-1].entry
		wimResourceHeader{SizeInWIM: e.reshdr.SizeInWIM, Flags: e.reshdr.Flags, Offset: placedMeta[p.bootIdx-1].offset, UncompressedSize: e.reshdr.UncompressedSize}.encode(hdr, 96)
		put32le(hdr, 120, p.bootIdx)
	}
	// bootIdx / boot metadata stay zero for split sets; integrity stays zero.
	part.header = hdr

	// Blob table: metadata entries first (image order), then data entries by
	// output offset (assignment order).
	table := make([]byte, tableSize)
	pos := 0
	writeEntry := func(e wimBlobEntry, outOff uint64) {
		r := e.reshdr
		r.Offset = outOff
		r.encode(table, pos)
		put16le(table, pos+24, uint16(number))
		refcnt := e.refcnt
		if e.reshdr.isMetadata() && refcnt == 0 {
			refcnt = 1
		}
		put32le(table, pos+26, refcnt)
		copy(table[pos+30:pos+50], e.hash[:])
		pos += wimBlobEntrySize
	}
	for _, pe := range placedMeta {
		writeEntry(pe.entry, pe.offset)
	}
	for _, pe := range placedData {
		writeEntry(pe.entry, pe.offset)
	}
	part.table = table

	segments := []readerAtSegment{{data: hdr, size: wimHeaderSize}}
	for _, pe := range placedData {
		segments = append(segments, readerAtSegment{ra: ra, off: int64(pe.entry.reshdr.Offset), size: int64(pe.entry.reshdr.SizeInWIM)})
	}
	for _, pe := range placedMeta {
		segments = append(segments, readerAtSegment{ra: ra, off: int64(pe.entry.reshdr.Offset), size: int64(pe.entry.reshdr.SizeInWIM)})
	}
	segments = append(segments, readerAtSegment{data: table, size: int64(tableSize)})
	if p.xmlSize > 0 {
		segments = append(segments, readerAtSegment{ra: ra, off: p.xmlOffset, size: p.xmlSize})
	}
	part.segments = segments
	part.readerAt = newConcatReaderAt(segments)
	if part.readerAt.size != totalSize {
		return nil, fmt.Errorf("internal: WIM part %d size mismatch (%d computed, %d actual)", number, totalSize, part.readerAt.size)
	}
	return part, nil
}

// splitWIMPartNames maps an install image path to its split-part names:
// sources/install.wim -> sources/install.swm, sources/install2.swm, ...
func splitWIMPartNames(installPath string, parts int) []string {
	dir := path.Dir(installPath)
	base := path.Base(installPath)
	stem, _, _ := strings.CutLast(base, ".")
	names := make([]string, parts)
	for i := range parts {
		name := stem + ".swm"
		if i > 0 {
			name = fmt.Sprintf("%s%d.swm", stem, i+1)
		}
		if dir != "." && dir != "" && dir != "/" {
			name = dir + "/" + name
		}
		names[i] = name
	}
	return names
}

// isWIMSplitPartOf reports whether filePath belongs to the same split-WIM
// set as firstPath (install.swm, install2.swm, ... in the same directory).
func isWIMSplitPartOf(filePath, firstPath string) bool {
	if !strings.EqualFold(path.Dir(filePath), path.Dir(firstPath)) {
		return false
	}
	base := strings.ToLower(path.Base(filePath))
	stem := strings.ToLower(path.Base(firstPath))
	if !strings.HasSuffix(stem, ".swm") {
		return false
	}
	stem = strings.TrimSuffix(stem, ".swm")
	stem = strings.TrimRight(stem, "0123456789")
	if stem == "" || !strings.HasSuffix(base, ".swm") {
		return false
	}
	rest := strings.TrimSuffix(base, ".swm")
	if rest == stem {
		return true
	}
	if !strings.HasPrefix(rest, stem) {
		return false
	}
	suffix := rest[len(stem):]
	if suffix == "" {
		return false
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// partBytes renders a generated part fully in memory (tests/helpers only for
// small parts; production code streams via readerAt).
func (part *wimSplitPart) bytes() ([]byte, error) {
	if part.size > 64<<20 {
		return nil, fmt.Errorf("WIM part too large to materialize (%d bytes)", part.size)
	}
	buf := make([]byte, part.size)
	if _, err := part.readerAt.ReadAt(buf, 0); err != nil && err != io.EOF {
		return nil, err
	}
	return buf, nil
}
