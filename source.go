package notwoe

import (
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

// SourceFile is one file or directory inside an image. ref is backend data
// (extents) understood by the owning backend.
type SourceFile struct {
	Path    string // slash-separated, no leading slash, e.g. "sources/install.wim"
	Size    int64
	IsDir   bool
	ModTime time.Time
	ref     any
}

type ElToritoEntry struct {
	PlatformID  byte
	Bootable    bool
	MediaType   byte
	SystemType  byte
	LoadSegment uint16
	SectorCount uint16
	LoadLBA     uint32 // in 2048-byte sectors (no-emulation) or 512-byte virtual sectors
	IsDefault   bool
}

type ElToritoInfo struct {
	CatalogLBA uint32
	Entries    []ElToritoEntry
}

type WindowsInfo struct {
	IsWindows       bool
	InstallImage    string
	InstallImageSz  int64
	HasUEFIBoot     bool
	UEFIBootFile    string
	HasBootWim      bool
	BootWimFile     string
	HasLegacyBoot   bool // bootmgr / bootmgr.efi present
	LegacyBootFiles []string
}

type IsoInfo struct {
	ImagePath    string        `json:"image_path"`
	ImageSize    int64         `json:"image_size_bytes"`
	VolumeID     string        `json:"volume_id,omitempty"`
	SystemID     string        `json:"system_id,omitempty"`
	Publisher    string        `json:"publisher,omitempty"`
	Format       string        `json:"format"`
	HasUDF       bool          `json:"has_udf"`
	HasJoliet    bool          `json:"has_joliet"`
	HasRockRidge bool          `json:"has_rock_ridge"`
	UsedUDF      bool          `json:"used_udf_for_files"`
	ElTorito     *ElToritoInfo `json:"el_torito,omitempty"`
	Windows      WindowsInfo   `json:"windows"`
	FileCount    int           `json:"file_count"`
	DirCount     int           `json:"dir_count"`
}

type imageBackend interface {
	listFiles() ([]SourceFile, error)
	openFile(f SourceFile) (io.ReadCloser, error)
	openReaderAt(f SourceFile) (io.ReaderAt, error)
	close() error
}

// source wraps the chosen backend (UDF preferred, ISO9660/Joliet fallback).
type Source struct {
	f       *os.File
	backend imageBackend
	info    IsoInfo
	files   []SourceFile
	byLower map[string]int // lower path -> index in files
}

func (s *Source) Files() []SourceFile { return s.files }

// Info returns the parsed image metadata (format, volume, El Torito,
// Windows detection, file counts).
func (s *Source) Info() IsoInfo { return s.info }

func (s *Source) Open(f SourceFile) (io.ReadCloser, error) {
	return s.backend.openFile(f)
}

// OpenReaderAt returns random access to a file's contents.
func (s *Source) OpenReaderAt(f SourceFile) (io.ReaderAt, error) {
	return s.backend.openReaderAt(f)
}

func (s *Source) Close() error {
	var err error
	if s.backend != nil {
		err = s.backend.close()
	}
	if s.f != nil {
		if cerr := s.f.Close(); err == nil {
			err = cerr
		}
	}
	return err
}

// FindFile looks up a file by slash path, case-insensitively.
func (s *Source) FindFile(p string) (SourceFile, bool) {
	idx, ok := s.byLower[strings.ToLower(normalizeSlashPath(p))]
	if !ok {
		return SourceFile{}, false
	}
	return s.files[idx], true
}

func normalizeSlashPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.Trim(p, "/")
	if p == "" {
		return ""
	}
	clean := path.Clean("/" + p)
	return strings.TrimPrefix(clean, "/")
}

// preferISOOverUDF reports whether the ISO9660 listing should be chosen
// over the UDF listing. UDF normally wins (exact filenames), but a partial
// UDF walk that misses the Windows install image must not hide a complete
// ISO/Joliet listing that detects Windows media.
func preferISOOverUDF(udfFiles, isoFiles []SourceFile) bool {
	if len(udfFiles) == 0 {
		return true
	}
	return detectWindows(isoFiles).IsWindows && !detectWindows(udfFiles).IsWindows
}

// OpenSource opens an ISO/UDF image file and chooses the best backend.
// Both listings are computed when both backends parse; UDF exact filenames
// win unless the ISO/Joliet listing detects Windows media that the UDF
// listing missed (see preferISOOverUDF).
func OpenSource(imagePath string) (*Source, error) {
	f, err := os.Open(imagePath)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	info := IsoInfo{ImagePath: imagePath, ImageSize: st.Size()}

	var iso *isoBackend
	isoInfoParsed, isoErr := tryISO(f)
	if isoErr == nil {
		iso = isoInfoParsed
		info = mergeISOInfo(info, iso.info)
	}
	if iso != nil && iso.info.ElTorito != nil {
		info.ElTorito = iso.info.ElTorito
	}

	udfb, udfErr := tryUDF(f)
	var udfFiles []SourceFile
	udfOK := false
	if udfErr == nil && udfb != nil {
		info.HasUDF = true
		if files, err := udfb.listFiles(); err == nil && len(files) > 0 {
			udfFiles, udfOK = files, true
		}
	}

	var isoFiles []SourceFile
	isoOK := false
	if iso != nil {
		files, err := iso.listFiles()
		if err != nil {
			if !udfOK {
				f.Close()
				return nil, err
			}
		} else {
			isoFiles, isoOK = files, true
		}
	}

	if udfOK && !(isoOK && preferISOOverUDF(udfFiles, isoFiles)) {
		info.UsedUDF = true
		if info.VolumeID == "" {
			info.VolumeID = udfb.info.VolumeID
		}
		if iso != nil {
			info.Format = "UDF + ISO9660 bridge (files read via UDF)"
		} else {
			info.Format = "UDF"
		}
		// The ISO backend shares f and is not closed separately; the
		// returned source owns the file.
		return finishSource(f, udfb, info, udfFiles), nil
	}

	if iso == nil {
		f.Close()
		if udfErr != nil && isoErr != nil {
			return nil, fmt.Errorf("cannot read %s as ISO9660/UDF image: %v (udf: %v)", imagePath, isoErr, udfErr)
		}
		return nil, fmt.Errorf("cannot read %s as ISO9660/UDF image", imagePath)
	}
	files := isoFiles
	if files == nil {
		files = []SourceFile{}
	}
	if !info.HasUDF && udfb != nil {
		info.HasUDF = true
	}
	// Format string if UDF existed but ISO files are used.
	if info.HasUDF {
		info.Format = "UDF + ISO9660 bridge (files read via ISO9660/Joliet)"
	} else if info.HasJoliet {
		info.Format = "ISO9660 (Joliet)"
	} else if info.HasRockRidge {
		info.Format = "ISO9660 (Rock Ridge)"
	} else {
		info.Format = "ISO9660"
	}
	return finishSource(f, iso, info, files), nil
}

func mergeISOInfo(dst IsoInfo, src IsoInfo) IsoInfo {
	dst.VolumeID = src.VolumeID
	dst.SystemID = src.SystemID
	dst.Publisher = src.Publisher
	dst.HasJoliet = src.HasJoliet
	dst.HasRockRidge = src.HasRockRidge
	dst.ElTorito = src.ElTorito
	return dst
}

func finishSource(f *os.File, b imageBackend, info IsoInfo, files []SourceFile) *Source {
	sort.SliceStable(files, func(i, j int) bool {
		return strings.ToLower(files[i].Path) < strings.ToLower(files[j].Path)
	})
	byLower := make(map[string]int, len(files))
	for i, sf := range files {
		key := strings.ToLower(sf.Path)
		if _, dup := byLower[key]; !dup {
			byLower[key] = i
		}
	}
	info.Windows = detectWindows(files)
	for _, sf := range files {
		if sf.IsDir {
			info.DirCount++
		} else {
			info.FileCount++
		}
	}
	return &Source{f: f, backend: b, info: info, files: files, byLower: byLower}
}

// detectWindows inspects a file list for a Windows installation image.
func detectWindows(files []SourceFile) WindowsInfo {
	var w WindowsInfo
	lower := make(map[string]SourceFile, len(files))
	for _, sf := range files {
		lower[strings.ToLower(sf.Path)] = sf
	}
	// UEFI boot file (any arch).
	for _, cand := range []string{
		"efi/boot/bootx64.efi", "efi/boot/bootarm64.efi", "efi/boot/bootx86.efi", "efi/boot/bootaa64.efi",
	} {
		if sf, ok := lower[cand]; ok && !sf.IsDir {
			w.HasUEFIBoot = true
			w.UEFIBootFile = sf.Path
			break
		}
	}
	if sf, ok := lower["sources/boot.wim"]; ok && !sf.IsDir {
		w.HasBootWim = true
		w.BootWimFile = sf.Path
	}
	for _, cand := range []string{"bootmgr.efi", "bootmgr"} {
		if _, ok := lower[cand]; ok {
			w.HasLegacyBoot = true
			w.LegacyBootFiles = append(w.LegacyBootFiles, cand)
		}
	}
	// Install image: prefer sources/install.*, else any install.* at shallow depth.
	best := ""
	bestScore := -1
	for _, sf := range files {
		if sf.IsDir {
			continue
		}
		base := strings.ToLower(path.Base(sf.Path))
		if base != "install.wim" && base != "install.esd" && base != "install.swm" {
			continue
		}
		score := 0
		lp := strings.ToLower(sf.Path)
		if strings.HasPrefix(lp, "sources/") {
			score = 10
		}
		score -= strings.Count(lp, "/")
		if score > bestScore {
			bestScore = score
			best = sf.Path
		}
	}
	if best != "" {
		w.InstallImage = best
		if sf, ok := lower[strings.ToLower(best)]; ok {
			w.InstallImageSz = sf.Size
		}
	}
	w.IsWindows = w.InstallImage != "" && (w.HasUEFIBoot || w.HasBootWim)
	return w
}

// espFilesForWindows selects the files that belong on the FAT32 ESP in
// Windows mode (standard partitioned layout): the whole EFI tree, boot tree, boot manager,
// and sources/boot.wim (+ boot.sdi). Parent directories are included.
func espFilesForWindows(files []SourceFile) []SourceFile {
	want := make(map[string]bool) // lower paths of dirs needed
	var out []SourceFile
	addParents := func(p string) {
		dir := path.Dir(p)
		for dir != "." && dir != "/" && dir != "" {
			want[strings.ToLower(dir)] = true
			dir = path.Dir(dir)
		}
	}
	for _, sf := range files {
		lp := strings.ToLower(sf.Path)
		keep := false
		switch {
		case lp == "bootmgr" || lp == "bootmgr.efi":
			keep = true
		case strings.HasPrefix(lp, "efi/"):
			keep = true
		case strings.HasPrefix(lp, "boot/"):
			keep = true
		case lp == "sources/boot.wim" || lp == "sources/boot.sdi":
			keep = true
		}
		if keep {
			out = append(out, sf)
			addParents(sf.Path)
		}
	}
	// Ensure every kept file's directories are present even if the source
	// listing omitted explicit dir entries.
	have := make(map[string]bool, len(out))
	for _, sf := range out {
		have[strings.ToLower(sf.Path)] = true
	}
	for d := range want {
		if have[d] {
			continue
		}
		// synthesize dir entry
		for _, sf := range files {
			if strings.ToLower(sf.Path) == d {
				out = append(out, sf)
				have[d] = true
				break
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Path) < strings.ToLower(out[j].Path)
	})
	return out
}
