package main

// Write orchestration for the GUI: the same preflight the CLI performs in
// write_cmd.go (mode resolution, device sizing, mounted/system-disk safety,
// Windows layout), packaged so the view can confirm a summary and then run
// the write on a goroutine with progress callbacks.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"strings"

	"github.com/rizdarmwn/notwoe"
)

// permissionError marks failures caused by insufficient privileges on a
// path, so the GUI can offer to relaunch elevated instead of just failing.
type permissionError struct {
	path string
	err  error
}

func (e *permissionError) Error() string {
	return fmt.Sprintf("permission denied accessing %s: %v", e.path, e.err)
}

func (e *permissionError) Unwrap() error { return e.err }

// wrapPermission converts an fs.ErrPermission failure into a
// permissionError for path; other errors pass through unchanged.
func wrapPermission(path string, err error) error {
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	var pe *permissionError
	if errors.As(err, &pe) {
		return err
	}
	return &permissionError{path: path, err: err}
}

// deviceDisplayName renders a target for confirm summaries: the
// device's model, size and serial (looked up in the device list) plus
// its path, so a physical target is recognisable as a specific drive,
// not just /dev/sdX. Paths with no listed device (disk image files)
// render as themselves.
func deviceDisplayName(path string) string {
	if devs, err := notwoe.ListDevices(); err == nil {
		for _, d := range devs {
			if d.Path == path {
				return deviceLabel(d) + " (" + path + ")"
			}
		}
	}
	return path
}

func isPermissionError(err error) bool {
	var pe *permissionError
	return errors.As(err, &pe)
}

// elevationPasswordNeeded reports whether writing straight to path will
// need administrator rights, so the confirmation warning can collect the
// password in the same dialog instead of asking again afterwards. It
// only predicts the common case conservatively: a physical block device
// that cannot be opened for writing as the current user. Disk image
// files, writable devices, root, and Windows (UAC at launch time) never
// need a password field here; an unexpected permission failure during
// the write still falls back to the separate password dialog.
func elevationPasswordNeeded(path string) bool {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !notwoe.IsBlockDeviceInfo(info) {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return errors.Is(err, fs.ErrPermission)
	}
	_ = f.Close()
	return false
}

type writeRequest struct {
	imagePath       string
	devicePath      string
	mode            string // auto, dd, windows
	layout          string // standard (default) or single-fat32 (windows mode)
	bootMode        string // uefi (default) or legacy (windows mode); "" = auto for repair
	partitionStyle  string // gpt, mbr (windows mode)
	dataFormat      string // exfat (default) or fat32 (windows mode)
	label           string
	espSize         int64
	espClusterSize  int64
	dataClusterSize int64
	splitPartSize   int64 // single-fat32 WIM part cap; 0 = FAT32 max
	deviceSize      int64 // for a new/empty disk image file
	force           bool
	forceSystem     bool
	verify          bool
	checkIntegrity  bool   // bad-block/flash-integrity check before writing (or standalone)
	integrityPasses int    // 0 = 1 pass
	action          string // "write" (default), "repair" (bootloader repair), or "check" (flash integrity)
}

func integrityPassesOrDefault(req writeRequest) (int, error) {
	if req.integrityPasses == 0 {
		return 1, nil
	}
	if req.integrityPasses < 1 || req.integrityPasses > 8 {
		return 0, fmt.Errorf("invalid flash-integrity passes %d (want 1-8)", req.integrityPasses)
	}
	return req.integrityPasses, nil
}

// preparedRepair is a preflighted bootloader-repair operation.
type preparedRepair struct {
	req     writeRequest
	src     *notwoe.Source
	opts    notwoe.WindowsOptions
	summary string
}

func (p *preparedRepair) close() {
	if p.src != nil {
		_ = p.src.Close()
		p.src = nil
	}
}

// prepareRepair runs repair preflight: source/device checks and safety,
// without modifying the device.
func prepareRepair(req writeRequest) (*preparedRepair, error) {
	srcInfo, err := os.Stat(req.imagePath)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	if srcInfo.IsDir() {
		return nil, fmt.Errorf("image %s is a directory", req.imagePath)
	}
	tInfo, err := os.Stat(req.devicePath)
	if err != nil {
		return nil, fmt.Errorf("device: %w", err)
	}
	if tInfo.IsDir() {
		return nil, fmt.Errorf("device %s is a directory", req.devicePath)
	}
	if notwoe.IsCharDeviceInfo(tInfo) {
		return nil, fmt.Errorf("refusing to repair on character device %s", req.devicePath)
	}
	isBlock := notwoe.IsBlockDeviceInfo(tInfo)
	if !isBlock && !tInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("device %s is not a regular file or block device", req.devicePath)
	}
	if notwoe.SamePathFile(req.imagePath, req.devicePath) {
		return nil, fmt.Errorf("image and device are the same file (%s): refusing", req.devicePath)
	}
	src, err := notwoe.OpenSource(req.imagePath)
	if err != nil {
		return nil, err
	}
	if isBlock {
		if err := notwoe.CheckDeviceSafety(req.devicePath, false, req.force, req.forceSystem); err != nil {
			_ = src.Close()
			return nil, err
		}
	}
	opts := notwoe.WindowsOptions{
		BootMode:        req.bootMode,
		Label:           req.label,
		ESPClusterSize:  req.espClusterSize,
		DataClusterSize: req.dataClusterSize,
		Force:           req.force,
		Verify:          req.verify,
		VolumeID:        notwoe.RandomVolumeID(),
	}
	summary := fmt.Sprintf("WARNING: THE EFI SYSTEM PARTITION ON %s WILL BE REWRITTEN.\n\nImage:  %s (%s)\nDevice: %s\nThe data partition is left untouched.", req.devicePath, req.imagePath, notwoe.FormatBytes(srcInfo.Size()), deviceDisplayName(req.devicePath))
	return &preparedRepair{req: req, src: src, opts: opts, summary: summary}, nil
}

// executeRepair opens the device and rewrites its ESP from the source image.
func (p *preparedRepair) executeRepair(prog *notwoe.ProgressReporter) (string, error) {
	defer p.close()
	dev, err := notwoe.OpenBlockDevice(p.req.devicePath, false)
	if err != nil {
		return "", wrapPermission(p.req.devicePath, err)
	}
	defer dev.Close()
	p.opts.Progress = prog
	return notwoe.RepairBootloader(p.src, dev, p.opts)
}

// preparedCheck is a preflighted standalone flash-integrity check.
type preparedCheck struct {
	req     writeRequest
	passes  int
	summary string
}

// prepareCheck validates the target device for a destructive flash-integrity
// check, without modifying it.
func prepareCheck(req writeRequest) (*preparedCheck, error) {
	if strings.TrimSpace(req.devicePath) == "" {
		return nil, fmt.Errorf("choose a device to check")
	}
	passes, err := integrityPassesOrDefault(req)
	if err != nil {
		return nil, err
	}
	tInfo, err := os.Stat(req.devicePath)
	if err != nil {
		return nil, fmt.Errorf("device: %w", err)
	}
	if tInfo.IsDir() {
		return nil, fmt.Errorf("device %s is a directory", req.devicePath)
	}
	if notwoe.IsCharDeviceInfo(tInfo) {
		return nil, fmt.Errorf("refusing to check character device %s", req.devicePath)
	}
	isBlock := notwoe.IsBlockDeviceInfo(tInfo)
	if !isBlock && !tInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("device %s is not a regular file or block device", req.devicePath)
	}
	size := tInfo.Size()
	if isBlock {
		if err := notwoe.CheckDeviceSafety(req.devicePath, false, req.force, req.forceSystem); err != nil {
			return nil, err
		}
		sz, err := notwoe.ProbeDeviceSize(req.devicePath)
		if err != nil {
			return nil, wrapPermission(req.devicePath, fmt.Errorf("cannot determine size of %s: %w", req.devicePath, err))
		}
		size = sz
	}
	if size <= 0 {
		return nil, fmt.Errorf("device %s has size %d", req.devicePath, size)
	}
	summary := fmt.Sprintf("WARNING: FLASH INTEGRITY CHECK WILL OVERWRITE THE ENTIRE DEVICE %s WITH TEST PATTERNS.\n\nDevice: %s (%s)\nPasses: %d\nAll data on the device will be destroyed.", req.devicePath, deviceDisplayName(req.devicePath), notwoe.FormatBytes(size), passes)
	return &preparedCheck{req: req, passes: passes, summary: summary}, nil
}

// executeCheck opens the device and runs the bad-block/flash-integrity check.
func (p *preparedCheck) executeCheck(prog *notwoe.ProgressReporter) (string, error) {
	dev, err := notwoe.OpenBlockDevice(p.req.devicePath, false)
	if err != nil {
		return "", wrapPermission(p.req.devicePath, err)
	}
	defer dev.Close()
	if prog != nil {
		prog.SetTotal(2 * int64(p.passes) * dev.Size())
	}
	res, err := notwoe.CheckFlashIntegrity(dev, notwoe.IntegrityOptions{Passes: p.passes, Progress: prog})
	if err != nil {
		// Includes the FAILED summary with the first bad range.
		return "", err
	}
	return res.Summary(), nil
}

type preparedWrite struct {
	req           writeRequest
	mode          string // resolved: dd or windows
	src           *notwoe.Source
	winOpts       notwoe.WindowsOptions
	layout        *notwoe.WindowsLayout
	winDeviceSize int64
	ddSize        int64
	resizeTo      int64
	targetExists  bool
	summary       string
}

func (p *preparedWrite) close() {
	if p.src != nil {
		_ = p.src.Close()
		p.src = nil
	}
}

// prepare resolves the mode, sizes the device and the Windows layout, and
// runs every safety check. It does not modify the target device; call
// execute (after confirmation) to write.
func prepareWrite(req writeRequest) (*preparedWrite, error) {
	mode := strings.ToLower(req.mode)
	if mode == "" {
		mode = "auto"
	}
	if mode != "auto" && mode != "dd" && mode != "windows" {
		return nil, fmt.Errorf("invalid mode %q (want auto, dd or windows)", req.mode)
	}
	srcInfo, err := os.Stat(req.imagePath)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	if srcInfo.IsDir() {
		return nil, fmt.Errorf("image %s is a directory", req.imagePath)
	}

	tInfo, tErr := os.Stat(req.devicePath)
	targetExists := tErr == nil
	if targetExists && tInfo.IsDir() {
		return nil, fmt.Errorf("device %s is a directory", req.devicePath)
	}
	if targetExists && notwoe.IsCharDeviceInfo(tInfo) {
		return nil, fmt.Errorf("refusing to write to character device %s", req.devicePath)
	}
	isBlock := targetExists && notwoe.IsBlockDeviceInfo(tInfo)
	isRegular := !targetExists || tInfo.Mode().IsRegular()
	if targetExists && !isBlock && !tInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("device %s is not a regular file or block device", req.devicePath)
	}
	if targetExists && notwoe.SamePathFile(req.imagePath, req.devicePath) {
		return nil, fmt.Errorf("image and device are the same file (%s): refusing", req.devicePath)
	}
	var prelimSize int64
	if targetExists {
		if isRegular {
			prelimSize = tInfo.Size()
		} else {
			sz, err := notwoe.ProbeDeviceSize(req.devicePath)
			if err != nil {
				return nil, wrapPermission(req.devicePath, fmt.Errorf("cannot determine size of %s: %w", req.devicePath, err))
			}
			prelimSize = sz
		}
	}

	prep := &preparedWrite{req: req, targetExists: targetExists}
	resolvedWindows := false
	if mode == "windows" || mode == "auto" {
		s, oerr := notwoe.OpenSource(req.imagePath)
		if oerr != nil {
			if mode == "auto" {
				// Not a readable ISO/UDF filesystem image: DD raw copy.
				prep.mode = "dd"
			} else {
				return nil, oerr
			}
		} else if mode == "windows" {
			prep.src = s
			resolvedWindows = true
			prep.mode = "windows"
		} else if s.Info().Windows.IsWindows {
			prep.src = s
			resolvedWindows = true
			prep.mode = "windows"
		} else {
			_ = s.Close()
			prep.mode = "dd"
		}
	}
	if prep.mode == "" {
		prep.mode = "dd"
	}

	winOpts := notwoe.WindowsOptions{
		Layout:          req.layout,
		BootMode:        req.bootMode,
		PartitionStyle:  req.partitionStyle,
		DataFormat:      req.dataFormat,
		ESPClusterSize:  req.espClusterSize,
		DataClusterSize: req.dataClusterSize,
		SplitPartSize:   req.splitPartSize,
		Label:           req.label,
		ESPSize:         req.espSize,
		Force:           req.force,
		Verify:          req.verify,
		CheckIntegrity:  req.checkIntegrity,
		IntegrityPasses: req.integrityPasses,
		VolumeID:        notwoe.RandomVolumeID(),
	}
	prep.winOpts = winOpts

	if resolvedWindows {
		switch {
		case isBlock:
			// Physical device size is authoritative; the device-size
			// field (pre-filled with a suggestion for new files) is ignored.
			prep.winDeviceSize = prelimSize
		case isRegular && targetExists && prelimSize > 0:
			// An existing file's size is authoritative; the device-size
			// field (pre-filled with a suggestion) only grows it when
			// Force is on and the requested size is larger.
			if req.deviceSize > prelimSize && req.force {
				prep.winDeviceSize = req.deviceSize
				prep.resizeTo = req.deviceSize
			} else {
				prep.winDeviceSize = prelimSize
			}
		case isRegular && req.deviceSize > 0:
			prep.winDeviceSize = req.deviceSize
			prep.resizeTo = req.deviceSize
		default:
			prep.close()
			return nil, fmt.Errorf("windows mode needs a sized target: pre-create the disk image file at the desired size, or set a device size")
		}
		layout, err := notwoe.ComputeWindowsLayout(prep.src, prep.winDeviceSize, winOpts)
		if err != nil {
			prep.close()
			return nil, err
		}
		prep.layout = layout
	} else {
		var ddSize int64
		if srcInfo.Mode().IsRegular() {
			ddSize = srcInfo.Size()
		} else {
			sz, err := notwoe.ProbeDeviceSize(req.imagePath)
			if err != nil {
				return nil, wrapPermission(req.imagePath, err)
			}
			ddSize = sz
		}
		prep.ddSize = ddSize
		switch {
		case isBlock:
			if ddSize > prelimSize {
				return nil, fmt.Errorf("image (%s) is larger than device %s (%s)", notwoe.FormatBytes(ddSize), req.devicePath, notwoe.FormatBytes(prelimSize))
			}
		case isRegular && targetExists && prelimSize >= ddSize && prelimSize > 0:
			// Existing file already fits the image; its size is
			// authoritative and the device-size suggestion is ignored.
			prep.resizeTo = 0
		case isRegular && req.deviceSize > 0:
			if req.deviceSize < ddSize {
				return nil, fmt.Errorf("device size %s is smaller than the image (%s)", notwoe.FormatBytes(req.deviceSize), notwoe.FormatBytes(ddSize))
			}
			prep.resizeTo = req.deviceSize
		case isRegular:
			if targetExists && prelimSize > 0 && !req.force {
				return nil, fmt.Errorf("disk image file %s (%s) is smaller than the image (%s); enable Force to resize it", req.devicePath, notwoe.FormatBytes(prelimSize), notwoe.FormatBytes(ddSize))
			}
			prep.resizeTo = ddSize
		}
		prep.winDeviceSize = ddSize
	}

	if isBlock {
		if err := notwoe.CheckDeviceSafety(req.devicePath, false, req.force, req.forceSystem); err != nil {
			prep.close()
			return nil, err
		}
	}
	prep.summary = prep.buildSummary(srcInfo.Size())
	return prep, nil
}

func (p *preparedWrite) buildSummary(imageSize int64) string {
	var b strings.Builder
	fmt.Fprintf(&b, "WARNING: ALL DATA ON %s WILL BE WIPED CLEAN.\n\n", p.req.devicePath)
	fmt.Fprintf(&b, "Image:  %s (%s)\n", p.req.imagePath, notwoe.FormatBytes(imageSize))
	fmt.Fprintf(&b, "Device: %s\n", deviceDisplayName(p.req.devicePath))
	if p.mode == "windows" {
		b.WriteString("Mode:   Windows (partitioned)\n")
	} else {
		b.WriteString("Mode:   DD (raw copy)\n")
	}
	if p.mode == "windows" {
		if p.layout.Layout == "single-fat32" {
			fmt.Fprintf(&b, "Format: single FAT32 partition\n")
			fmt.Fprintf(&b, "Clusters: %s\n", notwoe.FormatBytes(p.layout.DataClusterBytes))
			fmt.Fprintf(&b, "Partitions: %s, single FAT32 %s (device %s)\n",
				p.layout.Style, notwoe.FormatBytes(int64(p.layout.DataSectors)*512), notwoe.FormatBytes(p.winDeviceSize))
			if p.layout.InstallSplitParts > 1 {
				fmt.Fprintf(&b, "Install:  %s split into %d parts (max %s each)\n", p.layout.InstallImage, p.layout.InstallSplitParts, notwoe.FormatBytes(p.layout.SplitPartSize))
			}
		} else {
			dataFmt := "exFAT"
			if p.layout.DataFormat == "fat32" {
				dataFmt = "FAT32"
			}
			fmt.Fprintf(&b, "Format: ESP FAT32 + data %s\n", dataFmt)
			fmt.Fprintf(&b, "Clusters: ESP %s + data %s\n", notwoe.FormatBytes(p.layout.ESPClusterBytes), notwoe.FormatBytes(p.layout.DataClusterBytes))
			fmt.Fprintf(&b, "Partitions: %s, ESP %s + data %s (device %s)\n",
				p.layout.Style, notwoe.FormatBytes(p.layout.ESPSizeBytes),
				notwoe.FormatBytes(int64(p.layout.DataSectors)*512), notwoe.FormatBytes(p.winDeviceSize))
		}
		if p.layout.BootMode == "legacy" {
			b.WriteString("Boot:   legacy BIOS (MBR/VBR boot code installed)\n")
		}
		fmt.Fprintf(&b, "Label:  %s\n", p.layout.Label)
		if !p.src.Info().Windows.IsWindows {
			b.WriteString("WARNING: image was not detected as a Windows installation medium (forced)\n")
		}
	} else {
		b.WriteString("Format: raw image copy (no filesystem created)\n")
		fmt.Fprintf(&b, "Bytes:  %s (raw copy to start of device)\n", notwoe.FormatBytes(p.winDeviceSize))
	}
	verifyWord := "off"
	if p.req.verify {
		verifyWord = "on"
	}
	fmt.Fprintf(&b, "Verify: %s (SHA-256 read-back)", verifyWord)
	if p.req.checkIntegrity {
		passes := p.req.integrityPasses
		if passes == 0 {
			passes = 1
		}
		fmt.Fprintf(&b, "\nFlash check: bad-block/integrity, %d pass(es) before writing (slow)", passes)
	}
	return b.String()
}

// execute opens the target (creating/resizing a disk image file if the
// plan says so) and performs the write. It closes the prepared source.
func (p *preparedWrite) execute(prog *notwoe.ProgressReporter) (string, error) {
	defer p.close()
	dev, err := notwoe.OpenBlockDevice(p.req.devicePath, !p.targetExists)
	if err != nil {
		return "", wrapPermission(p.req.devicePath, err)
	}
	defer dev.Close()
	if dev.IsRegular() && p.resizeTo > 0 && p.resizeTo != dev.Size() {
		if err := dev.ResizeRegular(p.resizeTo); err != nil {
			return "", fmt.Errorf("resizing %s: %w", p.req.devicePath, err)
		}
	}
	if p.mode == "windows" {
		if dev.Size() != p.winDeviceSize {
			if _, err := notwoe.ComputeWindowsLayout(p.src, dev.Size(), p.winOpts); err != nil {
				return "", err
			}
		}
		p.winOpts.Progress = prog
		res, err := notwoe.WriteWindowsImage(p.src, dev, p.winOpts)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Done. Wrote Windows image to %s (%s).\n", p.req.devicePath, res.PartitionStyle)
		for _, part := range res.Partitions {
			var name string
			if res.PartitionStyle == "gpt" {
				name = fmt.Sprintf("%s (%s)", part.Name, part.TypeGUID.String())
			} else {
				name = fmt.Sprintf("%s (type 0x%02x)", part.Name, part.TypeByte)
			}
			fmt.Fprintf(&b, "Partition %d: %s, %s at LBA %d\n", part.Number, name, notwoe.FormatBytes(int64(part.SectorCount)*512), part.StartSector)
		}
		if res.InstallSplitParts > 1 {
			fmt.Fprintf(&b, "Install image: %s split into %d parts\n", res.InstallImage, res.InstallSplitParts)
		} else if res.InstallImage != "" && res.InstallSHA256 != "" {
			fmt.Fprintf(&b, "Install image: %s sha256:%s\n", res.InstallImage, res.InstallSHA256)
		} else if res.InstallImage != "" {
			fmt.Fprintf(&b, "Install image: %s (not hashed: verification off)\n", res.InstallImage)
		}
		if res.Verified {
			b.WriteString("Verification: SHA-256 read-back OK")
		}
		if res.IntegrityChecked {
			fmt.Fprintf(&b, "\nFlash integrity: OK (%s checked, %d pass(es))", notwoe.FormatBytes(res.IntegrityBytes), res.IntegrityPasses)
		}
		return b.String(), nil
	}
	res, err := notwoe.WriteDDImage(p.req.imagePath, dev, notwoe.DDOptions{Verify: p.req.verify, Progress: prog})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Done. Wrote %s to %s (DD mode).\n", notwoe.FormatBytes(res.BytesWritten), p.req.devicePath)
	fmt.Fprintf(&b, "Source SHA-256: %s\n", res.SourceSHA256)
	if res.Verified {
		fmt.Fprintf(&b, "Device SHA-256: %s (verified)", res.DeviceSHA256)
	}
	if res.IntegrityChecked {
		fmt.Fprintf(&b, "\nFlash integrity: OK (%s checked, %d pass(es))", notwoe.FormatBytes(res.IntegrityBytes), res.IntegrityPasses)
	}
	return b.String(), nil
}
