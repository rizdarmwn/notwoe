package main

import (
	"fmt"
	"io"
	"os"

	"github.com/rizdarmwn/notwoe"
)

// notwoe — cross-platform ISO writer (CLI).
//
// Modes:
//   dd      raw sector copy (like Caligula), with SHA-256 verification
//   windows partitioned: GPT/MBR + FAT32 EFI system partition + exFAT data
//           partition containing the full Windows installation image

const usageText = `notwoe - ISO writer (cross-platform, CLI)

Usage:
  notwoe <command> [flags]

Commands:
  list                 List block devices
  info <image>         Inspect an ISO/UDF image
  write                Write an image to a device
  check                Bad-block/flash-integrity check of a device (destructive)
  repair               Rewrite a device's EFI System Partition from an image
  version              Print version
  check-update         Check GitHub for the latest stable release

Write flags:
  --image <path>        Source ISO/image (required)
  --device <path>       Target device or disk-image file (required)
  --mode auto|dd|windows
                        auto (default): windows mode for Windows install
                        ISOs, DD otherwise. dd = raw copy. windows =
                        partitioned USB (UEFI).
  --partition-style gpt|mbr
                        Partition table for windows mode (default gpt)
  --data-format exfat|fat32
                        Data partition format in windows mode (default
                        exfat; fat32 cannot hold files over 4 GiB)
  --label <text>       Volume label (default: from ISO volume id)
  --esp-size <size>     EFI system partition size e.g. 512MiB (auto by default)
  --esp-cluster-size <size>
                        ESP FAT32 cluster size e.g. 4KiB (auto by default)
  --data-cluster-size <size>
                        Data partition cluster size e.g. 32KiB (auto)
  --device-size <size>  Size for a new/empty disk-image file (windows mode)
  --yes                 Skip the confirmation prompt
  --force               Allow mounted devices, resizing an existing disk
                        image file, and (windows mode) non-Windows images
  --force-system-disk   Allow writing to the disk containing '/'
  --skip-verify         Skip SHA-256 read-back verification
  --check-flash         Run a bad-block/flash-integrity check of the whole
                        device before writing (slow; overwrites the device,
                        then the image is written)
  --integrity-passes N  Flash check passes (default 1, max 8)

Examples:
  notwoe list
  notwoe info ubuntu.iso --files
  notwoe write --image ubuntu.iso --device /dev/sdb --mode dd
  notwoe write --image Win11.iso --device /dev/sdb --mode windows --yes
  notwoe write --image Win11.iso --device disk.img --mode windows --device-size 16GiB
  notwoe write --image ubuntu.iso --device /dev/sdb --device /dev/sdc --mode dd --yes

Run 'notwoe <command> --help' for command flags.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "notwoe %s\n", notwoe.Version)
		return 0
	case "list", "ls", "devices":
		return runList(args[1:], stdout, stderr)
	case "check-update", "update-check":
		return runCheckUpdate(args[1:], stdout, stderr)
	case "info":
		return runInfo(args[1:], stdout, stderr)
	case "check":
		return runCheck(args[1:], stdin, stdout, stderr)
	case "repair":
		return runRepair(args[1:], stdin, stdout, stderr)
	case "write":
		return runWrite(args[1:], stdin, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "notwoe: unknown command %q\n\n%s", args[0], usageText)
		return 2
	}
}
