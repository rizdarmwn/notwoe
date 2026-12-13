package notwoe

// UDF (ECMA-167) reader: Anchor -> Volume Descriptor Sequence -> Logical
// Volume Descriptor / Partition Descriptors -> File Set Descriptor (found by
// scanning the partition head) -> File Entries / File Identifier Descriptors.
//
// This is a read-only, best-effort implementation for the common UDF 1.02 /
// 2.01 shapes found on Windows installation media (type-1 partition maps,
// short/long/extended allocation descriptors, allocation-extent chaining).
// If anything unexpected is encountered, OpenSource falls back to the
// ISO9660/Joliet view of the same disc.

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type udfSegment struct {
	absOffset int64 // byte offset in image; -1 for zero segments
	length    int64
	zero      bool
}

type udfPartition struct {
	number uint16
	start  uint32 // logical blocks
	length uint32
}

type udfBackend struct {
	f          *os.File
	blockSize  uint32
	info       IsoInfo
	partitions map[uint16]udfPartition // by partition number (from PartitionDescriptor)
	partByRef  map[uint16]udfPartition // by partition-map index (partition reference)
	feCache    map[string]*udfFileEntry
	rootICB    lbAddr
	rootFound  bool
}

type udfFileEntry struct {
	fileType byte
	icbFlags uint16
	infoLen  int64
	modTime  time.Time
	segments []udfSegment
	isDir    bool
}

func tagID(b []byte) uint16 { return u16le(b, 0) }

func tagChecksumOK(b []byte, expectedLoc uint32, checkLoc bool) bool {
	if len(b) < 16 {
		return false
	}
	var sum byte
	for i := range 16 {
		if i == 4 {
			continue
		}
		sum += b[i]
	}
	if sum != b[4] {
		return false
	}
	if checkLoc && u32le(b, 12) != expectedLoc {
		// Tag location is the LBN of the block; some writers leave it
		// consistent, others (multi-block descriptors) may not. Only
		// enforce for anchor scanning where we know the block.
		return false
	}
	return true
}

func (u *udfBackend) readBlock(lbn uint32) ([]byte, error) {
	buf := make([]byte, u.blockSize)
	_, err := u.f.ReadAt(buf, int64(lbn)*int64(u.blockSize))
	return buf, err
}

func tryUDF(f *os.File) (*udfBackend, error) {
	st, err := f.Stat()
	if err != nil || st.Size() < 32*1024 {
		return nil, fmt.Errorf("too small for UDF")
	}
	u := &udfBackend{
		f: f, blockSize: 2048,
		partitions: map[uint16]udfPartition{},
		partByRef:  map[uint16]udfPartition{},
		feCache:    map[string]*udfFileEntry{},
	}
	// Locate an Anchor Volume Descriptor Pointer (tag 2). Candidates first,
	// then a bounded scan of the front of the disc, then the tail.
	totalBlocks := uint32(st.Size() / 2048)
	avdpLBA, ok := u.findAVDP(totalBlocks)
	if !ok {
		return nil, fmt.Errorf("no UDF Anchor Volume Descriptor Pointer found")
	}
	avdp, err := u.readBlock(avdpLBA)
	if err != nil {
		return nil, err
	}
	mainLen := u32le(avdp, 16)
	mainLoc := u32le(avdp, 20)
	if mainLen == 0 || mainLen > 1<<26 {
		return nil, fmt.Errorf("invalid main volume descriptor sequence length %d", mainLen)
	}
	numBlocks := (mainLen + 2047) / 2048
	var lvdBlock []byte
	var lvdBlockSize uint32
	partMapsRaw := []byte(nil)
	var partMapCount uint32
	for i := uint32(0); i < numBlocks; i++ {
		blk, err := u.readBlock(mainLoc + i)
		if err != nil {
			return nil, err
		}
		switch tagID(blk) {
		case 1: // Primary Volume Descriptor
			if u.info.VolumeID == "" && len(blk) >= 56 {
				u.info.VolumeID = trimField(string(blk[24:56]))
			}
		case 5: // Partition Descriptor
			num := u16le(blk, 22)
			u.partitions[num] = udfPartition{
				number: num,
				start:  u32le(blk, 188),
				length: u32le(blk, 192),
			}
		case 6: // Logical Volume Descriptor
			if lvdBlock == nil {
				lvdBlock = blk
				lvdBlockSize = u32le(blk, 212)
				partMapCount = u32le(blk, 268)
				mapLen := int(u32le(blk, 264))
				if mapLen < 0 || 440+mapLen > len(blk) {
					return nil, fmt.Errorf("invalid partition map table length %d", mapLen)
				}
				partMapsRaw = append([]byte(nil), blk[440:440+mapLen]...)
			}
		case 8:
			i = numBlocks // terminating descriptor
		}
	}
	if lvdBlock == nil {
		return nil, fmt.Errorf("no UDF Logical Volume Descriptor")
	}
	if lvdBlockSize != 0 {
		if lvdBlockSize < 512 || lvdBlockSize > 65536 || (lvdBlockSize&(lvdBlockSize-1)) != 0 {
			return nil, fmt.Errorf("invalid UDF logical block size %d", lvdBlockSize)
		}
		u.blockSize = lvdBlockSize
	}
	// Parse partition maps (type 1 only).
	off := 0
	for ref := uint32(0); ref < partMapCount; ref++ {
		if off+2 > len(partMapsRaw) {
			return nil, fmt.Errorf("partition map table truncated")
		}
		mt := partMapsRaw[off]
		ml := int(partMapsRaw[off+1])
		if ml < 2 || off+ml > len(partMapsRaw) {
			return nil, fmt.Errorf("invalid partition map length %d", ml)
		}
		switch mt {
		case 1:
			if ml < 6 {
				return nil, fmt.Errorf("short type-1 partition map")
			}
			partNum := u16le(partMapsRaw, off+4)
			pd, ok := u.partitions[partNum]
			if !ok {
				return nil, fmt.Errorf("partition map references unknown partition %d", partNum)
			}
			u.partByRef[uint16(ref)] = pd
		default:
			return nil, fmt.Errorf("unsupported UDF partition map type %d", mt)
		}
		off += ml
	}
	if len(u.partByRef) == 0 {
		return nil, fmt.Errorf("UDF logical volume has no partitions")
	}
	// Find the File Set Descriptor by scanning the head of each partition.
	rootICB, ok := u.findRootICB()
	u.rootICB, u.rootFound = rootICB, ok
	if !ok {
		return nil, fmt.Errorf("no UDF File Set Descriptor found in partition heads")
	}
	u.info.HasUDF = true
	return u, nil
}

func (u *udfBackend) findAVDP(totalBlocks uint32) (uint32, bool) {
	check := func(lbn uint32) bool {
		if int64(lbn)*2048+16 > int64(totalBlocks)*2048 {
			return false
		}
		buf := make([]byte, 2048)
		if _, err := u.f.ReadAt(buf, int64(lbn)*2048); err != nil {
			return false
		}
		return tagID(buf) == 2 && tagChecksumOK(buf, lbn, true)
	}
	for _, lbn := range []uint32{16, 257} {
		if check(lbn) {
			return lbn, true
		}
	}
	limit := min(totalBlocks, 4096)
	for lbn := uint32(17); lbn < limit; lbn++ {
		if lbn == 257 {
			continue
		}
		if check(lbn) {
			return lbn, true
		}
	}
	// Backup anchor near the end of the disc.
	for i := uint32(1); i <= 128 && totalBlocks > i; i++ {
		lbn := totalBlocks - i
		if check(lbn) {
			return lbn, true
		}
	}
	return 0, false
}

type lbAddr struct {
	block uint32
	ref   uint16
}

func parseLongAD(b []byte, off int) (length uint32, loc lbAddr) {
	length = u32le(b, off)
	loc.block = u32le(b, off+4)
	loc.ref = u16le(b, off+8)
	return length, loc
}

func (u *udfBackend) partitionForRef(ref uint16) (udfPartition, error) {
	p, ok := u.partByRef[ref]
	if !ok {
		// Single-partition fallback: ref 0 maps to the only partition.
		if len(u.partByRef) == 1 {
			for _, v := range u.partByRef {
				return v, nil
			}
		}
		return udfPartition{}, fmt.Errorf("unknown UDF partition reference %d", ref)
	}
	return p, nil
}

func (u *udfBackend) findRootICB() (lbAddr, bool) {
	type candidate struct {
		part udfPartition
		ref  uint16
	}
	var cands []candidate
	for ref, p := range u.partByRef {
		cands = append(cands, candidate{p, ref})
	}
	// deterministic order by ref
	for i := 0; i < len(cands); i++ {
		for j := i + 1; j < len(cands); j++ {
			if cands[j].ref < cands[i].ref {
				cands[i], cands[j] = cands[j], cands[i]
			}
		}
	}
	for _, c := range cands {
		scan := min(c.part.length, 4096)
		for lbn := range scan {
			blk, err := u.readBlock(c.part.start + lbn)
			if err != nil {
				break
			}
			if tagID(blk) != 256 || !tagChecksumOK(blk, c.part.start+lbn, false) {
				continue
			}
			// FileSetDescriptor: RootDirectoryICB (LongAD) at offset 400.
			if len(blk) < 420 {
				continue
			}
			_, root := parseLongAD(blk, 400)
			if _, err := u.partitionForRef(root.ref); err != nil {
				continue
			}
			fe, err := u.readFileEntry(root)
			if err == nil && fe.isDir {
				return root, true
			}
		}
	}
	return lbAddr{}, false
}

// readFileEntry reads and caches a FileEntry / ExtendedFileEntry at icb.
func (u *udfBackend) readFileEntry(icb lbAddr) (*udfFileEntry, error) {
	key := fmt.Sprintf("%d:%d", icb.ref, icb.block)
	if fe, ok := u.feCache[key]; ok {
		return fe, nil
	}
	part, err := u.partitionForRef(icb.ref)
	if err != nil {
		return nil, err
	}
	blk, err := u.readBlock(part.start + icb.block)
	if err != nil {
		return nil, err
	}
	id := tagID(blk)
	if id != 261 && id != 266 {
		return nil, fmt.Errorf("expected file entry (261/266), got tag %d at block %d", id, icb.block)
	}
	fe := &udfFileEntry{}
	// ICBTag at 16: fileType at 27, flags at 34.
	fe.fileType = blk[27]
	fe.icbFlags = u16le(blk, 34)
	fe.isDir = fe.fileType == 4
	// LongAD is 16 bytes (extent length 4 + lb_addr 6 + implementation use 6).
	var lEA, lAD uint32
	var infoLen uint64
	var adOff int
	if id == 261 {
		infoLen = u64le(blk, 56)
		fe.modTime = parseUDFTimestamp(blk, 84)
		lEA = u32le(blk, 168)
		lAD = u32le(blk, 172)
		adOff = 176
	} else {
		infoLen = u64le(blk, 56)
		fe.modTime = parseUDFTimestamp(blk, 92)
		lEA = u32le(blk, 208)
		lAD = u32le(blk, 212)
		adOff = 216
	}
	fe.infoLen = int64(infoLen)
	adsStart := adOff + int(lEA)
	if adsStart < 0 || adsStart+int(lAD) > len(blk) || lAD > uint32(len(blk)) {
		return nil, fmt.Errorf("file entry allocation descriptors out of bounds (L_EA=%d L_AD=%d)", lEA, lAD)
	}
	ads := blk[adsStart : adsStart+int(lAD)]
	segs, err := u.parseAllocDescs(ads, byte(fe.icbFlags&0x7), icb.ref, 0)
	if err != nil {
		return nil, err
	}
	fe.segments = segs
	u.feCache[key] = fe
	return fe, nil
}

func parseUDFTimestamp(b []byte, off int) time.Time {
	if off+12 > len(b) {
		return time.Time{}
	}
	year := int(u16le(b, off+2))
	if year == 0 {
		return time.Time{}
	}
	return time.Date(year, time.Month(b[off+4]), int(b[off+5]), int(b[off+6]), int(b[off+7]), int(b[off+8]), 0, time.UTC)
}

// parseAllocDescs converts allocation descriptors to segments.
// adType: 0 short, 1 long, 2 extended, 3 (treated as short + chaining).
func (u *udfBackend) parseAllocDescs(ads []byte, adType byte, baseRef uint16, depth int) ([]udfSegment, error) {
	if depth > 16 {
		return nil, fmt.Errorf("allocation descriptor chaining too deep")
	}
	var out []udfSegment
	offset := 0
	for {
		var entLen int
		switch adType {
		case 0, 3:
			entLen = 8
		case 1, 2:
			entLen = 16
		default:
			return nil, fmt.Errorf("unknown allocation descriptor type %d", adType)
		}
		if offset+entLen > len(ads) {
			break
		}
		rawLen := u32le(ads, offset)
		extType := (rawLen >> 30) & 0x3
		length := int64(rawLen & 0x3FFFFFFF)
		if length == 0 && extType != 3 {
			offset += entLen
			continue
		}
		switch adType {
		case 0, 3:
			pos := u32le(ads, offset+4)
			if extType == 3 {
				sub, err := u.parseAllocExtBlock(pos, baseRef, depth)
				if err != nil {
					return nil, err
				}
				out = append(out, sub...)
			} else {
				part, err := u.partitionForRef(baseRef)
				if err != nil {
					return nil, err
				}
				out = append(out, udfSegment{
					absOffset: int64(part.start+pos) * int64(u.blockSize),
					length:    length,
					zero:      extType == 1 || extType == 2,
				})
			}
		case 1:
			_, loc := parseLongAD(ads, offset)
			if extType == 3 {
				sub, err := u.parseAllocExtBlockLoc(loc, depth)
				if err != nil {
					return nil, err
				}
				out = append(out, sub...)
			} else {
				part, err := u.partitionForRef(loc.ref)
				if err != nil {
					return nil, err
				}
				out = append(out, udfSegment{
					absOffset: int64(part.start+loc.block) * int64(u.blockSize),
					length:    length,
					zero:      extType == 1 || extType == 2,
				})
			}
		case 2:
			// Extended AD (18 bytes): extLength(0), recordedLength(4),
			// informationLength(8), extLocation lb_addr{block(12), ref(16)}.
			infoLen := int64(u32le(ads, offset+8))
			locBlock := u32le(ads, offset+12)
			locRef := u16le(ads, offset+16)
			if extType == 3 {
				sub, err := u.parseAllocExtBlockLoc(lbAddr{block: locBlock, ref: locRef}, depth)
				if err != nil {
					return nil, err
				}
				out = append(out, sub...)
			} else {
				part, err := u.partitionForRef(locRef)
				if err != nil {
					return nil, err
				}
				segLen := infoLen
				if segLen == 0 {
					segLen = length
				}
				out = append(out, udfSegment{
					absOffset: int64(part.start+locBlock) * int64(u.blockSize),
					length:    segLen,
					zero:      extType == 1 || extType == 2,
				})
			}
			entLen = 18
			if offset+entLen > len(ads) && adType == 2 {
				// If the buffer only holds 16-byte entries, fall back.
				entLen = 16
			}
		}
		offset += entLen
	}
	return out, nil
}

func (u *udfBackend) parseAllocExtBlock(posInBase uint32, baseRef uint16, depth int) ([]udfSegment, error) {
	return u.parseAllocExtBlockLoc(lbAddr{block: posInBase, ref: baseRef}, depth)
}

func (u *udfBackend) parseAllocExtBlockLoc(loc lbAddr, depth int) ([]udfSegment, error) {
	part, err := u.partitionForRef(loc.ref)
	if err != nil {
		return nil, err
	}
	blk, err := u.readBlock(part.start + loc.block)
	if err != nil {
		return nil, err
	}
	if tagID(blk) != 262 {
		return nil, fmt.Errorf("expected allocation extent descriptor (262), got %d", tagID(blk))
	}
	lAD := u32le(blk, 24)
	if int(lAD) > len(blk)-28 {
		return nil, fmt.Errorf("allocation extent descriptor length %d out of bounds", lAD)
	}
	// AED entries use the same descriptor format as the owning FE. We do not
	// know it here; short descriptors are the overwhelmingly common case in
	// AEDs for CD media. Try short format.
	return u.parseAllocDescs(blk[28:28+lAD], 0, loc.ref, depth+1)
}

// segmentReader reads a file described by segments, capped at size bytes.
type segmentReader struct {
	ra       io.ReaderAt
	segments []udfSegment
	size     int64
	pos      int64
}

func (r *segmentReader) Read(p []byte) (int, error) {
	if r.pos >= r.size {
		return 0, io.EOF
	}
	// locate segment containing pos
	off := r.pos
	idx := 0
	acc := int64(0)
	for ; idx < len(r.segments); idx++ {
		seg := r.segments[idx]
		if off < acc+seg.length {
			break
		}
		acc += seg.length
	}
	if idx >= len(r.segments) {
		// Positions beyond recorded extents read as zeros.
		n := int64(len(p))
		if rem := r.size - r.pos; n > rem {
			n = rem
		}
		for i := int64(0); i < n; i++ {
			p[i] = 0
		}
		r.pos += n
		return int(n), nil
	}
	seg := r.segments[idx]
	within := off - acc
	avail := seg.length - within
	if int64(len(p)) > avail {
		p = p[:avail]
	}
	if rem := r.size - r.pos; int64(len(p)) > rem {
		p = p[:rem]
	}
	if seg.zero {
		for i := range p {
			p[i] = 0
		}
		r.pos += int64(len(p))
		return len(p), nil
	}
	n, err := r.ra.ReadAt(p, seg.absOffset+within)
	r.pos += int64(n)
	return n, err
}

func (r *segmentReader) Close() error { return nil }

// readSegmentRange reads [off, off+n) of a segmented file (for directories).
func (u *udfBackend) readSegmentRange(segs []udfSegment, off, n int64) ([]byte, error) {
	r := &segmentReader{ra: u.f, segments: segs, size: off + n + (1 << 40)}
	r.pos = off
	buf := make([]byte, n)
	read := 0
	for read < len(buf) {
		m, err := r.Read(buf[read:])
		read += m
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		if m == 0 {
			break
		}
	}
	return buf[:read], nil
}

func decodeUDFName(fid []byte) string {
	if len(fid) == 0 {
		return ""
	}
	comp := fid[0]
	data := fid[1:]
	var s string
	switch comp {
	case 8:
		runes := make([]rune, len(data))
		for i, b := range data {
			runes[i] = rune(b)
		}
		s = string(runes)
	case 16:
		s = utf16DecodeBE(data)
	default:
		s = string(data)
	}
	// Strip ";version" suffix if present.
	if i := strings.LastIndexByte(s, ';'); i >= 0 {
		suffix := s[i+1:]
		ok := len(suffix) > 0
		for _, c := range suffix {
			if c < '0' || c > '9' {
				ok = false
			}
		}
		if ok {
			s = s[:i]
		}
	}
	return strings.Trim(s, "\x00")
}

type fidRecord struct {
	name     string
	chars    byte
	icb      lbAddr
	isParent bool
}

// parseFIDStream parses a UDF directory data stream. FIDs are packed
// back-to-back (each padded to a 4-byte boundary) and may cross logical
// block boundaries. Some writers instead zero-pad to the next block
// boundary mid-stream; that padding is skipped.
func parseFIDStream(data []byte, blockSize uint32) ([]fidRecord, error) {
	if blockSize == 0 {
		blockSize = 2048
	}
	var out []fidRecord
	for off := 0; off < len(data); {
		if off+38 > len(data) {
			break // trailing padding shorter than a header
		}
		if tagID(data[off:]) != 257 {
			blkEnd := min(((off/int(blockSize))+1)*int(blockSize), len(data))
			if allZeroBytes(data[off:blkEnd]) {
				off = blkEnd
				continue
			}
			return nil, fmt.Errorf("unexpected tag %d at directory offset %d", tagID(data[off:]), off)
		}
		chars := data[off+18]
		lFI := int(data[off+19])
		lIU := int(u16le(data, off+36))
		entLen := 38 + lIU + lFI
		padded := (entLen + 3) &^ 3
		if off+padded > len(data) {
			return nil, fmt.Errorf("file identifier overruns directory data at offset %d", off)
		}
		_, icb := parseLongAD(data, off+20)
		nameStart := off + 38 + lIU
		out = append(out, fidRecord{
			name:     decodeUDFName(data[nameStart : nameStart+lFI]),
			chars:    chars,
			icb:      icb,
			isParent: lFI == 0 || chars&0x08 != 0,
		})
		off += padded
	}
	return out, nil
}

func allZeroBytes(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func (u *udfBackend) listFiles() ([]SourceFile, error) {
	root, ok := u.rootICB, u.rootFound
	if !ok {
		root, ok = u.findRootICB()
		if !ok {
			return nil, fmt.Errorf("UDF root directory not found")
		}
		u.rootICB, u.rootFound = root, true
	}
	var files []SourceFile
	visited := map[string]bool{}
	var walk func(icb lbAddr, prefix string, depth int) error
	walk = func(icb lbAddr, prefix string, depth int) error {
		if depth > 32 {
			return fmt.Errorf("UDF directory nesting too deep")
		}
		key := fmt.Sprintf("%d:%d", icb.ref, icb.block)
		if visited[key] {
			return fmt.Errorf("UDF directory cycle at %s", key)
		}
		visited[key] = true
		defer delete(visited, key)
		fe, err := u.readFileEntry(icb)
		if err != nil {
			return err
		}
		if !fe.isDir {
			return fmt.Errorf("UDF ICB %s is not a directory", key)
		}
		// Parse the directory as a continuous FID stream: entries are
		// padded to 4-byte boundaries and may cross logical block
		// boundaries (oscdimg does this; restarting at each block would
		// lose every entry after the first straddling FID).
		if fe.infoLen < 0 || fe.infoLen > 64<<20 {
			return fmt.Errorf("UDF directory %s has implausible size %d", key, fe.infoLen)
		}
		data, err := u.readSegmentRange(fe.segments, 0, fe.infoLen)
		if err != nil {
			return err
		}
		entries, err := parseFIDStream(data, u.blockSize)
		if err != nil {
			return fmt.Errorf("parsing UDF directory %s: %w", key, err)
		}
		for _, ent := range entries {
			if ent.chars&0x04 != 0 { // deleted
				continue
			}
			if ent.isParent || ent.name == "" || ent.name == "." || ent.name == ".." {
				continue
			}
			childFE, err := u.readFileEntry(ent.icb)
			if err != nil {
				// Do not silently drop the entry: a partial listing
				// missing e.g. sources/install.wim would be chosen
				// over the ISO view and break Windows detection.
				// Failing the walk lets OpenSource fall back to ISO.
				return fmt.Errorf("reading UDF entry %q: %w", ent.name, err)
			}
			if childFE.fileType != 4 && childFE.fileType != 5 {
				continue
			}
			childPath := ent.name
			if prefix != "" {
				childPath = prefix + "/" + ent.name
			}
			files = append(files, SourceFile{
				Path:    childPath,
				Size:    childFE.infoLen,
				IsDir:   childFE.isDir,
				ModTime: childFE.modTime,
				ref:     ent.icb,
			})
			if childFE.isDir && ent.chars&0x10 == 0 {
				if err := walk(ent.icb, childPath, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root, "", 0); err != nil {
		return nil, err
	}
	return files, nil
}

func (u *udfBackend) openReaderAt(f SourceFile) (io.ReaderAt, error) {
	icb, ok := f.ref.(lbAddr)
	if !ok {
		return nil, fmt.Errorf("internal: bad UDF reference for %s", f.Path)
	}
	fe, err := u.readFileEntry(icb)
	if err != nil {
		return nil, err
	}
	return &segmentReaderAt{ra: u.f, segments: fe.segments, size: f.Size}, nil
}

// segmentReaderAt reads segmented UDF file data at arbitrary offsets.
type segmentReaderAt struct {
	ra       io.ReaderAt
	segments []udfSegment
	size     int64
}

func (r *segmentReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}
	if off >= r.size {
		return 0, io.EOF
	}
	var done int
	var segStart int64
	for _, seg := range r.segments {
		segEnd := segStart + seg.length
		if off < segEnd && done < len(p) {
			start := max(off, segStart)
			want := int(min(segEnd-start, int64(len(p)-done)))
			dst := p[done : done+want]
			if seg.zero {
				for i := range dst {
					dst[i] = 0
				}
				done += want
			} else {
				n, err := r.ra.ReadAt(dst, seg.absOffset+(start-segStart))
				done += n
				if err != nil {
					return done, err
				}
			}
		}
		segStart = segEnd
		if done >= len(p) {
			break
		}
	}
	if done < len(p) {
		return done, io.EOF
	}
	return done, nil
}

func (u *udfBackend) openFile(f SourceFile) (io.ReadCloser, error) {
	icb, ok := f.ref.(lbAddr)
	if !ok {
		return nil, fmt.Errorf("internal: bad UDF reference for %s", f.Path)
	}
	fe, err := u.readFileEntry(icb)
	if err != nil {
		return nil, err
	}
	return &segmentReader{ra: u.f, segments: fe.segments, size: f.Size}, nil
}

func (u *udfBackend) close() error { return nil }
