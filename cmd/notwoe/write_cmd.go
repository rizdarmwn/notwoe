package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/rizdarmwn/notwoe"
)

const writeUsage = `Usage: notwoe write --image <iso> --device <dev> [--device <dev> ...] [--mode auto|dd|windows] [flags]
       Repeat --device to write the same image to several devices in one
       session (bulk): every device is preflighted before anything is
       written, then confirmed once and written in order.
`

type writeFlags struct {
	image, mode, partitionStyle, dataFormat, label  string
	devices                                         deviceList
	device                                          string
	layout, bootMode                                string
	espSizeStr, deviceSizeStr                       string
	espClusterStr, dataClusterStr, splitPartSizeStr string
	force, forceSystem, yes, skipVerify             bool
	allowNonWindows                                 bool
	checkFlash                                      bool
	integrityPasses                                 int
	origArgs                                        []string // as typed, for the sudo re-run hint
}

func runWrite(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var fl writeFlags
	fl.origArgs = args
	fs := newFlagSet("write", stderr, writeUsage)
	fs.StringVar(&fl.image, "image", "", "source ISO/image path")
	fs.StringVar(&fl.image, "i", "", "source ISO/image path")
	fs.Var(&fl.devices, "device", "target block device or disk image file (repeatable for bulk write)")
	fs.Var(&fl.devices, "d", "target block device or disk image file (repeatable for bulk write)")
	fs.StringVar(&fl.mode, "mode", "auto", "auto|dd|windows")
	fs.StringVar(&fl.layout, "layout", "standard", "standard|single-fat32 (windows mode)")
	fs.StringVar(&fl.bootMode, "boot-mode", "uefi", "uefi|legacy BIOS boot (windows mode; legacy requires --partition-style mbr)")
	fs.StringVar(&fl.partitionStyle, "partition-style", "gpt", "gpt|mbr (windows mode)")
	fs.StringVar(&fl.dataFormat, "data-format", "", "exfat (default)|fat32 data partition format (windows mode)")
	fs.StringVar(&fl.partitionStyle, "partition", "gpt", "gpt|mbr (windows mode)")
	fs.StringVar(&fl.splitPartSizeStr, "split-part-size", "", "max install.swm part size in single-fat32 layout, e.g. 3800MiB (default: FAT32 4GiB-1)")
	fs.StringVar(&fl.label, "label", "", "volume label")
	fs.StringVar(&fl.espSizeStr, "esp-size", "", "EFI system partition size, e.g. 512MiB")
	fs.StringVar(&fl.espClusterStr, "esp-cluster-size", "", "ESP FAT32 cluster size, e.g. 4KiB (auto by default)")
	fs.StringVar(&fl.dataClusterStr, "data-cluster-size", "", "data partition cluster size, e.g. 32KiB (auto by default)")
	fs.StringVar(&fl.deviceSizeStr, "device-size", "", "size for a new/empty disk image file, e.g. 16GiB")
	fs.BoolVar(&fl.force, "force", false, "allow mounted devices / resizing / non-Windows images")
	fs.BoolVar(&fl.forceSystem, "force-system-disk", false, "allow overwriting the system disk")
	fs.BoolVar(&fl.yes, "yes", false, "skip confirmation prompt")
	fs.BoolVar(&fl.yes, "y", false, "skip confirmation prompt")
	fs.BoolVar(&fl.skipVerify, "skip-verify", false, "skip SHA-256 verification")
	fs.BoolVar(&fl.allowNonWindows, "allow-non-windows", false, "windows mode: allow images that are not Windows install media")
	fs.BoolVar(&fl.checkFlash, "check-flash", false, "run bad-block/flash-integrity check of the whole device before writing (slow, destructive)")
	fs.IntVar(&fl.integrityPasses, "integrity-passes", 1, "flash integrity check passes (1-8, with --check-flash)")
	if helpRequested(args) {
		return printFlagHelp(fs, stdout)
	}
	if err := parseFlagSet(fs, args); err != nil {
		return parseErrCode(err)
	}
	if fl.integrityPasses < 1 || fl.integrityPasses > 8 {
		fmt.Fprintf(stderr, "notwoe: invalid --integrity-passes %d (want 1-8)\n", fl.integrityPasses)
		return 2
	}
	if fl.image == "" || len(fl.devices) == 0 {
		fmt.Fprintln(stderr, "notwoe: --image and --device are required")
		fs.Usage()
		return 2
	}
	mode := strings.ToLower(fl.mode)
	if mode != "auto" && mode != "dd" && mode != "windows" {
		fmt.Fprintf(stderr, "notwoe: invalid --mode %q (want auto, dd or windows)\n", fl.mode)
		return 2
	}
	var espSize, deviceSizeFlag int64
	if fl.espSizeStr != "" {
		v, err := notwoe.ParseSize(fl.espSizeStr)
		if err != nil || v <= 0 {
			fmt.Fprint(stderr, invalidSizeError("--esp-size", fl.espSizeStr))
			return 2
		}
		espSize = v
	}
	var espClusterSize, dataClusterSize int64
	if fl.espClusterStr != "" {
		v, err := notwoe.ParseSize(fl.espClusterStr)
		if err != nil || v <= 0 {
			fmt.Fprint(stderr, invalidSizeError("--esp-cluster-size", fl.espClusterStr))
			return 2
		}
		espClusterSize = v
	}
	if fl.dataClusterStr != "" {
		v, err := notwoe.ParseSize(fl.dataClusterStr)
		if err != nil || v <= 0 {
			fmt.Fprint(stderr, invalidSizeError("--data-cluster-size", fl.dataClusterStr))
			return 2
		}
		dataClusterSize = v
	}
	if fl.deviceSizeStr != "" {
		v, err := notwoe.ParseSize(fl.deviceSizeStr)
		if err != nil || v <= 0 {
			fmt.Fprint(stderr, invalidSizeError("--device-size", fl.deviceSizeStr))
			return 2
		}
		deviceSizeFlag = v
	}
	var splitPartSize int64
	if fl.splitPartSizeStr != "" {
		v, err := notwoe.ParseSize(fl.splitPartSizeStr)
		if err != nil || v <= 0 {
			fmt.Fprint(stderr, invalidSizeError("--split-part-size", fl.splitPartSizeStr))
			return 2
		}
		splitPartSize = v
	}

	sizes := parsedSizes{espSize: espSize, deviceSize: deviceSizeFlag, espClusterSize: espClusterSize, dataClusterSize: dataClusterSize, splitPartSize: splitPartSize}
	// Dedupe devices, preserving order.
	seen := make(map[string]bool, len(fl.devices))
	devices := fl.devices[:0]
	for _, d := range fl.devices {
		if seen[d] {
			fmt.Fprintf(stderr, "notwoe: duplicate device ignored: %s\n", d)
			continue
		}
		seen[d] = true
		devices = append(devices, d)
	}
	if len(devices) == 1 {
		fl.device = devices[0]
		return runWriteOne(fl, sizes, stdin, stdout, stderr, phaseFull, false)
	}
	fmt.Fprintf(stdout, "notwoe write (bulk)\n")
	fmt.Fprintf(stdout, "  Image:   %s\n", fl.image)
	fmt.Fprintf(stdout, "  Devices (%d):\n", len(devices))
	for _, d := range devices {
		fmt.Fprintf(stdout, "    %s\n", d)
	}
	// Preflight every device before anything is written or confirmed,
	// mirroring the GUI batch contract. Each preflight prints that
	// device's summary, which together form the confirmation detail.
	failed := 0
	for _, dev := range devices {
		fl.device = dev
		if runWriteOne(fl, sizes, stdin, stdout, stderr, phasePreflight, true) != 0 {
			failed++
		}
	}
	if failed > 0 {
		fmt.Fprintf(stderr, "notwoe: bulk write stopped before writing anything: %d of %d devices failed preflight (see above)\n", failed, len(devices))
		return 1
	}
	if !fl.yes {
		fmt.Fprintln(stdout, "  WARNING: all data on every listed device will be overwritten.")
		if !confirmOverwrite(stdin, stderr) {
			return 1
		}
	}
	succeeded := 0
	for _, dev := range devices {
		fl.device = dev
		if runWriteOne(fl, sizes, stdin, stdout, stderr, phaseWrite, true) == 0 {
			succeeded++
			fmt.Fprintf(stdout, "✓ %s — done\n", dev)
		} else {
			fmt.Fprintf(stdout, "✗ %s — failed (see above)\n", dev)
		}
	}
	fmt.Fprintf(stdout, "Bulk write: %d of %d devices succeeded.\n", succeeded, len(devices))
	if succeeded == len(devices) {
		return 0
	}
	return 1
}

// checkNewFileParent verifies a new disk-image file can be created in its
// parent folder, before any confirmation prompt. Creating and removing a
// probe file is the portable writability test (permission bits lie under
// ACLs, ownership and mount flags).
func checkNewFileParent(path string) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".notwoe-probe-*")
	if err != nil {
		return fmt.Errorf("notwoe: cannot create device file %s: %v (choose a path in an existing, writable folder)", path, err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// deviceList collects repeated --device flags for bulk writes.
type deviceList []string

func (d *deviceList) String() string { return strings.Join(*d, ",") }
func (d *deviceList) Set(v string) error {
	*d = append(*d, v)
	return nil
}

type parsedSizes struct {
	espSize, deviceSize             int64
	espClusterSize, dataClusterSize int64
	splitPartSize                   int64
}

// runWriteOne performs one device write (preflight through write).
// skipConfirm skips the prompt (bulk mode prompts once for all).
type writePhase int

const (
	phaseFull writePhase = iota
	phasePreflight
	phaseWrite
)

func runWriteOne(fl writeFlags, sz parsedSizes, stdin io.Reader, stdout, stderr io.Writer, phase writePhase, skipConfirm bool) int {
	mode := strings.ToLower(fl.mode)
	// --- source preflight ---
	srcInfo, err := os.Stat(fl.image)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: image: %v\n", err)
		return 1
	}
	if srcInfo.IsDir() {
		fmt.Fprintf(stderr, "notwoe: image %s is a directory\n", fl.image)
		return 1
	}

	// --- target preflight (no writes yet) ---
	tInfo, tErr := os.Stat(fl.device)
	targetExists := tErr == nil
	if targetExists && tInfo.IsDir() {
		fmt.Fprintf(stderr, "notwoe: device %s is a directory\n", fl.device)
		return 1
	}
	if targetExists && notwoe.IsCharDeviceInfo(tInfo) {
		fmt.Fprintf(stderr, "notwoe: refusing to write to character device %s\n", fl.device)
		return 1
	}
	isBlock := targetExists && notwoe.IsBlockDeviceInfo(tInfo)
	isRegular := !targetExists || tInfo.Mode().IsRegular()
	if targetExists && !isBlock && !tInfo.Mode().IsRegular() {
		fmt.Fprintf(stderr, "notwoe: device %s is not a regular file or block device\n", fl.device)
		return 1
	}
	if targetExists && notwoe.SamePathFile(fl.image, fl.device) {
		fmt.Fprintf(stderr, "notwoe: image and device are the same file (%s) — refusing", fl.device)
		return 1
	}
	if !targetExists {
		// Fail before the confirmation prompt (not after the user typed
		// YES) when the new disk-image file cannot even be created:
		// a missing or unwritable parent folder is the usual cause.
		if err := checkNewFileParent(fl.device); err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
	}
	var prelimSize int64
	if targetExists {
		if isRegular {
			prelimSize = tInfo.Size()
		} else {
			sz, err := notwoe.ProbeDeviceSize(fl.device)
			if err != nil {
				fmt.Fprintf(stderr, "notwoe: cannot determine size of %s: %v\n", fl.device, err)
				printPermissionHint(stderr, err, "write", fl.origArgs)
				return 1
			}
			prelimSize = sz
		}
	}

	// --- resolve mode ---
	resolved := mode
	var src *notwoe.Source
	resolvedWindows := false
	if mode == "windows" || mode == "auto" {
		s, oerr := notwoe.OpenSource(fl.image)
		if oerr != nil {
			if mode == "auto" {
				// Not a readable ISO/UDF filesystem image: DD raw copy
				// (e.g. a raw .img) is the Caligula behaviour.
				resolved = "dd"
			} else {
				fmt.Fprintf(stderr, "notwoe: %v\n", oerr)
				return 1
			}
		} else if mode == "windows" {
			src = s
			resolvedWindows = true
			resolved = "windows"
		} else if s.Info().Windows.IsWindows {
			src = s
			resolvedWindows = true
			resolved = "windows"
		} else {
			// auto + non-Windows ISO => DD mode.
			s.Close()
			resolved = "dd"
		}
	}
	if src != nil {
		defer src.Close()
	}

	verify := !fl.skipVerify
	winOpts := notwoe.WindowsOptions{
		Layout:          fl.layout,
		BootMode:        fl.bootMode,
		PartitionStyle:  fl.partitionStyle,
		DataFormat:      fl.dataFormat,
		ESPClusterSize:  sz.espClusterSize,
		DataClusterSize: sz.dataClusterSize,
		SplitPartSize:   sz.splitPartSize,
		Label:           fl.label,
		ESPSize:         sz.espSize,
		Force:           fl.force || fl.allowNonWindows,
		Verify:          verify,
		CheckIntegrity:  fl.checkFlash,
		IntegrityPasses: fl.integrityPasses,
		VolumeID:        notwoe.RandomVolumeID(),
	}
	var layout *notwoe.WindowsLayout
	var resizeTo int64
	var winDeviceSize int64

	if resolvedWindows {
		// Determine device size for layout.
		switch {
		case isBlock:
			if sz.deviceSize > 0 {
				fmt.Fprintln(stderr, "notwoe: --device-size does not apply to block devices")
				return 2
			}
			winDeviceSize = prelimSize
		case isRegular && targetExists && prelimSize > 0:
			if sz.deviceSize > 0 && sz.deviceSize != prelimSize {
				if sz.deviceSize > prelimSize && fl.force {
					winDeviceSize = sz.deviceSize
					resizeTo = sz.deviceSize
				} else {
					fmt.Fprintf(stderr, "notwoe: --device-size %s differs from existing file size %s (pass --force to resize up)\n", notwoe.FormatBytes(sz.deviceSize), notwoe.FormatBytes(prelimSize))
					return 1
				}
			} else {
				winDeviceSize = prelimSize
			}
		case isRegular && sz.deviceSize > 0:
			winDeviceSize = sz.deviceSize
			resizeTo = sz.deviceSize
		default:
			fmt.Fprintln(stderr, "notwoe: windows mode needs a sized target: pre-create the disk image file at the desired size, or pass --device-size")
			return 1
		}
		l, err := notwoe.ComputeWindowsLayout(src, winDeviceSize, winOpts)
		if err != nil {
			fmt.Fprintf(stderr, "notwoe: %v\n", err)
			return 1
		}
		layout = l
	} else {
		// DD mode sizing.
		var ddSize int64
		if srcInfo.Mode().IsRegular() {
			ddSize = srcInfo.Size()
		} else {
			sz, err := notwoe.ProbeDeviceSize(fl.image)
			if err != nil {
				fmt.Fprintf(stderr, "notwoe: cannot determine image size: %v\n", err)
				return 1
			}
			ddSize = sz
		}
		switch {
		case isBlock:
			if sz.deviceSize > 0 {
				fmt.Fprintln(stderr, "notwoe: --device-size does not apply to block devices")
				return 2
			}
			if ddSize > prelimSize {
				fmt.Fprintf(stderr, "notwoe: image (%s) is larger than device %s (%s)\n", notwoe.FormatBytes(ddSize), fl.device, notwoe.FormatBytes(prelimSize))
				return 1
			}
		case isRegular && targetExists && prelimSize >= ddSize && prelimSize > 0:
			if sz.deviceSize > 0 && sz.deviceSize != prelimSize {
				fmt.Fprintf(stderr, "notwoe: --device-size %s differs from existing file size %s\n", notwoe.FormatBytes(sz.deviceSize), notwoe.FormatBytes(prelimSize))
				return 1
			}
		case isRegular && sz.deviceSize > 0:
			if sz.deviceSize < ddSize {
				fmt.Fprintf(stderr, "notwoe: --device-size %s is smaller than the image (%s)\n", notwoe.FormatBytes(sz.deviceSize), notwoe.FormatBytes(ddSize))
				return 1
			}
			resizeTo = sz.deviceSize
		case isRegular:
			if targetExists && prelimSize > 0 && !fl.force {
				fmt.Fprintf(stderr, "notwoe: disk image file %s (%s) is smaller than the image (%s); pass --force to resize it\n", fl.device, notwoe.FormatBytes(prelimSize), notwoe.FormatBytes(ddSize))
				return 1
			}
			resizeTo = ddSize
		}
		winDeviceSize = ddSize
	}

	// --- mounted / system-disk safety ---
	if isBlock {
		if err := notwoe.CheckDeviceSafety(fl.device, false, fl.force, fl.forceSystem); err != nil {
			fmt.Fprintf(stderr, "notwoe: %v\n", err)
			return 1
		}
		if err := checkPhysicalWritable(fl.device); err != nil {
			fmt.Fprintf(stderr, "notwoe: cannot open %s for writing: %v\n", fl.device, err)
			printPermissionHint(stderr, err, "write", fl.origArgs)
			return 1
		}
	}

	if phase != phaseWrite {
		// --- confirmation summary ---
		fmt.Fprintf(stdout, "notwoe write\n")
		fmt.Fprintf(stdout, "  Image:  %s (%s)\n", fl.image, notwoe.FormatBytes(srcInfo.Size()))
		fmt.Fprintf(stdout, "  Device: %s%s\n", fl.device, map[bool]string{true: " (new disk image file)", false: ""}[!targetExists])
		fmt.Fprintf(stdout, "  Mode:   %s\n", resolved)
		if resolvedWindows {
			if layout.Layout == "single-fat32" {
				fmt.Fprintf(stdout, "  Partitions: %s, single FAT32 %s (device %s)\n", layout.Style, notwoe.FormatBytes(int64(layout.DataSectors)*512), notwoe.FormatBytes(winDeviceSize))
				if layout.InstallSplitParts > 1 {
					fmt.Fprintf(stdout, "  Install:  %s split into %d parts (max %s each)\n", layout.InstallImage, layout.InstallSplitParts, notwoe.FormatBytes(layout.SplitPartSize))
				}
			} else {
				fmt.Fprintf(stdout, "  Partitions: %s, ESP %s + data %s (device %s)\n", layout.Style, notwoe.FormatBytes(layout.ESPSizeBytes), notwoe.FormatBytes(int64(layout.DataSectors)*512), notwoe.FormatBytes(winDeviceSize))
			}
			if layout.BootMode == "legacy" {
				fmt.Fprintln(stdout, "  Boot:   legacy BIOS (MBR/VBR boot code installed)")
			}
			fmt.Fprintf(stdout, "  Label:  %s\n", layout.Label)
			if !src.Info().Windows.IsWindows {
				fmt.Fprintln(stdout, "  WARNING: image was not detected as a Windows installation medium (forced)")
			}
		} else {
			fmt.Fprintf(stdout, "  Bytes:  %s (raw copy to start of device)\n", notwoe.FormatBytes(winDeviceSize))
		}
		fmt.Fprintf(stdout, "  Verify: %v (SHA-256 read-back)\n", verify)
		if fl.checkFlash {
			fmt.Fprintf(stdout, "  Flash check: bad-block/integrity, %d pass(es) before writing (slow)\n", fl.integrityPasses)
		}
		fmt.Fprintln(stdout, "  WARNING: all data on the target device will be overwritten.")
	}
	if phase == phasePreflight {
		return 0
	}
	if !fl.yes && !skipConfirm {
		if !confirmOverwrite(stdin, stderr) {
			return 1
		}
	}

	// --- open target ---
	dev, err := notwoe.OpenBlockDevice(fl.device, !targetExists)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		printPermissionHint(stderr, err, "write", fl.origArgs)
		return 1
	}
	defer dev.Close()
	if dev.IsRegular() && resizeTo > 0 && resizeTo != dev.Size() {
		if err := dev.ResizeRegular(resizeTo); err != nil {
			fmt.Fprintf(stderr, "notwoe: resizing %s: %v\n", fl.device, err)
			return 1
		}
	}
	tty := false
	if ef, ok := stderr.(*os.File); ok {
		tty = notwoe.IsTerminalFile(ef)
	}
	prog := notwoe.NewProgress(stderr, tty, 0)

	if resolvedWindows {
		// Re-validate the layout against the authoritative opened size.
		// notwoe.WriteWindowsImage recomputes its own plan; this preflight fails
		// early with a clear error if the probed size was wrong.
		if dev.Size() != winDeviceSize {
			if _, err := notwoe.ComputeWindowsLayout(src, dev.Size(), winOpts); err != nil {
				fmt.Fprintf(stderr, "notwoe: %v\n", err)
				return 1
			}
		}
		winOpts.Progress = prog
		res, err := notwoe.WriteWindowsImage(src, dev, winOpts)
		prog.Finish()
		if err != nil {
			fmt.Fprintf(stderr, "notwoe: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "\nDone. Wrote %s image to %s in windows mode (%s).\n", notwoe.FormatBytes(res.DataBytes), fl.device, res.PartitionStyle)
		for _, p := range res.Partitions {
			var tname string
			if res.PartitionStyle == "gpt" {
				tname = fmt.Sprintf("%s (%s)", p.Name, p.TypeGUID.String())
			} else {
				tname = fmt.Sprintf("%s (type 0x%02x)", p.Name, p.TypeByte)
			}
			fmt.Fprintf(stdout, "  Partition %d: %s, %s at LBA %d\n", p.Number, tname, notwoe.FormatBytes(int64(p.SectorCount)*512), p.StartSector)
		}
		if res.InstallSplitParts > 1 {
			fmt.Fprintf(stdout, "  Install image: %s split into %d parts\n", res.InstallImage, res.InstallSplitParts)
		} else if res.InstallImage != "" && res.InstallSHA256 != "" {
			fmt.Fprintf(stdout, "  Install image: %s sha256:%s\n", res.InstallImage, res.InstallSHA256)
		} else if res.InstallImage != "" {
			fmt.Fprintf(stdout, "  Install image: %s (not hashed: verification off)\n", res.InstallImage)
		}
		if res.Verified {
			fmt.Fprintln(stdout, "  Verification: SHA-256 read-back OK")
		}
		if res.IntegrityChecked {
			fmt.Fprintf(stdout, "  Flash integrity: OK (%s checked, %d pass(es))\n", notwoe.FormatBytes(res.IntegrityBytes), res.IntegrityPasses)
		}
		return 0
	}

	res, err := notwoe.WriteDDImage(fl.image, dev, notwoe.DDOptions{Verify: verify, Progress: prog, CheckIntegrity: fl.checkFlash, IntegrityPasses: fl.integrityPasses})
	prog.Finish()
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "\nDone. Wrote %s to %s (DD mode).\n", notwoe.FormatBytes(res.BytesWritten), fl.device)
	fmt.Fprintf(stdout, "  Source SHA-256: %s\n", res.SourceSHA256)
	if res.Verified {
		fmt.Fprintf(stdout, "  Device SHA-256: %s (verified)\n", res.DeviceSHA256)
	}
	if res.IntegrityChecked {
		fmt.Fprintf(stdout, "  Flash integrity: OK (%s checked, %d pass(es))\n", notwoe.FormatBytes(res.IntegrityBytes), res.IntegrityPasses)
	}
	return 0
}
