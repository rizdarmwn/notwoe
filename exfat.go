package notwoe

// exFAT formatter/writer for the Windows-mode data partition. Files and
// directories are allocated as single contiguous extents (NoFatChain), the
// layout used for fast sequential writes. FAT
// chains are emitted for the system areas (allocation bitmap, up-case table,
// root directory) whose directory entries carry no NoFatChain flag.

import (
	"fmt"
	"io"
	"unicode"
	"unicode/utf16"
)

type exfatOptions struct {
	Label       string
	VolumeID    uint32
	ClusterSize uint32 // bytes; 0 = auto, else a power of two between 512 and 32 MiB
}

type exfatInfo struct {
	startCluster  uint32
	clusterCount  uint32
	dirEntryBytes int64
}

type exfatPlan struct {
	root            *planNode
	info            map[*planNode]*exfatInfo
	allocOrder      []*planNode
	clusterSize     uint32
	contentClusters uint32
	requiredSectors uint64
	upcase          []byte
	upcaseChecksum  uint32
	upcaseClusters  uint32
	label           string
}

func exfatEntryCountForChild(name string) int {
	units := len(utf16.Encode([]rune(name)))
	return 1 + 1 + (units+14)/15
}

func chooseExFATClusterSize(dataBytes int64) uint32 {
	switch {
	case dataBytes < 16<<20:
		return 4 << 10
	case dataBytes < 8<<30:
		return 32 << 10
	case dataBytes < 256<<30:
		return 128 << 10
	default:
		return 1 << 20
	}
}

func planEXFAT(files []planFile, opts exfatOptions) (*exfatPlan, error) {
	root, err := buildPlanTree(files)
	if err != nil {
		return nil, err
	}
	plan := &exfatPlan{
		root: root,
		info: map[*planNode]*exfatInfo{root: {}},
	}
	plan.label = sanitizeLabel(opts.Label, 11)
	// Validate names fit exFAT limits (255 UTF-16 units).
	var validate func(n *planNode) error
	validate = func(n *planNode) error {
		for _, c := range n.children {
			if len(utf16.Encode([]rune(c.name))) > 255 {
				return fmt.Errorf("%s: file name exceeds 255 UTF-16 units", c.path)
			}
			if err := validate(c); err != nil {
				return err
			}
		}
		return nil
	}
	if err := validate(root); err != nil {
		return nil, err
	}
	plan.allocOrder = append(plan.allocOrder, root)
	var orderWalk func(n *planNode)
	orderWalk = func(n *planNode) {
		for _, c := range n.children {
			plan.allocOrder = append(plan.allocOrder, c)
			if _, ok := plan.info[c]; !ok {
				plan.info[c] = &exfatInfo{}
			}
			orderWalk(c)
		}
	}
	orderWalk(root)

	// Data size estimate for cluster-size choice.
	var dataBytes int64
	_, fileNodes := collectPlanNodes(root)
	for _, f := range fileNodes {
		dataBytes += f.size
	}
	if opts.ClusterSize != 0 {
		cs := opts.ClusterSize
		if cs < 512 || cs > 32<<20 || (cs&(cs-1)) != 0 {
			return nil, fmt.Errorf("invalid exFAT cluster size %d (want a power of two between 512 and 32 MiB)", cs)
		}
		plan.clusterSize = cs
	} else {
		plan.clusterSize = chooseExFATClusterSize(dataBytes)
	}
	plan.upcase = buildUpcaseTable()
	plan.upcaseChecksum = exfatChecksum32(plan.upcase)
	plan.upcaseClusters = uint32(ceilDivInt64(int64(len(plan.upcase)), int64(plan.clusterSize)))
	plan.upcaseClusters = max(plan.upcaseClusters, 1)

	// Per-node cluster counts (excluding bitmap/upcase system clusters).
	var content uint32
	for _, n := range plan.allocOrder {
		info := plan.info[n]
		if n.isDir {
			entries := 0
			if n == root {
				entries += 2 // bitmap + upcase
				if plan.label != "" {
					entries += 1 // volume label
				}
			}
			for _, c := range n.children {
				entries += exfatEntryCountForChild(c.name)
			}
			info.dirEntryBytes = int64(entries) * 32
			info.clusterCount = uint32(ceilDivInt64(info.dirEntryBytes, int64(plan.clusterSize)))
			info.clusterCount = max(info.clusterCount, 1)
		} else {
			info.dirEntryBytes = n.size
			info.clusterCount = uint32(ceilDivInt64(n.size, int64(plan.clusterSize)))
		}
		content += info.clusterCount
	}
	plan.contentClusters = content

	// Iterate required volume size: bitmap size depends on cluster count.
	spc := plan.clusterSize / 512
	totalClusters := content + plan.upcaseClusters + 1
	for range 32 {
		bitmapBytes := (int64(totalClusters) + 7) / 8
		bitmapClusters := uint32(ceilDivInt64(bitmapBytes, int64(plan.clusterSize)))
		bitmapClusters = max(bitmapClusters, 1)
		newTotal := content + plan.upcaseClusters + bitmapClusters
		fatSectors := (uint64(newTotal) + 2) * 4
		fatSectors = (fatSectors + 511) / 512
		heapOffset := alignUpUint64(24+fatSectors, uint64(spc))
		plan.requiredSectors = heapOffset + uint64(newTotal)*uint64(spc)
		if newTotal == totalClusters {
			break
		}
		totalClusters = newTotal
	}
	return plan, nil
}

func (plan *exfatPlan) requiredBytes() int64 {
	return int64(plan.requiredSectors) * 512
}

// --- checksums ---------------------------------------------------------------

func exfatChecksum16(data []byte, skipFirstTwo bool) uint16 {
	var cs uint16
	for i, b := range data {
		if skipFirstTwo && (i == 2 || i == 3) {
			continue
		}
		cs = (cs>>1 | cs<<15) + uint16(b)
	}
	return cs
}

func exfatChecksum32(data []byte) uint32 {
	var cs uint32
	for _, b := range data {
		cs = (cs>>1 | cs<<31) + uint32(b)
	}
	return cs
}

func exfatNameHash(name string) uint16 {
	units := utf16.Encode([]rune(name))
	buf := make([]byte, 0, len(units)*2)
	for _, u := range units {
		up := u
		if u < 0xD800 || u > 0xDFFF {
			if r := unicode.ToUpper(rune(u)); r <= 0xFFFF {
				up = uint16(r)
			}
		}
		buf = append(buf, byte(up), byte(up>>8))
	}
	return exfatChecksum16(buf, false)
}

// buildUpcaseTable emits the compressed up-case table for the whole BMP.
// Identity runs are encoded as 0xFFFF followed by the run length (the skip
// marker defined by the exFAT specification); other characters emit their
// upper-case mapping directly.
func buildUpcaseTable() []byte {
	units := make([]uint16, 0, 8192)
	up := func(c uint16) uint16 {
		if c >= 0xD800 && c <= 0xDFFF {
			return c
		}
		if r := unicode.ToUpper(rune(c)); r <= 0xFFFF {
			return uint16(r)
		}
		return c
	}
	i := 0
	for i <= 0xFFFF {
		c := uint16(i)
		if up(c) == c {
			j := i
			for j <= 0xFFFF && up(uint16(j)) == uint16(j) {
				j++
			}
			run := j - i
			units = append(units, 0xFFFF, uint16(run))
			i = j
		} else {
			units = append(units, up(c))
			i++
		}
	}
	out := make([]byte, len(units)*2)
	for i, u := range units {
		put16le(out, i*2, u)
	}
	return out
}

// --- writing -----------------------------------------------------------------

// writeEXFAT writes a complete exFAT volume into the partition at offset.
// partitionSectors is the full partition size; plan.clusterSize is preserved.
func writeEXFAT(w io.WriterAt, partitionOffset int64, partitionSectors uint64, plan *exfatPlan, opts exfatOptions, progress func(int64) error) error {
	cs := plan.clusterSize
	spc := cs / 512
	// Layout iteration for actual partition size.
	fatSectors := uint64(1)
	var heapOffsetSeq, clusterCount uint64
	for range 16 {
		heapOffsetSeq = alignUpUint64(24+fatSectors, uint64(spc))
		if partitionSectors <= heapOffsetSeq {
			return fmt.Errorf("exFAT partition too small (%d sectors)", partitionSectors)
		}
		clusterCount = (partitionSectors - heapOffsetSeq) / uint64(spc)
		newFat := (clusterCount + 2) * 4
		newFat = (newFat + 511) / 512
		if newFat == fatSectors {
			break
		}
		fatSectors = newFat
	}
	bitmapBytes := (int64(clusterCount) + 7) / 8
	bitmapClusters := uint32(ceilDivInt64(bitmapBytes, int64(cs)))
	bitmapClusters = max(bitmapClusters, 1)
	usedClusters := uint64(bitmapClusters) + uint64(plan.upcaseClusters) + uint64(plan.contentClusters)
	if usedClusters > clusterCount {
		return fmt.Errorf("exFAT contents need %d clusters but partition has %d", usedClusters, clusterCount)
	}
	heapOffset := partitionOffset + int64(heapOffsetSeq*512)
	clusterOff := func(c uint32) int64 {
		return heapOffset + int64(c-2)*int64(cs)
	}

	// Assign clusters: bitmap, upcase, then allocOrder (root first).
	next := uint32(2)
	bitmapStart := next
	next += bitmapClusters
	upcaseStart := next
	next += plan.upcaseClusters
	for _, n := range plan.allocOrder {
		info := plan.info[n]
		if info.clusterCount > 0 {
			info.startCluster = next
			next += info.clusterCount
		} else {
			info.startCluster = 0xFFFFFFFF
		}
	}
	rootStart := plan.info[plan.root].startCluster

	percentInUse := byte(0xFF)
	if clusterCount > 0 {
		pct := min(usedClusters*100/clusterCount, 100)
		percentInUse = byte(pct)
	}

	// --- boot region (12 sectors main + 12 backup) ---
	boot := make([]byte, 12*512)
	bs := boot[0:512]
	bs[0], bs[1], bs[2] = 0xEB, 0x76, 0x90
	copy(bs[3:11], "EXFAT   ")
	put64le(bs, 64, uint64(partitionOffset/512))
	put64le(bs, 72, partitionSectors)
	put32le(bs, 80, 24) // FAT offset (sectors)
	put32le(bs, 84, uint32(fatSectors))
	put32le(bs, 88, uint32(heapOffsetSeq))
	put32le(bs, 92, uint32(clusterCount))
	put32le(bs, 96, rootStart)
	put32le(bs, 100, opts.VolumeID)
	put16le(bs, 104, 0x0100)
	put16le(bs, 106, 0) // volume flags
	// bytes-per-sector shift 9, sectors-per-cluster shift from spc
	putByteShift := func(v uint32) byte {
		s := byte(0)
		for (uint32(1) << s) < v {
			s++
		}
		return s
	}
	bs[108] = 9
	bs[109] = putByteShift(spc)
	bs[110] = 1 // number of FATs
	bs[111] = 0x80
	bs[112] = percentInUse
	bs[510], bs[511] = 0x55, 0xAA
	for s := 1; s <= 8; s++ {
		boot[s*512+510], boot[s*512+511] = 0x55, 0xAA
	}
	// Boot checksum over sectors 0..10, skipping bytes 106,107,112 of sector 0.
	var bootCS uint32
	for s := range 11 {
		for i := range 512 {
			if s == 0 && (i == 106 || i == 107 || i == 112) {
				continue
			}
			bootCS = (bootCS>>1 | bootCS<<31) + uint32(boot[s*512+i])
		}
	}
	for i := range 128 {
		put32le(boot, 11*512+i*4, bootCS)
	}
	if err := writeAllAt(w, partitionOffset, boot); err != nil {
		return fmt.Errorf("writing exFAT boot sector: %w", err)
	}
	if err := writeAllAt(w, partitionOffset+12*512, boot); err != nil {
		return fmt.Errorf("writing exFAT backup boot sector: %w", err)
	}

	// --- FAT (chains for bitmap/upcase/root only) ---
	fat := make([]uint32, clusterCount+2)
	fat[0] = 0xFFFFFFF8
	fat[1] = 0xFFFFFFFF
	setChain := func(start, count uint32) {
		for i := range count {
			c := start + i
			if i+1 < count {
				fat[c] = c + 1
			} else {
				fat[c] = 0xFFFFFFFF
			}
		}
	}
	setChain(bitmapStart, bitmapClusters)
	setChain(upcaseStart, plan.upcaseClusters)
	setChain(rootStart, plan.info[plan.root].clusterCount)
	fatBytes := make([]byte, fatSectors*512)
	for i, v := range fat {
		if i*4+4 <= len(fatBytes) {
			put32le(fatBytes, i*4, v)
		}
	}
	if err := writeAllAt(w, partitionOffset+24*512, fatBytes); err != nil {
		return fmt.Errorf("writing exFAT FAT: %w", err)
	}

	// --- allocation bitmap ---
	bitmap := make([]byte, bitmapBytes)
	markUsed := func(start, count uint32) {
		for c := start; c < start+count; c++ {
			bit := c - 2
			bitmap[bit/8] |= 1 << (bit % 8)
		}
	}
	markUsed(bitmapStart, bitmapClusters)
	markUsed(upcaseStart, plan.upcaseClusters)
	for _, n := range plan.allocOrder {
		info := plan.info[n]
		if info.clusterCount > 0 {
			markUsed(info.startCluster, info.clusterCount)
		}
	}
	if err := writeAllAt(w, clusterOff(bitmapStart), bitmap); err != nil {
		return fmt.Errorf("writing exFAT bitmap: %w", err)
	}
	// Zero the remainder of the bitmap clusters.
	if rem := int64(bitmapClusters)*int64(cs) - bitmapBytes; rem > 0 {
		if err := zeroFillAt(w, clusterOff(bitmapStart)+bitmapBytes, rem, nil); err != nil {
			return err
		}
	}

	// --- upcase table ---
	if err := writeAllAt(w, clusterOff(upcaseStart), plan.upcase); err != nil {
		return fmt.Errorf("writing exFAT upcase table: %w", err)
	}
	if rem := int64(plan.upcaseClusters)*int64(cs) - int64(len(plan.upcase)); rem > 0 {
		if err := zeroFillAt(w, clusterOff(upcaseStart)+int64(len(plan.upcase)), rem, nil); err != nil {
			return err
		}
	}

	// --- file data ---
	_, fileNodes := collectPlanNodes(plan.root)
	for _, node := range fileNodes {
		if node.size == 0 {
			continue
		}
		info := plan.info[node]
		if node.file == nil || node.file.Open == nil {
			return fmt.Errorf("%s: no reader for file data", node.path)
		}
		rc, err := node.file.Open()
		if err != nil {
			return fmt.Errorf("%s: %w", node.path, err)
		}
		dst := &writerAtOffset{w: w, off: clusterOff(info.startCluster)}
		buf := make([]byte, 1<<18)
		var copied int64
		for {
			nr, er := rc.Read(buf)
			if nr > 0 {
				nw, ew := dst.Write(buf[:nr])
				copied += int64(nw)
				if progress != nil {
					if perr := progress(int64(nw)); perr != nil {
						rc.Close()
						return perr
					}
				}
				if ew != nil {
					rc.Close()
					return fmt.Errorf("%s: writing data: %w", node.path, ew)
				}
			}
			if er == io.EOF {
				break
			}
			if er != nil {
				rc.Close()
				return fmt.Errorf("%s: reading source: %w", node.path, er)
			}
		}
		rc.Close()
		if copied != node.size {
			return fmt.Errorf("%s: source changed size during write (%d of %d bytes)", node.path, copied, node.size)
		}
	}

	// --- directories ---
	for _, n := range plan.allocOrder {
		if !n.isDir {
			continue
		}
		data, err := plan.buildEXFATDir(n, opts.Label, bitmapStart, uint64(bitmapBytes), upcaseStart)
		if err != nil {
			return err
		}
		info := plan.info[n]
		padded := make([]byte, int64(info.clusterCount)*int64(cs))
		copy(padded, data)
		if err := writeAllAt(w, clusterOff(info.startCluster), padded); err != nil {
			return fmt.Errorf("writing exFAT directory %q: %w", n.path, err)
		}
	}
	return nil
}

func (plan *exfatPlan) buildEXFATDir(dir *planNode, label string, bitmapStart uint32, bitmapBytes uint64, upcaseStart uint32) ([]byte, error) {
	var tmp []byte
	put := func(e [32]byte) { tmp = append(tmp, e[:]...) }
	isRoot := dir == plan.root
	if isRoot {
		lbl := sanitizeLabel(label, 11)
		if lbl != "" {
			var e [32]byte
			e[0] = 0x83
			units := utf16.Encode([]rune(lbl))
			e[1] = byte(len(units))
			for i, u := range units {
				if i < 11 {
					put16le(e[:], 2+i*2, u)
				}
			}
			put(e)
		}
		var b [32]byte
		b[0] = 0x81
		b[1] = 0x00 // first FAT active
		put32le(b[:], 20, bitmapStart)
		put64le(b[:], 24, bitmapBytes)
		put(b)
		var u [32]byte
		u[0] = 0x82
		put32le(u[:], 4, plan.upcaseChecksum)
		put32le(u[:], 20, upcaseStart)
		put64le(u[:], 24, uint64(len(plan.upcase)))
		put(u)
	}
	for _, child := range dir.children {
		set, err := plan.buildEXFATEntrySet(child)
		if err != nil {
			return nil, err
		}
		tmp = append(tmp, set...)
	}
	return tmp, nil
}

func (plan *exfatPlan) buildEXFATEntrySet(child *planNode) ([]byte, error) {
	info := plan.info[child]
	units := utf16.Encode([]rune(child.name))
	if len(units) == 0 || len(units) > 255 {
		return nil, fmt.Errorf("%s: file name length %d out of range", child.path, len(units))
	}
	nameChunks := (len(units) + 14) / 15
	numEntries := 2 + nameChunks
	set := make([]byte, numEntries*32)

	// Primary file entry.
	e := set[0:32]
	e[0] = 0x85
	e[1] = byte(numEntries - 1)
	attr := uint16(0x20)
	if child.isDir {
		attr = 0x10
	}
	put16le(e, 4, attr)
	dt, tm := dosDateTime(child.modTime)
	cs10 := exfatTimeCS(child.modTime)
	put16le(e, 8, tm)
	put16le(e, 10, dt)
	put16le(e, 12, tm)
	put16le(e, 14, dt)
	put16le(e, 16, tm)
	put16le(e, 18, dt)
	e[20] = cs10
	e[21] = cs10
	e[22] = 0x80 // TZ valid, offset 0 (UTC)
	e[23] = 0x80
	e[24] = 0x80

	// Stream extension entry.
	var size uint64
	if child.isDir {
		size = uint64(info.clusterCount) * uint64(plan.clusterSize)
	} else {
		size = uint64(child.size)
	}
	startClu := info.startCluster
	if !child.isDir && child.size == 0 {
		startClu = 0 // no clusters allocated for a zero-length file
	}
	s := set[32:64]
	s[0] = 0xC0
	s[1] = 0x03 // allocation possible + NoFatChain (contiguous)
	if !child.isDir && child.size == 0 {
		s[1] = 0x01 // kernel convention for zero-length files: no chain, cluster 0 (set below)
	}
	s[3] = byte(len(units))
	put16le(s, 4, exfatNameHash(child.name))
	put64le(s, 8, size)
	put32le(s, 20, startClu)
	put64le(s, 24, size)

	// Name entries.
	for chunk := range nameChunks {
		ne := set[(2+chunk)*32 : (3+chunk)*32]
		ne[0] = 0xC1
		if chunk == nameChunks-1 {
			ne[1] = 0x01 // last name entry
		}
		for j := range 15 {
			p := chunk*15 + j
			if p < len(units) {
				put16le(ne, 2+j*2, units[p])
			}
		}
	}
	// Entry-set checksum over the whole set, skipping bytes 2..3 of entry 0.
	csum := exfatChecksum16(set, true)
	put16le(set, 2, csum)
	return set, nil
}
