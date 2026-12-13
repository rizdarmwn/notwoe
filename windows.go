package notwoe

// Windows mode layouts:
//
//   - Standard (default): a FAT32 ESP with the boot files extracted from
//     the ISO (efi/, boot/, bootmgr*, sources/boot.wim), plus a data
//     partition (exFAT by default, FAT32 optionally) holding the full ISO
//     contents with install.wim/install.esd intact.
//   - Single-FAT32: one FAT32 partition (the ESP) holding everything,
//     with an oversized install.wim split into install.swm parts (see
//     wim.go) so no file exceeds FAT32's 4 GiB-1 limit.
//
// The partition table is written last. BootMode "uefi" (default) targets
// UEFI firmware; "legacy" (MBR only) additionally installs the original
// MBR/VBR boot code in bootcode.go so SeaBIOS-era firmware can chainload
// bootmgr from the FAT32 volume.

import (
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"
)

type WindowsOptions struct {
	Layout         string // "standard" (default) or "single-fat32"
	BootMode       string // "uefi" (default) or "legacy" (BIOS; requires MBR)
	PartitionStyle string // "gpt" (default) or "mbr"
	// DataFormat is the standard layout's data-partition format: "exfat"
	// (default) or "fat32". The single-FAT32 layout is always FAT32.
	DataFormat      string
	ESPClusterSize  int64 // ESP FAT32 cluster size in bytes; 0 = auto
	DataClusterSize int64 // data-partition cluster size in bytes; 0 = auto
	// SplitPartSize caps each generated install.swm part in the
	// single-FAT32 layout; 0 = FAT32's 4 GiB-1 file-size limit.
	SplitPartSize int64
	Label         string
	ESPSize       int64 // bytes; 0 = auto (min 256 MiB); standard layout only
	Force         bool  // allow images that do not look like Windows install media
	Verify        bool
	// CheckIntegrity runs the destructive bad-block/flash-integrity check
	// (see integrity.go) over the whole device before writing.
	CheckIntegrity  bool
	IntegrityPasses int // 0 = 1 pass, max 8
	Progress        *ProgressReporter
	VolumeID        uint32
	DiskGUID        GUID
}

type WindowsResult struct {
	Layout         string
	BootMode       string
	PartitionStyle string
	DataFormat     string // "exfat" or "fat32" (ESP is always FAT32)
	Partitions     []PartitionSpec
	ESPBytes       int64
	DataBytes      int64
	InstallImage   string
	InstallSHA256  string
	// InstallSplitParts is how many install.swm parts the install image
	// was split into (0 when written intact).
	InstallSplitParts int
	Verified          bool
	Label             string
	// IntegrityChecked reports that the pre-write flash integrity check ran
	// (and passed, since a failure aborts the write).
	IntegrityChecked bool
	IntegrityPasses  int
	IntegrityBytes   int64
}

func randomGUID() GUID {
	var g GUID
	if _, err := cryptorand.Read(g[:]); err != nil {
		panic(fmt.Errorf("crypto/rand: %w", err))
	}
	g[6] = (g[6] & 0x0F) | 0x40
	g[8] = (g[8] & 0x3F) | 0x80
	return g
}

func RandomVolumeID() uint32 {
	var b [4]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		panic(fmt.Errorf("crypto/rand: %w", err))
	}
	return binary.LittleEndian.Uint32(b[:])
}

type fileTracker struct {
	h io.Writer // hash.Hash, set when Open is called
}

// planInput is one file (or directory) to write, with its own opener. The
// single-FAT32 layout uses it for generated split-WIM parts, which are not
// SourceFiles in the image.
type planInput struct {
	Path    string
	Size    int64
	IsDir   bool
	ModTime time.Time
	Open    func() (io.ReadCloser, error)
}

// trackedPlanInputs wraps plan inputs so every opened file's SHA-256 is
// captured for read-back verification. With track=false the openers
// pass through unhashed: callers that do not verify (verification off,
// layout planning) must not pay a full extra hash pass over every
// written byte for a fingerprint nobody will compare.
func trackedPlanInputs(inputs []planInput, track bool) ([]planFile, map[string]*fileTracker) {
	trackers := map[string]*fileTracker{}
	out := make([]planFile, 0, len(inputs))
	for _, in := range inputs {
		pf := planFile{Path: in.Path, Size: in.Size, IsDir: in.IsDir, ModTime: in.ModTime}
		if !in.IsDir {
			open := in.Open
			if track {
				tr := &fileTracker{}
				trackers[strings.ToLower(in.Path)] = tr
				pf.Open = func() (io.ReadCloser, error) {
					if open == nil {
						return nil, fmt.Errorf("%s: no reader for file data", in.Path)
					}
					rc, err := open()
					if err != nil {
						return nil, err
					}
					h := sha256.New()
					tr.h = h
					return &teeReadCloser{r: io.TeeReader(rc, h), c: rc}, nil
				}
			} else {
				pf.Open = func() (io.ReadCloser, error) {
					if open == nil {
						return nil, fmt.Errorf("%s: no reader for file data", in.Path)
					}
					return open()
				}
			}
		}
		out = append(out, pf)
	}
	return out, trackers
}

func sourcePlanInputs(src *Source, files []SourceFile) []planInput {
	inputs := make([]planInput, 0, len(files))
	for _, sf := range files {
		in := planInput{Path: sf.Path, Size: sf.Size, IsDir: sf.IsDir, ModTime: sf.ModTime}
		if !sf.IsDir {
			captured := sf
			in.Open = func() (io.ReadCloser, error) { return src.Open(captured) }
		}
		inputs = append(inputs, in)
	}
	return inputs
}

func trackedPlanFiles(src *Source, files []SourceFile, track bool) ([]planFile, map[string]*fileTracker) {
	return trackedPlanInputs(sourcePlanInputs(src, files), track)
}

// installPlanInfo describes how the install image will be written.
type installPlanInfo struct {
	image string // path as written (first split part when split)
	split bool
	parts int // number of split parts; 0 when intact or unknown
}

// buildWindowsDataPlanInputs returns the files for the data side of the
// layout. In the single-FAT32 layout an oversized install.wim is replaced
// by generated split parts; an existing install.swm set is kept as-is.
func buildWindowsDataPlanInputs(src *Source, layout string, splitMax int64) ([]planInput, installPlanInfo, error) {
	info := installPlanInfo{image: src.info.Windows.InstallImage}
	if layout != "single-fat32" {
		return sourcePlanInputs(src, src.Files()), info, nil
	}
	inst := src.info.Windows.InstallImage
	if inst == "" {
		return sourcePlanInputs(src, src.Files()), info, nil
	}
	sf, ok := src.FindFile(inst)
	if !ok {
		return nil, info, fmt.Errorf("install image %q not found in image (internal)", inst)
	}
	lower := strings.ToLower(sf.Path)
	if strings.HasSuffix(lower, ".swm") {
		// Already split: keep the whole set, verifying each part fits FAT32.
		count := 0
		for _, f := range src.Files() {
			if isWIMSplitPartOf(f.Path, sf.Path) {
				count++
				if f.Size > fat32MaxFileSize {
					return nil, info, fmt.Errorf("split WIM part %s is %s, over FAT32's %s file limit; the single-FAT32 layout cannot store it (use the standard exFAT layout)", f.Path, FormatBytes(f.Size), FormatBytes(fat32MaxFileSize))
				}
			}
		}
		info.split = count > 1
		info.parts = count
		return sourcePlanInputs(src, src.Files()), info, nil
	}
	if sf.Size <= splitMax {
		info.parts = 1
		return sourcePlanInputs(src, src.Files()), info, nil
	}
	if !strings.HasSuffix(lower, ".wim") && !strings.HasSuffix(lower, ".esd") {
		return nil, info, fmt.Errorf("install image %s (%s) exceeds FAT32's file limit and is not a .wim/.esd file that can be split", sf.Path, FormatBytes(sf.Size))
	}
	ra, err := src.OpenReaderAt(sf)
	if err != nil {
		return nil, info, fmt.Errorf("opening %s for splitting: %w", sf.Path, err)
	}
	parts, err := splitWIM(ra, sf.Size, splitMax)
	if err != nil {
		return nil, info, fmt.Errorf("splitting %s for the single-FAT32 layout: %w", sf.Path, err)
	}
	names := splitWIMPartNames(sf.Path, len(parts))
	inputs := make([]planInput, 0, len(src.Files())+len(parts)-1)
	for _, f := range src.Files() {
		if f.Path == sf.Path {
			continue
		}
		inputs = append(inputs, sourcePlanInputs(src, []SourceFile{f})...)
	}
	for i, part := range parts {
		captured := part
		inputs = append(inputs, planInput{
			Path:    names[i],
			Size:    captured.size,
			ModTime: sf.ModTime,
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(io.NewSectionReader(captured.readerAt, 0, captured.size)), nil
			},
		})
	}
	info.image = names[0]
	info.split = len(parts) > 1
	info.parts = len(parts)
	return inputs, info, nil
}

func sumPlanInputSizes(inputs []planInput) int64 {
	var n int64
	for _, in := range inputs {
		if !in.IsDir {
			n += in.Size
		}
	}
	return n
}

type teeReadCloser struct {
	r io.Reader
	c io.Closer
}

func (t *teeReadCloser) Read(p []byte) (int, error) { return t.r.Read(p) }
func (t *teeReadCloser) Close() error               { return t.c.Close() }

func trackerHashes(trackers map[string]*fileTracker) map[string]string {
	out := map[string]string{}
	for k, tr := range trackers {
		if tr.h != nil {
			if hh, ok := tr.h.(interface{ Sum([]byte) []byte }); ok {
				out[k] = hex.EncodeToString(hh.Sum(nil))
			}
		}
	}
	return out
}

func sumFileSizes(files []SourceFile) int64 {
	var n int64
	for _, f := range files {
		if !f.IsDir {
			n += f.Size
		}
	}
	return n
}

// WindowsLayout is a preflight computation shared by the CLI (for the
// confirmation summary / device sizing) and WriteWindowsImage.
type WindowsLayout struct {
	Label             string
	espFiles          []SourceFile
	Layout            string // "standard" or "single-fat32"
	BootMode          string // "uefi" or "legacy"
	InstallImage      string
	InstallSplitParts int
	SplitPartSize     int64 // effective per-part cap (single-FAT32)
	ESPSizeBytes      int64 // 0 in the single-FAT32 layout
	ESPSectors        uint64
	DataSectors       uint64
	DataStart         uint64
	FirstStart        uint64
	ESPRequired       int64
	DataRequired      int64
	TotalSectors      uint64
	Style             string
	DataFormat        string // "exfat" (default) or "fat32"
	ESPClusterBytes   int64
	DataClusterBytes  int64
}

// fat32SectorsFromBytes converts a cluster size in bytes to FAT32
// sectors/cluster (0 = auto).
func fat32SectorsFromBytes(n int64) (uint32, error) {
	if n == 0 {
		return 0, nil
	}
	if n < 512 || n%512 != 0 || n > 64<<10 {
		return 0, fmt.Errorf("invalid FAT32 cluster size %s (want a power of two between 512B and 64KiB)", FormatBytes(n))
	}
	spc := uint32(n / 512)
	if spc&(spc-1) != 0 {
		return 0, fmt.Errorf("invalid FAT32 cluster size %s (want a power of two between 512B and 64KiB)", FormatBytes(n))
	}
	return spc, nil
}

// exfatClusterFromBytes validates an exFAT cluster size in bytes
// (0 = auto).
func exfatClusterFromBytes(n int64) (uint32, error) {
	if n == 0 {
		return 0, nil
	}
	if n < 512 || n > 32<<20 || (n&(n-1)) != 0 {
		return 0, fmt.Errorf("invalid exFAT cluster size %s (want a power of two between 512B and 32MiB)", FormatBytes(n))
	}
	return uint32(n), nil
}

// normalizeDataFormat validates the data-partition format option,
// defaulting to exFAT.
func normalizeDataFormat(f string) (string, error) {
	f = strings.ToLower(strings.TrimSpace(f))
	if f == "" {
		return "exfat", nil
	}
	if f == "exfat" || f == "fat32" {
		return f, nil
	}
	return "", fmt.Errorf("invalid data format %q (want exfat or fat32)", f)
}

// dataFormatDisplay is the human-readable name of a data format.
func dataFormatDisplay(f string) string {
	if f == "fat32" {
		return "FAT32"
	}
	return "exFAT"
}

// normalizeLayoutOptions validates the layout/boot-mode/split options and
// returns the canonical layout ("standard"/"single-fat32"), boot mode
// ("uefi"/"legacy"), effective data format, and effective split-part cap.
func normalizeLayoutOptions(opts WindowsOptions) (layout, bootMode, dataFormat string, splitMax int64, err error) {
	layout = strings.ToLower(strings.TrimSpace(opts.Layout))
	switch layout {
	case "":
		layout = "standard"
	case "single", "single-fat32":
		layout = "single-fat32"
	case "standard":
	default:
		return "", "", "", 0, fmt.Errorf("invalid layout %q (want standard or single-fat32)", opts.Layout)
	}
	bootMode = strings.ToLower(strings.TrimSpace(opts.BootMode))
	switch bootMode {
	case "":
		bootMode = "uefi"
	case "bios":
		bootMode = "legacy"
	case "uefi", "legacy":
	default:
		return "", "", "", 0, fmt.Errorf("invalid boot mode %q (want uefi or legacy)", opts.BootMode)
	}
	if layout == "single-fat32" {
		raw := strings.ToLower(strings.TrimSpace(opts.DataFormat))
		if raw != "" && raw != "fat32" {
			return "", "", "", 0, fmt.Errorf("invalid data format %q for the single-fat32 layout (the single partition is always FAT32)", opts.DataFormat)
		}
		dataFormat = "fat32"
	} else {
		dataFormat, err = normalizeDataFormat(opts.DataFormat)
		if err != nil {
			return "", "", "", 0, err
		}
	}
	splitMax = opts.SplitPartSize
	if splitMax < 0 {
		return "", "", "", 0, fmt.Errorf("invalid split part size %s", FormatBytes(splitMax))
	}
	if splitMax == 0 {
		splitMax = fat32MaxFileSize
	}
	if splitMax > fat32MaxFileSize {
		return "", "", "", 0, fmt.Errorf("split part size %s exceeds FAT32's maximum file size (%s)", FormatBytes(opts.SplitPartSize), FormatBytes(fat32MaxFileSize))
	}
	if _, err := normalizeIntegrityPasses(opts.IntegrityPasses); err != nil {
		return "", "", "", 0, err
	}
	return layout, bootMode, dataFormat, splitMax, nil
}

func ComputeWindowsLayout(src *Source, deviceSize int64, opts WindowsOptions) (*WindowsLayout, error) {
	style := strings.ToLower(opts.PartitionStyle)
	if style == "" {
		style = "gpt"
	}
	if style != "gpt" && style != "mbr" {
		return nil, fmt.Errorf("invalid partition style %q (want gpt or mbr)", opts.PartitionStyle)
	}
	layoutKind, bootMode, dataFormat, splitMax, err := normalizeLayoutOptions(opts)
	if err != nil {
		return nil, err
	}
	if bootMode == "legacy" && style != "mbr" {
		return nil, fmt.Errorf("legacy BIOS boot requires an MBR partition table (use --partition-style mbr, or --boot-mode uefi with GPT)")
	}
	espSpc, err := fat32SectorsFromBytes(opts.ESPClusterSize)
	if err != nil {
		return nil, err
	}
	var dataSpc uint32
	var dataCluster uint32
	if layoutKind == "single-fat32" {
		// The sole partition is both ESP and data: the data cluster size
		// wins, falling back to the ESP cluster size.
		dc := opts.DataClusterSize
		if dc == 0 {
			dc = opts.ESPClusterSize
		}
		dataSpc, err = fat32SectorsFromBytes(dc)
	} else if dataFormat == "fat32" {
		dataSpc, err = fat32SectorsFromBytes(opts.DataClusterSize)
	} else {
		dataCluster, err = exfatClusterFromBytes(opts.DataClusterSize)
	}
	if err != nil {
		return nil, err
	}
	win := src.info.Windows
	if !win.IsWindows && !opts.Force {
		return nil, fmt.Errorf("image does not look like a Windows installation medium (install image: %q, UEFI boot file: %q, boot.wim: %q); pass --force to override, or use --mode dd", win.InstallImage, win.UEFIBootFile, win.BootWimFile)
	}
	label := sanitizeLabel(opts.Label, 11)
	if label == "" {
		label = sanitizeLabel(src.info.VolumeID, 11)
	}
	if label == "" {
		label = "NOTWOE"
	}
	espFiles := espFilesForWindows(src.Files())
	if len(espFiles) == 0 && !opts.Force {
		return nil, fmt.Errorf("no UEFI boot files (efi/) found in image; cannot create a bootable Windows USB in windows mode (use --mode dd)")
	}
	// Plans for sizing (readers not invoked by planners).
	espPlans, _ := trackedPlanFiles(src, espFiles, false)
	espPlan, err := planFAT32(espPlans, fat32Options{Label: label, VolumeID: opts.VolumeID, AllowSmall: deviceSize > 0 && deviceSize < 512<<20, SectorsPerCluster: espSpc})
	if err != nil {
		return nil, fmt.Errorf("planning ESP: %w", err)
	}
	dataInputs, installInfo, err := buildWindowsDataPlanInputs(src, layoutKind, splitMax)
	if err != nil {
		return nil, err
	}
	dataPlans, _ := trackedPlanInputs(dataInputs, false)
	var DataRequired int64
	var planDataClusterBytes int64
	if dataFormat == "fat32" {
		fatDataPlan, err := planFAT32(dataPlans, fat32Options{Label: label, VolumeID: opts.VolumeID, AllowSmall: deviceSize > 0 && deviceSize < 512<<20, SectorsPerCluster: dataSpc})
		if err != nil {
			return nil, fmt.Errorf("planning data partition (FAT32): %w", err)
		}
		DataRequired = fatDataPlan.requiredBytes()
		planDataClusterBytes = fatDataPlan.clusterBytes
	} else {
		dataPlan, err := planEXFAT(dataPlans, exfatOptions{Label: label, VolumeID: opts.VolumeID, ClusterSize: dataCluster})
		if err != nil {
			return nil, fmt.Errorf("planning data partition: %w", err)
		}
		DataRequired = dataPlan.requiredBytes()
		planDataClusterBytes = int64(dataPlan.clusterSize)
	}
	ESPRequired := espPlan.requiredBytes()

	if deviceSize <= 0 {
		return nil, fmt.Errorf("device size unknown; for a new/empty regular file pass --device-size")
	}
	TotalSectors := uint64(deviceSize) / 512
	if style == "mbr" && TotalSectors > 0xFFFFFFFF {
		return nil, fmt.Errorf("device larger than 2 TiB cannot use MBR; use --partition-style gpt")
	}
	const FirstStart = uint64(2048) // 1 MiB alignment
	if layoutKind == "single-fat32" {
		var avail uint64
		if style == "gpt" {
			if TotalSectors <= 33 {
				return nil, fmt.Errorf("device too small (%s)", FormatBytes(deviceSize))
			}
			avail = (TotalSectors - 33) - FirstStart
		} else {
			if TotalSectors <= FirstStart {
				return nil, fmt.Errorf("device too small (%s)", FormatBytes(deviceSize))
			}
			avail = TotalSectors - FirstStart
		}
		dataSectors := avail &^ 2047 // align down to 1 MiB
		if int64(dataSectors*512) < DataRequired {
			return nil, fmt.Errorf("device too small: the single-FAT32 layout needs at least %s but device is %s", FormatBytes(DataRequired), FormatBytes(deviceSize))
		}
		return &WindowsLayout{
			Label:             label,
			espFiles:          espFiles,
			Layout:            layoutKind,
			BootMode:          bootMode,
			InstallImage:      installInfo.image,
			InstallSplitParts: installInfo.parts,
			SplitPartSize:     splitMax,
			DataSectors:       dataSectors,
			DataStart:         FirstStart,
			FirstStart:        FirstStart,
			DataRequired:      DataRequired,
			TotalSectors:      TotalSectors,
			Style:             style,
			DataFormat:        dataFormat,
			DataClusterBytes:  planDataClusterBytes,
		}, nil
	}

	var espSize int64
	if opts.ESPSize > 0 {
		espSize = opts.ESPSize
		if espSize < ESPRequired {
			return nil, fmt.Errorf("--esp-size %s is too small: ESP contents need at least %s", FormatBytes(espSize), FormatBytes(ESPRequired))
		}
	} else {
		overhead := int64(40 << 20)
		availForESP := deviceSize - DataRequired - overhead
		minESP := min(int64(256<<20), availForESP)
		minESP = max(minESP, ESPRequired)
		espSize = alignUpInt64(maxInt64(ESPRequired, minESP), 1<<20)
	}
	ESPSectors := uint64(espSize) / 512
	espSize = int64(ESPSectors * 512)
	DataStart := alignUpUint64(FirstStart+ESPSectors, 2048)
	var avail uint64
	if style == "gpt" {
		if TotalSectors <= 33 {
			return nil, fmt.Errorf("device too small (%s)", FormatBytes(deviceSize))
		}
		avail = (TotalSectors - 33) - DataStart
	} else {
		if TotalSectors <= DataStart {
			return nil, fmt.Errorf("device too small (%s)", FormatBytes(deviceSize))
		}
		avail = TotalSectors - DataStart
	}
	DataSectors := avail &^ 2047 // align down to 1 MiB
	if int64(DataSectors*512) < DataRequired {
		return nil, fmt.Errorf("device too small: Windows mode needs at least %s (ESP %s + data %s) but device is %s",
			FormatBytes(espSize+DataRequired), FormatBytes(espSize), FormatBytes(DataRequired), FormatBytes(deviceSize))
	}
	return &WindowsLayout{
		Label:             label,
		espFiles:          espFiles,
		Layout:            layoutKind,
		BootMode:          bootMode,
		InstallImage:      installInfo.image,
		InstallSplitParts: installInfo.parts,
		SplitPartSize:     splitMax,
		ESPSizeBytes:      espSize,
		ESPSectors:        ESPSectors,
		DataSectors:       DataSectors,
		DataStart:         DataStart,
		FirstStart:        FirstStart,
		ESPRequired:       ESPRequired,
		DataRequired:      DataRequired,
		TotalSectors:      TotalSectors,
		Style:             style,
		DataFormat:        dataFormat,
		ESPClusterBytes:   espPlan.clusterBytes,
		DataClusterBytes:  planDataClusterBytes,
	}, nil
}

// SuggestedSizes estimates sensible ESP and total-device sizes for writing
// this (Windows) image: the ESP is the larger of its FAT32 requirement and
// 256 MiB, rounded up to a MiB; the device size adds the exFAT data
// requirement and headroom, rounded up to a GiB. It is a planning estimate
// for defaults in frontends — ComputeWindowsLayout remains authoritative.
func SuggestedSizes(src *Source) (espBytes, deviceBytes int64, err error) {
	espPlans, _ := trackedPlanFiles(src, espFilesForWindows(src.Files()), false)
	espPlan, err := planFAT32(espPlans, fat32Options{Label: "SUGGESTED"})
	if err != nil {
		return 0, 0, fmt.Errorf("planning ESP: %w", err)
	}
	dataPlans, _ := trackedPlanFiles(src, src.Files(), false)
	dataPlan, err := planEXFAT(dataPlans, exfatOptions{Label: "SUGGESTED"})
	if err != nil {
		return 0, 0, fmt.Errorf("planning data partition: %w", err)
	}
	espBytes = alignUpInt64(maxInt64(espPlan.requiredBytes(), 256<<20), 1<<20)
	deviceBytes = alignUpInt64(espBytes+dataPlan.requiredBytes()+(64<<20), 1<<30)
	return espBytes, deviceBytes, nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// WriteWindowsImage performs the full Windows-mode write (plans recomputed
// internally so trackers capture hashes; layout preflighted first).
func WriteWindowsImage(src *Source, dev *BlockDevice, opts WindowsOptions) (WindowsResult, error) {
	var res WindowsResult
	if opts.VolumeID == 0 {
		opts.VolumeID = RandomVolumeID()
	}
	layout, err := ComputeWindowsLayout(src, dev.Size(), opts)
	if err != nil {
		return res, err
	}
	res.Label = layout.Label
	res.Layout = layout.Layout
	res.BootMode = layout.BootMode
	res.PartitionStyle = layout.Style
	res.DataFormat = layout.DataFormat

	dataInputs, installInfo, berr := buildWindowsDataPlanInputs(src, layout.Layout, layout.SplitPartSize)
	if berr != nil {
		return res, berr
	}
	dataPlans, dataTrackers := trackedPlanInputs(dataInputs, opts.Verify)
	res.DataBytes = sumPlanInputSizes(dataInputs)
	res.InstallImage = installInfo.image
	res.InstallSplitParts = installInfo.parts

	if layout.Layout == "single-fat32" {
		return writeSingleFAT32(src, dev, opts, layout, dataPlans, dataTrackers, installInfo, &res)
	}

	res.ESPBytes = sumFileSizes(layout.espFiles)
	espPlans, espTrackers := trackedPlanFiles(src, layout.espFiles, opts.Verify)
	espSpc, serr := fat32SectorsFromBytes(opts.ESPClusterSize)
	if serr != nil {
		return res, serr
	}
	espPlan, err := planFAT32(espPlans, fat32Options{Label: layout.Label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20, SectorsPerCluster: espSpc})
	if err != nil {
		return res, err
	}
	var exfatDataPlan *exfatPlan
	var fat32DataPlan *fat32Plan
	if layout.DataFormat == "fat32" {
		dataSpc, serr := fat32SectorsFromBytes(opts.DataClusterSize)
		if serr != nil {
			return res, serr
		}
		fat32DataPlan, err = planFAT32(dataPlans, fat32Options{Label: layout.Label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20, SectorsPerCluster: dataSpc})
	} else {
		dataCluster, serr := exfatClusterFromBytes(opts.DataClusterSize)
		if serr != nil {
			return res, serr
		}
		exfatDataPlan, err = planEXFAT(dataPlans, exfatOptions{Label: layout.Label, VolumeID: opts.VolumeID, ClusterSize: dataCluster})
	}
	if err != nil {
		return res, err
	}
	prog := opts.Progress
	if prog != nil {
		total := res.ESPBytes + res.DataBytes
		if opts.Verify {
			total += res.ESPBytes + res.DataBytes
		}
		total += integrityWorkBytes(dev.Size(), opts.IntegrityPasses, opts.CheckIntegrity)
		prog.SetTotal(total)
	}
	if opts.CheckIntegrity {
		ires, ierr := maybeRunFlashIntegrityCheck(dev, true, opts.IntegrityPasses, prog)
		res.IntegrityChecked = true
		res.IntegrityPasses = ires.Passes
		res.IntegrityBytes = ires.BytesChecked
		if ierr != nil {
			return res, fmt.Errorf("not writing image: %w", ierr)
		}
	}
	if prog != nil {
		prog.StartPhase("Writing EFI system partition (FAT32)", res.ESPBytes)
	}
	if err := writeFAT32(dev, int64(layout.FirstStart*512), layout.ESPSectors, espPlan,
		fat32Options{Label: layout.Label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20, BootCode: legacyFAT32BootCode(layout.BootMode)},
		addProgress(prog)); err != nil {
		return res, fmt.Errorf("writing ESP partition: %w", err)
	}
	if prog != nil {
		prog.EndPhase()
		prog.StartPhase(fmt.Sprintf("Writing data partition (%s)", dataFormatDisplay(layout.DataFormat)), res.DataBytes)
	}
	if layout.DataFormat == "fat32" {
		if err := writeFAT32(dev, int64(layout.DataStart*512), layout.DataSectors, fat32DataPlan,
			fat32Options{Label: layout.Label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20},
			addProgress(prog)); err != nil {
			return res, fmt.Errorf("writing data partition: %w", err)
		}
	} else if err := writeEXFAT(dev, int64(layout.DataStart*512), layout.DataSectors, exfatDataPlan,
		exfatOptions{Label: layout.Label, VolumeID: opts.VolumeID}, addProgress(prog)); err != nil {
		return res, fmt.Errorf("writing data partition: %w", err)
	}
	if prog != nil {
		prog.EndPhase()
	}
	if prog.Cancelled() {
		return res, ErrCancelled
	}
	// Partition table last.
	parts := buildPartitionSpecs(layout)
	res.Partitions = parts
	if err := writeLayoutPartitionTable(dev, layout, parts, opts); err != nil {
		return res, err
	}
	if err := dev.Sync(); err != nil {
		return res, fmt.Errorf("syncing device: %w", err)
	}
	rereadPartitions(dev)

	espHashes := trackerHashes(espTrackers)
	dataHashes := trackerHashes(dataTrackers)
	if inst := src.info.Windows.InstallImage; inst != "" {
		res.InstallImage = inst
		res.InstallSHA256 = dataHashes[strings.ToLower(inst)]
	}

	if opts.Verify {
		if prog != nil {
			prog.StartPhase("Verifying EFI system partition", res.ESPBytes)
		}
		if err := verifyFATPartition(dev, int64(layout.FirstStart*512), espHashes, prog, "ESP"); err != nil {
			return res, err
		}
		if prog != nil {
			prog.EndPhase()
			prog.StartPhase("Verifying data partition", res.DataBytes)
		}
		if layout.DataFormat == "fat32" {
			if err := verifyFATPartition(dev, int64(layout.DataStart*512), dataHashes, prog, "data partition"); err != nil {
				return res, err
			}
		} else if err := verifyEXFATPartition(dev, int64(layout.DataStart*512), dataHashes, prog); err != nil {
			return res, err
		}
		if prog != nil {
			prog.EndPhase()
		}
		res.Verified = true
	}
	return res, nil
}

// writeSingleFAT32 writes the one-partition layout: a single FAT32 volume
// (ESP types) holding the full image tree, with any oversized install.wim
// already replaced by split parts in dataPlans.
func writeSingleFAT32(src *Source, dev *BlockDevice, opts WindowsOptions, layout *WindowsLayout, dataPlans []planFile, dataTrackers map[string]*fileTracker, installInfo installPlanInfo, res *WindowsResult) (WindowsResult, error) {
	dc := opts.DataClusterSize
	if dc == 0 {
		dc = opts.ESPClusterSize
	}
	dataSpc, serr := fat32SectorsFromBytes(dc)
	if serr != nil {
		return *res, serr
	}
	fatPlan, err := planFAT32(dataPlans, fat32Options{Label: layout.Label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20, SectorsPerCluster: dataSpc})
	if err != nil {
		return *res, err
	}
	prog := opts.Progress
	if prog != nil {
		total := res.DataBytes
		if opts.Verify {
			total += res.DataBytes
		}
		total += integrityWorkBytes(dev.Size(), opts.IntegrityPasses, opts.CheckIntegrity)
		prog.SetTotal(total)
	}
	if opts.CheckIntegrity {
		ires, ierr := maybeRunFlashIntegrityCheck(dev, true, opts.IntegrityPasses, prog)
		res.IntegrityChecked = true
		res.IntegrityPasses = ires.Passes
		res.IntegrityBytes = ires.BytesChecked
		if ierr != nil {
			return *res, fmt.Errorf("not writing image: %w", ierr)
		}
	}
	if prog != nil {
		prog.StartPhase("Writing FAT32 partition (single)", res.DataBytes)
	}
	if err := writeFAT32(dev, int64(layout.FirstStart*512), layout.DataSectors, fatPlan,
		fat32Options{Label: layout.Label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20, BootCode: legacyFAT32BootCode(layout.BootMode)},
		addProgress(prog)); err != nil {
		return *res, fmt.Errorf("writing FAT32 partition: %w", err)
	}
	if prog != nil {
		prog.EndPhase()
	}
	if prog.Cancelled() {
		return *res, ErrCancelled
	}
	parts := buildPartitionSpecs(layout)
	res.Partitions = parts
	if err := writeLayoutPartitionTable(dev, layout, parts, opts); err != nil {
		return *res, err
	}
	if err := dev.Sync(); err != nil {
		return *res, fmt.Errorf("syncing device: %w", err)
	}
	rereadPartitions(dev)

	dataHashes := trackerHashes(dataTrackers)
	if !installInfo.split {
		if inst := src.info.Windows.InstallImage; inst != "" {
			res.InstallSHA256 = dataHashes[strings.ToLower(inst)]
		}
	}
	if opts.Verify {
		if prog != nil {
			prog.StartPhase("Verifying FAT32 partition", res.DataBytes)
		}
		if err := verifyFATPartition(dev, int64(layout.FirstStart*512), dataHashes, prog, "FAT32 partition"); err != nil {
			return *res, err
		}
		if prog != nil {
			prog.EndPhase()
		}
		res.Verified = true
	}
	return *res, nil
}

// writeLayoutPartitionTable writes the GPT or MBR according to the layout,
// installing the legacy MBR boot code for BIOS boot mode.
func writeLayoutPartitionTable(dev *BlockDevice, layout *WindowsLayout, parts []PartitionSpec, opts WindowsOptions) error {
	if layout.Style == "gpt" {
		diskGUID := opts.DiskGUID
		if diskGUID == (GUID{}) {
			diskGUID = randomGUID()
		}
		return writeGPT(dev, layout.TotalSectors, diskGUID, parts)
	}
	if layout.BootMode == "legacy" {
		return writeMBRWithCode(dev, parts, opts.VolumeID, legacyMBRBootCode)
	}
	return writeMBR(dev, parts, opts.VolumeID)
}

func addProgress(p *ProgressReporter) func(int64) error {
	if p == nil {
		return nil
	}
	return func(n int64) error {
		p.Add(n)
		if p.Cancelled() {
			return ErrCancelled
		}
		return nil
	}
}

func buildPartitionSpecs(l *WindowsLayout) []PartitionSpec {
	if l.Layout == "single-fat32" {
		if l.Style == "gpt" {
			return []PartitionSpec{{
				Number: 1, Name: l.Label, TypeGUID: guidESPSys, UniqueGUID: randomGUID(),
				StartSector: l.FirstStart, SectorCount: l.DataSectors,
			}}
		}
		typ := byte(0xEF)
		if l.BootMode == "legacy" {
			typ = 0x0C // FAT32 LBA (BIOS boot code expects FAT32)
		}
		return []PartitionSpec{{
			Number: 1, Name: l.Label, TypeByte: typ, Bootable: true,
			StartSector: l.FirstStart, SectorCount: l.DataSectors,
		}}
	}
	var p1, p2 PartitionSpec
	if l.Style == "gpt" {
		p1 = PartitionSpec{
			Number: 1, Name: "EFI System", TypeGUID: guidESPSys, UniqueGUID: randomGUID(),
			StartSector: l.FirstStart, SectorCount: l.ESPSectors,
		}
		p2 = PartitionSpec{
			Number: 2, Name: l.Label, TypeGUID: guidBasicData, UniqueGUID: randomGUID(),
			StartSector: l.DataStart, SectorCount: l.DataSectors,
		}
	} else {
		espType := byte(0xEF)
		if l.BootMode == "legacy" {
			espType = 0x0C // FAT32 LBA for the BIOS-bootable ESP
		}
		p1 = PartitionSpec{
			Number: 1, Name: "EFI System", TypeByte: espType, Bootable: true,
			StartSector: l.FirstStart, SectorCount: l.ESPSectors,
		}
		dataType := byte(0x07) // NTFS/exFAT
		if l.DataFormat == "fat32" {
			dataType = 0x0C // FAT32 LBA
		}
		p2 = PartitionSpec{
			Number: 2, Name: l.Label, TypeByte: dataType,
			StartSector: l.DataStart, SectorCount: l.DataSectors,
		}
	}
	return []PartitionSpec{p1, p2}
}

func verifyFATPartition(dev *BlockDevice, offset int64, expected map[string]string, prog *ProgressReporter, what string) error {
	fr, err := openFAT32(dev, offset)
	if err != nil {
		return fmt.Errorf("verifying %s: %w", what, err)
	}
	entries, err := fr.ListFiles()
	if err != nil {
		return fmt.Errorf("verifying %s: %w", what, err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		key := strings.ToLower(e.Path)
		want, ok := expected[key]
		if !ok {
			return fmt.Errorf("verifying %s: unexpected file %s", what, e.Path)
		}
		seen[key] = true
		rc, err := fr.Open(e)
		if err != nil {
			return fmt.Errorf("verifying %s: %w", what, err)
		}
		h := sha256.New()
		err = streamHashCopy(&hashWriter{h: h, prog: prog}, rc)
		rc.Close()
		if err != nil {
			return fmt.Errorf("verifying %s: reading %s: %w", what, e.Path, err)
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != want {
			return fmt.Errorf("verifying %s: %s hash mismatch (got %s want %s)", what, e.Path, got, want)
		}
	}
	for key := range expected {
		if !seen[key] {
			return fmt.Errorf("verifying %s: missing file %s", what, key)
		}
	}
	return nil
}

func verifyEXFATPartition(dev *BlockDevice, offset int64, expected map[string]string, prog *ProgressReporter) error {
	er, err := openEXFAT(dev, offset)
	if err != nil {
		return fmt.Errorf("verifying data partition: %w", err)
	}
	entries, err := er.ListFiles()
	if err != nil {
		return fmt.Errorf("verifying data partition: %w", err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		key := strings.ToLower(e.Path)
		want, ok := expected[key]
		if !ok {
			return fmt.Errorf("verifying data partition: unexpected file %s", e.Path)
		}
		seen[key] = true
		rc, err := er.Open(e)
		if err != nil {
			return fmt.Errorf("verifying data partition: %w", err)
		}
		h := sha256.New()
		err = streamHashCopy(&hashWriter{h: h, prog: prog}, rc)
		rc.Close()
		if err != nil {
			return fmt.Errorf("verifying data partition: reading %s: %w", e.Path, err)
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != want {
			return fmt.Errorf("verifying data partition: %s hash mismatch (got %s want %s)", e.Path, got, want)
		}
	}
	for key := range expected {
		if !seen[key] {
			return fmt.Errorf("verifying data partition: missing file %s", key)
		}
	}
	return nil
}

type hashWriter struct {
	h    io.Writer
	prog *ProgressReporter
}

func (w *hashWriter) Write(p []byte) (int, error) {
	n, err := w.h.Write(p)
	if w.prog != nil {
		w.prog.Add(int64(n))
		if err == nil && w.prog.Cancelled() {
			return n, ErrCancelled
		}
	}
	return n, err
}
