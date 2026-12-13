package notwoe

// ISO9660 reader: Primary Volume Descriptor, Joliet supplementary descriptors,
// Rock Ridge (NM/CE) names, multi-extent files, El Torito boot catalog.

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const isoSectorSize = 2048

type isoExtent struct {
	lba    uint32 // first sector
	length int64  // bytes
}

type isoBackend struct {
	f    *os.File
	info IsoInfo
	/* chosen tree */
	joliet      bool // a Joliet descriptor exists
	useJoliet   bool // the chosen tree is the Joliet tree
	rockRidge   bool
	rootRecord  []byte // 34-byte directory record from chosen descriptor
	primaryRoot []byte
	jolietRoot  []byte
	catalogLBA  uint32
	hasCatalog  bool
}

func tryISO(f *os.File) (*isoBackend, error) {
	b := &isoBackend{f: f}
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() < 18*isoSectorSize {
		return nil, fmt.Errorf("file too small to be an ISO image (%d bytes)", st.Size())
	}
	var pvd, joliet []byte
	terminator := false
	for sector := int64(16); sector < 16+64; sector++ {
		buf := make([]byte, isoSectorSize)
		if _, err := f.ReadAt(buf, sector*isoSectorSize); err != nil {
			break
		}
		if string(buf[1:6]) != "CD001" {
			break
		}
		typ := buf[0]
		switch typ {
		case 1:
			if pvd == nil {
				pvd = buf
			}
		case 2:
			if joliet == nil && isJolietEscape(buf[88:120]) {
				joliet = buf
			}
		case 0:
			if b.catalogLBA == 0 && strings.HasPrefix(string(buf[7:40]), "EL TORITO SPECIFICATION") {
				b.hasCatalog = true
				b.catalogLBA = u32le(buf, 0x47)
			}
		case 255:
			terminator = true
			// Other descriptor types (e.g. ISO partition descriptors on
			// multi-volume sets) are ignored; scanning continues until
			// the terminator or the sector limit.
		}
		if terminator {
			break
		}
	}
	if pvd == nil {
		return nil, fmt.Errorf("no ISO9660 Primary Volume Descriptor at sector 16")
	}
	b.info.SystemID = trimField(string(pvd[8:40]))
	b.info.VolumeID = trimField(string(pvd[40:72]))
	b.info.Publisher = trimField(string(pvd[318:446]))
	// Rock Ridge detection happens from the root record (SP). Checked below.
	// (The PVD's root record field is only 34 bytes and cannot hold the
	// System Use area, so detection reads the root directory itself.)
	b.primaryRoot = append([]byte(nil), pvd[156:190]...)
	if joliet != nil {
		b.jolietRoot = append([]byte(nil), joliet[156:190]...)
		b.joliet = true
	}
	// Prefer Joliet tree unless the primary tree carries Rock Ridge names.
	b.rockRidge = b.detectRockRidgeRoot()
	b.info.HasRockRidge = b.rockRidge
	b.info.HasJoliet = b.joliet
	if b.rockRidge {
		b.rootRecord = b.primaryRoot
	} else if b.joliet {
		b.rootRecord = b.jolietRoot
		b.useJoliet = true
	} else {
		b.rootRecord = b.primaryRoot
	}
	if b.hasCatalog && b.catalogLBA > 0 {
		if cat, err := b.parseElTorito(); err == nil {
			b.info.ElTorito = cat
		}
	}
	return b, nil
}

func trimField(s string) string {
	s = strings.Trim(s, " \x00")
	return s
}

func isJolietEscape(b []byte) bool {
	return len(b) >= 3 && b[0] == 0x25 && b[1] == 0x2F && (b[2] == 0x40 || b[2] == 0x43 || b[2] == 0x45)
}

func (b *isoBackend) parseElTorito() (*ElToritoInfo, error) {
	cat, err := b.readSectors(b.catalogLBA, 1)
	if err != nil {
		return nil, err
	}
	info := &ElToritoInfo{CatalogLBA: b.catalogLBA}
	if len(cat) < 64 {
		return nil, fmt.Errorf("boot catalog too small")
	}
	// Validation entry.
	if cat[0] != 1 {
		return nil, fmt.Errorf("invalid El Torito validation entry")
	}
	platform := cat[1]
	// Default/initial entry at offset 32.
	parseEntry := func(off int, plat byte, isDefault bool) {
		if off+32 > len(cat) {
			return
		}
		e := ElToritoEntry{
			PlatformID:  plat,
			Bootable:    cat[off] == 0x88,
			MediaType:   cat[off+1],
			SystemType:  cat[off+4],
			LoadSegment: u16le(cat, off+2),
			SectorCount: u16le(cat, off+6),
			LoadLBA:     u32le(cat, off+8),
			IsDefault:   isDefault,
		}
		info.Entries = append(info.Entries, e)
	}
	parseEntry(32, platform, true)
	// Section headers follow.
	off := 64
	gotAll := false
	for off+32 <= len(cat) && !gotAll {
		hdrInd := cat[off]
		if hdrInd != 0x90 && hdrInd != 0x91 {
			break
		}
		secPlatform := cat[off+1]
		n := int(u16le(cat, off+2))
		if n < 0 || n > 255 {
			break
		}
		for i := range n {
			parseEntry(off+32+i*32, secPlatform, false)
		}
		off += 32 + n*32
		if hdrInd == 0x90 {
			gotAll = true
		}
	}
	// If catalog spans more sectors (large UEFI images lists rarely do),
	// entries beyond the first sector are ignored — boot entries are at start.
	return info, nil
}

func (b *isoBackend) readSectors(lba uint32, count int) ([]byte, error) {
	buf := make([]byte, count*isoSectorSize)
	_, err := b.f.ReadAt(buf, int64(lba)*isoSectorSize)
	return buf, err
}

func (b *isoBackend) close() error { return nil } // file owned by source

type dirRecord struct {
	name         string // decoded display name (no version suffix)
	rawIdent     []byte
	isDir        bool
	hidden       bool
	multiNext    bool
	extents      []isoExtent
	size         int64
	modTime      time.Time
	rrName       string
	pendingMulti bool
}

// readExtentsInto reads the full logical contents of extents (capped).
func (b *isoBackend) readExtents(extents []isoExtent, total int64, capBytes int64) ([]byte, error) {
	if total < 0 || total > capBytes {
		return nil, fmt.Errorf("extent data too large (%d bytes)", total)
	}
	out := make([]byte, 0, total)
	for _, e := range extents {
		if int64(len(out)) >= total {
			break
		}
		want := e.length
		if rem := total - int64(len(out)); want > rem {
			want = rem
		}
		buf := make([]byte, want)
		if _, err := b.f.ReadAt(buf, int64(e.lba)*isoSectorSize); err != nil && int64(len(out))+want > 0 {
			// Tolerate short reads at EOF only if we already have data? No: surface.
			if err != io.EOF {
				return nil, err
			}
		}
		out = append(out, buf...)
	}
	if int64(len(out)) < total {
		return nil, fmt.Errorf("short read on extent data (%d of %d bytes)", len(out), total)
	}
	return out, nil
}

func parseDirRecord(b *isoBackend, rec []byte) (*dirRecord, error) {
	if len(rec) < 34 {
		return nil, fmt.Errorf("directory record too short")
	}
	recLen := int(rec[0])
	if recLen < 34 || recLen > len(rec) {
		return nil, fmt.Errorf("invalid directory record length %d", recLen)
	}
	extAttrLen := int(rec[1])
	lba := u32le(rec, 2)
	dataLen := int64(u32le(rec, 10))
	flags := rec[25]
	unitSize := rec[26]
	if unitSize != 0 {
		return nil, fmt.Errorf("interleaved files are not supported")
	}
	// Fixed part is 33 bytes: length-of-identifier at byte 32, identifier
	// starts at byte 33, followed by a padding byte when idLen is even.
	idLen := int(rec[32])
	if 33+idLen > recLen {
		return nil, fmt.Errorf("directory record identifier overruns record")
	}
	ident := append([]byte(nil), rec[33:33+idLen]...)
	// System Use area
	sysUseStart := 33 + idLen
	if idLen%2 == 0 {
		sysUseStart++
	}
	var sysUse []byte
	if sysUseStart < recLen {
		sysUse = rec[sysUseStart:recLen]
	}
	r := &dirRecord{
		rawIdent:  ident,
		isDir:     flags&0x02 != 0,
		hidden:    flags&0x01 != 0,
		multiNext: flags&0x80 != 0,
		size:      dataLen,
	}
	effLBA := lba + uint32(extAttrLen)
	r.extents = []isoExtent{{lba: effLBA, length: dataLen}}
	// timestamp: year-1900, month, day, hour, min, sec, tz
	r.modTime = time.Date(1900+int(rec[18]), time.Month(rec[19]), int(rec[20]), int(rec[21]), int(rec[22]), int(rec[23]), 0, time.UTC)
	// Rock Ridge NM name (primary tree only)
	if b.rockRidge && !b.useJoliet {
		if nm, err := b.rrNameFor(sysUse); err == nil && nm != "" {
			r.rrName = nm
		}
	}
	r.name = b.decodeIdent(r)
	return r, nil
}

func (b *isoBackend) decodeIdent(r *dirRecord) string {
	if r.rrName != "" {
		return r.rrName
	}
	if len(r.rawIdent) == 1 && (r.rawIdent[0] == 0x00 || r.rawIdent[0] == 0x01) {
		return "." // '.' or '..'
	}
	var s string
	if b.useJoliet {
		s = utf16DecodeBE(r.rawIdent)
	} else {
		s = string(r.rawIdent)
	}
	// Strip ;version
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
	// Strip trailing dot with empty extension ("NAME." -> "NAME")
	s = strings.TrimSuffix(s, ".")
	return s
}

// detectRockRidgeRoot reads the first record ('.') of the primary root
// directory and checks for the Rock Ridge "SP" System Use entry.
func (b *isoBackend) detectRockRidgeRoot() bool {
	if len(b.primaryRoot) < 34 {
		return false
	}
	lba := u32le(b.primaryRoot, 2)
	buf := make([]byte, isoSectorSize)
	if _, err := b.f.ReadAt(buf, int64(lba)*isoSectorSize); err != nil {
		return false
	}
	recLen := int(buf[0])
	if recLen < 34 || recLen > len(buf) {
		return false
	}
	return hasRockRidgeSP(buf[:recLen])
}

func hasRockRidgeSP(rootRec []byte) bool {
	if len(rootRec) < 34 {
		return false
	}
	idLen := int(rootRec[32])
	start := 33 + idLen
	if idLen%2 == 0 {
		start++
	}
	if start+4 > len(rootRec) {
		return false
	}
	return string(rootRec[start:start+2]) == "SP"
}

// rrNameFor extracts a Rock Ridge NM name, following CE continuations.
func (b *isoBackend) rrNameFor(sysUse []byte) (string, error) {
	var name []byte
	queue := [][]byte{sysUse}
	for guard := 0; guard < 16 && len(queue) > 0; guard++ {
		data := queue[0]
		queue = queue[1:]
		for off := 0; off+4 <= len(data); {
			sig := string(data[off : off+2])
			l := int(data[off+2])
			if l < 4 || off+l > len(data) {
				break
			}
			entry := data[off : off+l]
			switch sig {
			case "NM":
				if len(entry) >= 5 {
					fl := entry[4]
					if fl&0x02 != 0 {
						return ".", nil
					}
					if fl&0x04 != 0 {
						return "..", nil
					}
					name = append(name, entry[5:]...)
				}
			case "CE":
				if len(entry) >= 28 {
					block := u32le(entry, 4)
					offset := u32le(entry, 12)
					length := u32le(entry, 20)
					if length <= 1<<20 {
						buf := make([]byte, length)
						if _, err := b.f.ReadAt(buf, int64(block)*isoSectorSize+int64(offset)); err == nil {
							queue = append(queue, buf)
						}
					}
				}
			}
			off += l
		}
	}
	return string(name), nil
}

// parseDirectory parses one directory's data into records (grouping
// multi-extent files).
func (b *isoBackend) parseDirectory(data []byte) ([]*dirRecord, error) {
	var out []*dirRecord
	off := 0
	for off < len(data) {
		// zero padding to the next sector boundary
		if data[off] == 0 {
			next := ((off / isoSectorSize) + 1) * isoSectorSize
			if next <= off {
				next = off + isoSectorSize
			}
			off = next
			continue
		}
		recLen := int(data[off])
		if recLen < 34 {
			return nil, fmt.Errorf("invalid directory record length %d at offset %d", recLen, off)
		}
		if off+recLen > len(data) {
			return nil, fmt.Errorf("directory record overruns directory extent")
		}
		rec, err := parseDirRecord(b, data[off:off+recLen])
		if err != nil {
			return nil, err
		}
		off += recLen
		if len(rec.rawIdent) == 1 && (rec.rawIdent[0] == 0x00 || rec.rawIdent[0] == 0x01) {
			continue // '.' and '..'
		}
		// Multi-extent grouping: this record continues the previous one.
		if len(out) > 0 && out[len(out)-1].pendingMulti {
			last := out[len(out)-1]
			if last.name != rec.name || last.isDir {
				return nil, fmt.Errorf("multi-extent file %q: inconsistent continuation %q", last.name, rec.name)
			}
			last.extents = append(last.extents, rec.extents...)
			last.size += rec.size
			last.pendingMulti = rec.multiNext
			continue
		}
		rec.pendingMulti = rec.multiNext
		out = append(out, rec)
	}
	if len(out) > 0 && out[len(out)-1].pendingMulti {
		return nil, fmt.Errorf("truncated multi-extent file %q", out[len(out)-1].name)
	}
	return out, nil
}

// listFiles walks the chosen tree, falling back to the alternate
// (primary/Joliet) tree if the chosen one yields no files — some writers
// emit an empty Joliet tree on UDF hybrid discs.
func (b *isoBackend) listFiles() ([]SourceFile, error) {
	files, err := b.walkTree(b.rootRecord)
	// The alternate tree is worth trying when the chosen tree failed, is
	// empty, or does not contain a Windows install image (some writers emit
	// a partial Joliet tree on bridge discs, and vice versa).
	needAlt := err != nil || len(files) == 0 || detectWindows(files).InstallImage == ""
	if !needAlt {
		return files, nil
	}
	var altRoot []byte
	var altJoliet bool
	if b.useJoliet && b.primaryRoot != nil {
		altRoot, altJoliet = b.primaryRoot, false
	} else if !b.useJoliet && b.jolietRoot != nil && !b.rockRidge {
		altRoot, altJoliet = b.jolietRoot, true
	}
	if altRoot != nil {
		saved := b.useJoliet
		b.useJoliet = altJoliet
		altFiles, altErr := b.walkTree(altRoot)
		if altErr == nil && (len(altFiles) > len(files) || detectWindows(altFiles).InstallImage != "") {
			return altFiles, nil
		}
		b.useJoliet = saved
	}
	return files, err
}

func (b *isoBackend) walkTree(rootRecord []byte) ([]SourceFile, error) {
	root, err := parseDirRecord(b, rootRecord)
	if err != nil {
		return nil, err
	}
	var files []SourceFile
	visited := map[uint32]bool{}
	var walk func(rec *dirRecord, prefix string, depth int) error
	walk = func(rec *dirRecord, prefix string, depth int) error {
		if depth > 32 {
			return fmt.Errorf("directory nesting too deep at %q", prefix)
		}
		for _, e := range rec.extents {
			if visited[e.lba] {
				return fmt.Errorf("directory cycle detected at sector %d", e.lba)
			}
			visited[e.lba] = true
		}
		data, err := b.readExtents(rec.extents, rec.size, 32<<20)
		if err != nil {
			return err
		}
		records, err := b.parseDirectory(data)
		if err != nil {
			return err
		}
		for _, child := range records {
			childPath := child.name
			if prefix != "" {
				childPath = prefix + "/" + child.name
			}
			sf := SourceFile{
				Path:    childPath,
				Size:    child.size,
				IsDir:   child.isDir,
				ModTime: child.modTime,
				ref:     child.extents,
			}
			files = append(files, sf)
			if child.isDir {
				if err := walk(child, childPath, depth+1); err != nil {
					return err
				}
			}
		}
		for _, e := range rec.extents {
			delete(visited, e.lba)
		}
		return nil
	}
	if err := walk(root, "", 0); err != nil {
		return nil, err
	}
	return files, nil
}

func (b *isoBackend) openReaderAt(f SourceFile) (io.ReaderAt, error) {
	extents, ok := f.ref.([]isoExtent)
	if !ok {
		return nil, fmt.Errorf("internal: bad ISO extent reference for %s", f.Path)
	}
	return &extentReaderAt{ra: b.f, extents: extents, size: f.Size}, nil
}

// extentReaderAt reads concatenated ISO extents at arbitrary offsets.
type extentReaderAt struct {
	ra      io.ReaderAt
	extents []isoExtent
	size    int64
}

func (r *extentReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}
	if off >= r.size {
		return 0, io.EOF
	}
	var done int
	var segStart int64
	for _, e := range r.extents {
		segEnd := segStart + e.length
		if off < segEnd && done < len(p) {
			start := max(off, segStart)
			want := int(min(segEnd-start, int64(len(p)-done)))
			n, err := r.ra.ReadAt(p[done:done+want], int64(e.lba)*isoSectorSize+(start-segStart))
			done += n
			if err != nil {
				return done, err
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

func (b *isoBackend) openFile(f SourceFile) (io.ReadCloser, error) {
	extents, ok := f.ref.([]isoExtent)
	if !ok {
		return nil, fmt.Errorf("internal: bad ISO extent reference for %s", f.Path)
	}
	r := &multiExtentReader{ra: b.f, extents: extents, size: f.Size}
	return r, nil
}

// multiExtentReader sequentially reads concatenated ISO extents.
type multiExtentReader struct {
	ra      io.ReaderAt
	extents []isoExtent
	size    int64
	pos     int64
	idx     int
	idxPos  int64 // offset within current extent
}

func (r *multiExtentReader) Read(p []byte) (int, error) {
	if r.pos >= r.size {
		return 0, io.EOF
	}
	for r.idx < len(r.extents) && r.idxPos >= r.extents[r.idx].length {
		r.idx++
		r.idxPos = 0
	}
	if r.idx >= len(r.extents) {
		return 0, io.EOF
	}
	e := r.extents[r.idx]
	avail := e.length - r.idxPos
	remain := r.size - r.pos
	if int64(len(p)) > avail {
		p = p[:avail]
	}
	if int64(len(p)) > remain {
		p = p[:remain]
	}
	if len(p) == 0 {
		return 0, io.EOF
	}
	n, err := r.ra.ReadAt(p, int64(e.lba)*isoSectorSize+r.idxPos)
	r.pos += int64(n)
	r.idxPos += int64(n)
	return n, err
}

func (r *multiExtentReader) Close() error { return nil }
