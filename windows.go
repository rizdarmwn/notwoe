package notwoe

// Windows mode (standard installation layout):
//   - Partition 1: FAT32 EFI System Partition with the UEFI/BIOS boot files
//     extracted from the ISO (efi/, boot/, bootmgr*, sources/boot.wim).
//   - Partition 2: exFAT data partition with the full ISO contents
//     (install.wim/install.esd intact; exFAT has no 4 GiB file limit, so no
//     WIM splitting is needed the way a single-FAT32 layout would require).
//   - GPT (default, UEFI) or MBR partition table, written last.
//
// Legacy BIOS booting needs proprietary Microsoft MBR/VBR boot code which
// notwoe does not embed; Windows mode therefore targets UEFI firmware.

import (
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

type WindowsOptions struct {
	PartitionStyle string // "gpt" (default) or "mbr"
	DataFormat     string // data-partition format: "exfat" (default) or "fat32"
	Label          string
	ESPSize        int64 // bytes; 0 = auto (min 256 MiB)
	Force          bool  // allow images that do not look like Windows install media
	Verify         bool
	Progress       *ProgressReporter
	VolumeID       uint32
	DiskGUID       GUID
}

type WindowsResult struct {
	PartitionStyle string
	DataFormat     string // "exfat" or "fat32" (ESP is always FAT32)
	Partitions     []PartitionSpec
	ESPBytes       int64
	DataBytes      int64
	InstallImage   string
	InstallSHA256  string
	Verified       bool
	Label          string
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

func trackedPlanFiles(src *Source, files []SourceFile) ([]planFile, map[string]*fileTracker) {
	trackers := map[string]*fileTracker{}
	var out []planFile
	for _, sf := range files {
		pf := planFile{Path: sf.Path, Size: sf.Size, IsDir: sf.IsDir, ModTime: sf.ModTime}
		key := strings.ToLower(sf.Path)
		if !sf.IsDir {
			tr := &fileTracker{}
			trackers[key] = tr
			captured := sf
			capturedTr := tr
			pf.Open = func() (io.ReadCloser, error) {
				rc, err := src.Open(captured)
				if err != nil {
					return nil, err
				}
				h := sha256.New()
				capturedTr.h = h
				return &teeReadCloser{r: io.TeeReader(rc, h), c: rc}, nil
			}
		}
		out = append(out, pf)
	}
	return out, trackers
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
	Label        string
	espFiles     []SourceFile
	ESPSizeBytes int64
	ESPSectors   uint64
	DataSectors  uint64
	DataStart    uint64
	FirstStart   uint64
	ESPRequired  int64
	DataRequired int64
	TotalSectors uint64
	Style        string
	DataFormat   string // "exfat" (default) or "fat32"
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

func ComputeWindowsLayout(src *Source, deviceSize int64, opts WindowsOptions) (*WindowsLayout, error) {
	style := strings.ToLower(opts.PartitionStyle)
	if style == "" {
		style = "gpt"
	}
	if style != "gpt" && style != "mbr" {
		return nil, fmt.Errorf("invalid partition style %q (want gpt or mbr)", opts.PartitionStyle)
	}
	dataFormat, err := normalizeDataFormat(opts.DataFormat)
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
	espPlans, _ := trackedPlanFiles(src, espFiles)
	espPlan, err := planFAT32(espPlans, fat32Options{Label: label, VolumeID: opts.VolumeID, AllowSmall: deviceSize > 0 && deviceSize < 512<<20})
	if err != nil {
		return nil, fmt.Errorf("planning ESP: %w", err)
	}
	dataPlans, _ := trackedPlanFiles(src, src.Files())
	var DataRequired int64
	if dataFormat == "fat32" {
		fatDataPlan, err := planFAT32(dataPlans, fat32Options{Label: label, VolumeID: opts.VolumeID, AllowSmall: deviceSize > 0 && deviceSize < 512<<20})
		if err != nil {
			return nil, fmt.Errorf("planning data partition (FAT32): %w", err)
		}
		DataRequired = fatDataPlan.requiredBytes()
	} else {
		dataPlan, err := planEXFAT(dataPlans, exfatOptions{Label: label, VolumeID: opts.VolumeID})
		if err != nil {
			return nil, fmt.Errorf("planning data partition: %w", err)
		}
		DataRequired = dataPlan.requiredBytes()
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
		Label:        label,
		espFiles:     espFiles,
		ESPSizeBytes: espSize,
		ESPSectors:   ESPSectors,
		DataSectors:  DataSectors,
		DataStart:    DataStart,
		FirstStart:   FirstStart,
		ESPRequired:  ESPRequired,
		DataRequired: DataRequired,
		TotalSectors: TotalSectors,
		Style:        style,
		DataFormat:   dataFormat,
	}, nil
}

// SuggestedSizes estimates sensible ESP and total-device sizes for writing
// this (Windows) image: the ESP is the larger of its FAT32 requirement and
// 256 MiB, rounded up to a MiB; the device size adds the exFAT data
// requirement and headroom, rounded up to a GiB. It is a planning estimate
// for defaults in frontends — ComputeWindowsLayout remains authoritative.
func SuggestedSizes(src *Source) (espBytes, deviceBytes int64, err error) {
	espPlans, _ := trackedPlanFiles(src, espFilesForWindows(src.Files()))
	espPlan, err := planFAT32(espPlans, fat32Options{Label: "SUGGESTED"})
	if err != nil {
		return 0, 0, fmt.Errorf("planning ESP: %w", err)
	}
	dataPlans, _ := trackedPlanFiles(src, src.Files())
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
	res.PartitionStyle = layout.Style
	res.DataFormat = layout.DataFormat
	res.ESPBytes = sumFileSizes(layout.espFiles)
	res.DataBytes = sumFileSizes(src.Files())

	espPlans, espTrackers := trackedPlanFiles(src, layout.espFiles)
	dataPlans, dataTrackers := trackedPlanFiles(src, src.Files())
	espPlan, err := planFAT32(espPlans, fat32Options{Label: layout.Label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20})
	if err != nil {
		return res, err
	}
	var exfatDataPlan *exfatPlan
	var fat32DataPlan *fat32Plan
	if layout.DataFormat == "fat32" {
		fat32DataPlan, err = planFAT32(dataPlans, fat32Options{Label: layout.Label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20})
	} else {
		exfatDataPlan, err = planEXFAT(dataPlans, exfatOptions{Label: layout.Label, VolumeID: opts.VolumeID})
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
		prog.SetTotal(total)
		prog.StartPhase("Writing EFI system partition (FAT32)", res.ESPBytes)
	}
	if err := writeFAT32(dev, int64(layout.FirstStart*512), layout.ESPSectors, espPlan,
		fat32Options{Label: layout.Label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20},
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
	// Partition table last.
	parts := buildPartitionSpecs(layout)
	res.Partitions = parts
	if layout.Style == "gpt" {
		diskGUID := opts.DiskGUID
		if diskGUID == (GUID{}) {
			diskGUID = randomGUID()
		}
		if err := writeGPT(dev, layout.TotalSectors, diskGUID, parts); err != nil {
			return res, err
		}
	} else {
		if err := writeMBR(dev, parts, opts.VolumeID); err != nil {
			return res, err
		}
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

func addProgress(p *ProgressReporter) func(int64) {
	if p == nil {
		return nil
	}
	return p.Add
}

func buildPartitionSpecs(l *WindowsLayout) []PartitionSpec {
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
		p1 = PartitionSpec{
			Number: 1, Name: "EFI System", TypeByte: 0xEF, Bootable: true,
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
		_, err = io.CopyBuffer(&hashWriter{h: h, prog: prog}, rc, make([]byte, 1<<18))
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
		_, err = io.CopyBuffer(&hashWriter{h: h, prog: prog}, rc, make([]byte, 1<<18))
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
	}
	return n, err
}
