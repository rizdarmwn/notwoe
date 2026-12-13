package notwoe

// FAT32 reader used for post-write verification and tests.

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

type fat32Reader struct {
	ra            io.ReaderAt
	partitionOff  int64
	clusterBytes  int64
	dataStart     int64 // absolute byte offset of cluster 2
	fatStart      int64
	totalClusters uint32
	rootCluster   uint32
	fat           []uint32
	label         string
}

func openFAT32(r io.ReaderAt, partitionOff int64) (*fat32Reader, error) {
	bs := make([]byte, 512)
	if _, err := r.ReadAt(bs, partitionOff); err != nil {
		return nil, fmt.Errorf("reading FAT32 boot sector: %w", err)
	}
	if bs[510] != 0x55 || bs[511] != 0xAA {
		return nil, fmt.Errorf("FAT32 boot sector signature missing at offset %d", partitionOff)
	}
	bps := uint32(u16le(bs, 11))
	if bps == 0 {
		bps = 512
	}
	spc := uint32(bs[13])
	if spc == 0 {
		return nil, fmt.Errorf("FAT32 sectors-per-cluster is zero")
	}
	reserved := uint64(u16le(bs, 14))
	numFATs := uint64(bs[16])
	if numFATs == 0 {
		numFATs = 1
	}
	fatSz := uint64(u32le(bs, 36))
	if fatSz == 0 {
		fatSz = uint64(u16le(bs, 22))
	}
	totalSec := uint64(u32le(bs, 32))
	if totalSec == 0 {
		totalSec = uint64(u16le(bs, 19))
	}
	rootCluster := u32le(bs, 44)
	if rootCluster < 2 {
		return nil, fmt.Errorf("invalid FAT32 root cluster %d", rootCluster)
	}
	dataSectors := uint64(0)
	if totalSec > reserved+numFATs*fatSz {
		dataSectors = totalSec - reserved - numFATs*fatSz
	}
	clusters := uint32(dataSectors / uint64(spc))
	fr := &fat32Reader{
		ra:            r,
		partitionOff:  partitionOff,
		clusterBytes:  int64(bps) * int64(spc),
		fatStart:      partitionOff + int64(reserved*uint64(bps)),
		dataStart:     partitionOff + int64((reserved+numFATs*fatSz)*uint64(bps)),
		totalClusters: clusters,
		rootCluster:   rootCluster,
		label:         trimField(string(bs[71:82])),
	}
	// Load first FAT.
	fatBytes := make([]byte, (uint64(clusters)+2)*4)
	if _, err := r.ReadAt(fatBytes, fr.fatStart); err != nil {
		return nil, fmt.Errorf("reading FAT32 FAT: %w", err)
	}
	fr.fat = make([]uint32, clusters+2)
	for i := range fr.fat {
		fr.fat[i] = u32le(fatBytes, i*4) & 0x0FFFFFFF
	}
	return fr, nil
}

func (fr *fat32Reader) clusterOffset(c uint32) int64 {
	return fr.dataStart + int64(c-2)*fr.clusterBytes
}

func (fr *fat32Reader) chain(c uint32) []uint32 {
	var out []uint32
	seen := map[uint32]bool{}
	for c >= 2 && c < 0x0FFFFFF8 && int(c) < len(fr.fat) {
		if seen[c] {
			break
		}
		seen[c] = true
		out = append(out, c)
		c = fr.fat[c]
	}
	return out
}

func (fr *fat32Reader) readChain(c uint32, size int64) ([]byte, error) {
	chain := fr.chain(c)
	need := size
	if need < 0 {
		need = int64(len(chain)) * fr.clusterBytes
	}
	buf := make([]byte, 0, need)
	for _, cc := range chain {
		if int64(len(buf)) >= need {
			break
		}
		chunk := make([]byte, fr.clusterBytes)
		if _, err := fr.ra.ReadAt(chunk, fr.clusterOffset(cc)); err != nil {
			return nil, err
		}
		buf = append(buf, chunk...)
	}
	if int64(len(buf)) > need {
		buf = buf[:need]
	}
	return buf, nil
}

type fsEntry struct {
	Path     string
	Size     int64
	IsDir    bool
	ModTime  time.Time
	startClu uint32
	// exFAT stream flags (0x03 = contiguous/NoFatChain) when applicable.
	contiguous bool
}

func decodeSFN(name [11]byte, ntRes byte) string {
	base := strings.TrimRight(string(name[0:8]), " ")
	ext := strings.TrimRight(string(name[8:11]), " ")
	if ntRes&0x08 != 0 {
		base = strings.ToLower(base)
	}
	if ntRes&0x10 != 0 {
		ext = strings.ToLower(ext)
	}
	if ext != "" {
		return base + "." + ext
	}
	if base == "" {
		return ""
	}
	return base
}

// ListFiles walks the volume and returns all files/dirs (excluding root).
func (fr *fat32Reader) ListFiles() ([]fsEntry, error) {
	var out []fsEntry
	visited := map[uint32]bool{}
	var walk func(cluster uint32, prefix string, depth int) error
	walk = func(cluster uint32, prefix string, depth int) error {
		if depth > 32 {
			return fmt.Errorf("FAT32 directory nesting too deep")
		}
		if visited[cluster] {
			return fmt.Errorf("FAT32 directory cycle at cluster %d", cluster)
		}
		visited[cluster] = true
		defer delete(visited, cluster)
		data, err := fr.readChain(cluster, -1)
		if err != nil {
			return err
		}
		var lfnParts = map[int][]uint16{}
		lfnMax := 0
		resetLFN := func() { lfnParts = map[int][]uint16{}; lfnMax = 0 }
		for off := 0; off+32 <= len(data); off += 32 {
			e := data[off : off+32]
			if e[0] == 0x00 {
				break
			}
			if e[0] == 0xE5 {
				resetLFN()
				continue
			}
			attr := e[11]
			if attr == 0x0F {
				seq := int(e[0] & 0x1F)
				units := make([]uint16, 0, 13)
				for _, seg := range []struct {
					off int
					n   int
				}{{1, 5}, {14, 6}, {28, 2}} {
					for j := 0; j < seg.n; j++ {
						units = append(units, u16le(e, seg.off+j*2))
					}
				}
				lfnParts[seq] = units
				if seq > lfnMax {
					lfnMax = seq
				}
				continue
			}
			var sfn [11]byte
			copy(sfn[:], e[0:11])
			name := decodeSFN(sfn, e[12])
			if lfnMax > 0 {
				var units []uint16
				for s := 1; s <= lfnMax; s++ {
					units = append(units, lfnParts[s]...)
				}
				end := 0
				for end < len(units) && units[end] != 0 && units[end] != 0xFFFF {
					end++
				}
				if end > 0 {
					name = string(utf16.Decode(units[:end]))
				}
				resetLFN()
			}
			if attr&0x08 != 0 { // volume label
				continue
			}
			if name == "." || name == ".." {
				continue
			}
			startClu := uint32(u16le(e, 26)) | uint32(u16le(e, 20))<<16
			isDir := attr&0x10 != 0
			size := int64(u32le(e, 28))
			p := name
			if prefix != "" {
				p = prefix + "/" + name
			}
			mt := dosToTime(u16le(e, 24), u16le(e, 22))
			out = append(out, fsEntry{Path: p, Size: size, IsDir: isDir, ModTime: mt, startClu: startClu})
			if isDir && startClu >= 2 {
				if err := walk(startClu, p, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(fr.rootCluster, "", 0); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Path) < strings.ToLower(out[j].Path) })
	return out, nil
}

// Open returns a sequential reader for a file entry.
func (fr *fat32Reader) Open(entry fsEntry) (io.ReadCloser, error) {
	if entry.IsDir {
		return nil, fmt.Errorf("%s is a directory", entry.Path)
	}
	r := &fatChainReader{fr: fr, chain: fr.chain(entry.startClu), size: entry.Size}
	return r, nil
}

type fatChainReader struct {
	fr    *fat32Reader
	chain []uint32
	size  int64
	pos   int64
	idx   int
	inOff int64
}

func (r *fatChainReader) Read(p []byte) (int, error) {
	if r.pos >= r.size {
		return 0, io.EOF
	}
	if r.idx >= len(r.chain) && r.size > 0 && r.pos < r.size {
		// Chain shorter than size: pad zeros.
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
	if r.idx >= len(r.chain) {
		return 0, io.EOF
	}
	avail := r.fr.clusterBytes - r.inOff
	if int64(len(p)) > avail {
		p = p[:avail]
	}
	if rem := r.size - r.pos; int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := r.fr.ra.ReadAt(p, r.fr.clusterOffset(r.chain[r.idx])+r.inOff)
	r.pos += int64(n)
	r.inOff += int64(n)
	if r.inOff >= r.fr.clusterBytes {
		r.idx++
		r.inOff = 0
	}
	return n, err
}

func (r *fatChainReader) Close() error { return nil }
