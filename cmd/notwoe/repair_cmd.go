package main

import (
	"fmt"
	"io"
	"os"

	"github.com/rizdarmwn/notwoe"
)

const repairUsage = `Usage: notwoe repair --image <iso> --device <dev> [flags]
Rewrites the EFI System Partition on the device from the image; other
partitions are left untouched.
`

func runRepair(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var image, device, label, espClusterStr, bootMode string
	var force, forceSystem, yes, skipVerify bool
	fs := newFlagSet("repair", stderr, repairUsage)
	fs.StringVar(&image, "image", "", "source ISO/UDF image path")
	fs.StringVar(&image, "i", "", "source ISO/UDF image path")
	fs.StringVar(&device, "device", "", "target block device or disk-image file")
	fs.StringVar(&device, "d", "", "target block device or disk-image file")
	fs.StringVar(&label, "label", "", "ESP volume label (default: existing partition name or ISO volume id)")
	fs.StringVar(&espClusterStr, "esp-cluster-size", "", "ESP FAT32 cluster size, e.g. 4KiB (auto by default)")
	fs.StringVar(&bootMode, "boot-mode", "", "uefi|legacy (default: auto-detect from the partition table)")
	fs.BoolVar(&force, "force", false, "allow mounted devices and forced repair from non-Windows images")
	fs.BoolVar(&forceSystem, "force-system-disk", false, "allow repairing the disk containing '/'")
	fs.BoolVar(&yes, "yes", false, "skip confirmation prompt")
	fs.BoolVar(&yes, "y", false, "skip confirmation prompt")
	fs.BoolVar(&skipVerify, "skip-verify", false, "skip SHA-256 read-back verification")
	if helpRequested(args) {
		return printFlagHelp(fs, stdout)
	}
	if err := parseFlagSet(fs, args); err != nil {
		return parseErrCode(err)
	}
	if image == "" || device == "" {
		fmt.Fprintln(stderr, "notwoe: --image and --device are required")
		fs.Usage()
		return 2
	}
	var espClusterSize int64
	if espClusterStr != "" {
		v, err := notwoe.ParseSize(espClusterStr)
		if err != nil || v <= 0 {
			fmt.Fprint(stderr, invalidSizeError("--esp-cluster-size", espClusterStr))
			return 2
		}
		espClusterSize = v
	}

	srcInfo, err := os.Stat(image)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: image: %v\n", err)
		return 1
	}
	if srcInfo.IsDir() {
		fmt.Fprintf(stderr, "notwoe: image %s is a directory\n", image)
		return 1
	}
	tInfo, err := os.Stat(device)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: device: %v\n", err)
		return 1
	}
	if tInfo.IsDir() {
		fmt.Fprintf(stderr, "notwoe: device %s is a directory\n", device)
		return 1
	}
	if notwoe.IsCharDeviceInfo(tInfo) {
		fmt.Fprintf(stderr, "notwoe: refusing to repair character device %s\n", device)
		return 1
	}
	isBlock := notwoe.IsBlockDeviceInfo(tInfo)
	if !isBlock && !tInfo.Mode().IsRegular() {
		fmt.Fprintf(stderr, "notwoe: device %s is not a regular file or block device\n", device)
		return 1
	}
	if notwoe.SamePathFile(image, device) {
		fmt.Fprintf(stderr, "notwoe: image and device are the same file (%s) — refusing\n", device)
		return 1
	}
	if isBlock {
		if err := notwoe.CheckDeviceSafety(device, false, force, forceSystem); err != nil {
			fmt.Fprintf(stderr, "notwoe: %v\n", err)
			return 1
		}
		if err := checkPhysicalWritable(device); err != nil {
			fmt.Fprintf(stderr, "notwoe: cannot open %s for writing: %v\n", device, err)
			printPermissionHint(stderr, err, "repair", args)
			return 1
		}
	}

	src, err := notwoe.OpenSource(image)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		return 1
	}
	defer src.Close()

	fmt.Fprintf(stdout, "notwoe repair\n")
	fmt.Fprintf(stdout, "  Image:  %s (%s)\n", image, notwoe.FormatBytes(srcInfo.Size()))
	fmt.Fprintf(stdout, "  Device: %s\n", device)
	fmt.Fprintln(stdout, "  WARNING: THE EFI SYSTEM PARTITION ON THE DEVICE WILL BE REWRITTEN. Other partitions are left untouched.")
	fmt.Fprintf(stdout, "  Verify: %v (SHA-256 read-back)\n", !skipVerify)
	if !yes {
		if !confirmOverwrite(stdin, stderr) {
			return 1
		}
	}

	dev, err := notwoe.OpenBlockDevice(device, false)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		printPermissionHint(stderr, err, "repair", args)
		return 1
	}
	defer dev.Close()

	tty := false
	if ef, ok := stderr.(*os.File); ok {
		tty = notwoe.IsTerminalFile(ef)
	}
	prog := notwoe.NewProgress(stderr, tty, 0)
	result, err := notwoe.RepairBootloader(src, dev, notwoe.WindowsOptions{
		BootMode:       bootMode,
		Label:          label,
		ESPClusterSize: espClusterSize,
		Force:          force,
		Verify:         !skipVerify,
		Progress:       prog,
		VolumeID:       notwoe.RandomVolumeID(),
	})
	prog.Finish()
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "\n%s\n", result)
	return 0
}
