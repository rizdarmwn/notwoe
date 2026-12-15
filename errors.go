package notwoe

import "fmt"

// Structured errors for the failures users can act on. Their Error()
// strings are the historical English messages (the CLI prints them
// unchanged); the GUI maps the typed values to localized messages at
// its boundary (see mapLibError in cmd/notwoe-gui).

// DeviceTooSmallError reports a device too small for any layout.
type DeviceTooSmallError struct{ Size int64 }

func (e *DeviceTooSmallError) Error() string {
	return fmt.Sprintf("device too small (%s)", FormatBytes(e.Size))
}

// LayoutTooSmallError reports a device too small for the chosen
// Windows layout. Single selects the single-FAT32 wording; otherwise
// Needed is ESP+data required, with ESPSize/DataSize broken out.
type LayoutTooSmallError struct {
	Single   bool
	Needed   int64
	Size     int64
	ESPSize  int64
	DataSize int64
}

func (e *LayoutTooSmallError) Error() string {
	if e.Single {
		return fmt.Sprintf("device too small: the single-FAT32 layout needs at least %s but device is %s", FormatBytes(e.Needed), FormatBytes(e.Size))
	}
	return fmt.Sprintf("device too small: Windows mode needs at least %s (ESP %s + data %s) but device is %s",
		FormatBytes(e.Needed), FormatBytes(e.ESPSize), FormatBytes(e.DataSize), FormatBytes(e.Size))
}

// ESPTooSmallError reports an explicit ESP size below the contents.
type ESPTooSmallError struct{ ESPSize, Needed int64 }

func (e *ESPTooSmallError) Error() string {
	return fmt.Sprintf("--esp-size %s is too small: ESP contents need at least %s", FormatBytes(e.ESPSize), FormatBytes(e.Needed))
}

// NotWindowsImageError reports a source that is not detected as a
// Windows installation medium. Repair selects the repair wording.
type NotWindowsImageError struct {
	InstallImage string
	UEFIBootFile string
	BootWIM      string
	Repair       bool
}

func (e *NotWindowsImageError) Error() string {
	if e.Repair {
		return fmt.Sprintf("image does not look like a Windows installation medium (install image: %q, UEFI boot file: %q, boot.wim: %q); pass --force to override", e.InstallImage, e.UEFIBootFile, e.BootWIM)
	}
	return fmt.Sprintf("image does not look like a Windows installation medium (install image: %q, UEFI boot file: %q, boot.wim: %q); pass --force to override, or use --mode dd", e.InstallImage, e.UEFIBootFile, e.BootWIM)
}

// NoUEFIBootFilesError reports an image without EFI boot files.
type NoUEFIBootFilesError struct{ Repair bool }

func (e *NoUEFIBootFilesError) Error() string {
	if e.Repair {
		return "no UEFI boot files (efi/) found in image; cannot repair a bootloader from it (use --mode dd to write the image raw)"
	}
	return "no UEFI boot files (efi/) found in image; cannot create a bootable Windows USB in windows mode (use --mode dd)"
}

// LegacyNeedsMBRError reports legacy boot with a GPT table.
type LegacyNeedsMBRError struct{}

func (e *LegacyNeedsMBRError) Error() string {
	return "legacy BIOS boot requires an MBR partition table (use --partition-style mbr, or --boot-mode uefi with GPT)"
}

// DeviceTooLargeForMBRError reports an MBR table on a >2TiB device.
type DeviceTooLargeForMBRError struct{}

func (e *DeviceTooLargeForMBRError) Error() string {
	return "device larger than 2 TiB cannot use MBR; use --partition-style gpt"
}

// InvalidClusterSizeError reports a cluster size outside the valid
// range for its format.
type InvalidClusterSizeError struct {
	Size  int64
	ExFAT bool
}

func (e *InvalidClusterSizeError) Error() string {
	if e.ExFAT {
		return fmt.Sprintf("invalid exFAT cluster size %s (want a power of two between 512B and 32MiB)", FormatBytes(e.Size))
	}
	return fmt.Sprintf("invalid FAT32 cluster size %s (want a power of two between 512B and 64KiB)", FormatBytes(e.Size))
}

// InvalidOptionError reports an invalid option value. Kind is one of
// "dataformat", "dataformat-single", "layout", "bootmode", "partstyle".
type InvalidOptionError struct {
	Kind  string
	Value string
}

func (e *InvalidOptionError) Error() string {
	switch e.Kind {
	case "dataformat":
		return fmt.Sprintf("invalid data format %q (want exfat or fat32)", e.Value)
	case "dataformat-single":
		return fmt.Sprintf("invalid data format %q for the single-fat32 layout (the single partition is always FAT32)", e.Value)
	case "layout":
		return fmt.Sprintf("invalid layout %q (want standard or single-fat32)", e.Value)
	case "bootmode":
		return fmt.Sprintf("invalid boot mode %q (want uefi or legacy)", e.Value)
	case "partstyle":
		return fmt.Sprintf("invalid partition style %q (want gpt or mbr)", e.Value)
	default:
		return fmt.Sprintf("invalid %s %q", e.Kind, e.Value)
	}
}

// InvalidSplitPartSizeError reports a negative split part size.
type InvalidSplitPartSizeError struct{ Size int64 }

func (e *InvalidSplitPartSizeError) Error() string {
	return fmt.Sprintf("invalid split part size %s", FormatBytes(e.Size))
}

// SplitPartSizeExceedsError reports a split cap above FAT32's limit.
type SplitPartSizeExceedsError struct{ Size int64 }

func (e *SplitPartSizeExceedsError) Error() string {
	return fmt.Sprintf("split part size %s exceeds FAT32's maximum file size (%s)", FormatBytes(e.Size), FormatBytes(fat32MaxFileSize))
}

// SplitWIMPartTooLargeError reports a split part over FAT32's limit.
type SplitWIMPartTooLargeError struct {
	Path string
	Size int64
}

func (e *SplitWIMPartTooLargeError) Error() string {
	return fmt.Sprintf("split WIM part %s is %s, over FAT32's %s file limit; the single-FAT32 layout cannot store it (use the standard exFAT layout)", e.Path, FormatBytes(e.Size), FormatBytes(fat32MaxFileSize))
}

// InstallExceedsFAT32Error reports an unsplittable install image over
// FAT32's file limit.
type InstallExceedsFAT32Error struct {
	Path string
	Size int64
}

func (e *InstallExceedsFAT32Error) Error() string {
	return fmt.Sprintf("install image %s (%s) exceeds FAT32's file limit and is not a .wim/.esd file that can be split", e.Path, FormatBytes(e.Size))
}

// GPTTooSmallError reports a disk too small for a GPT.
type GPTTooSmallError struct{ Sectors uint64 }

func (e *GPTTooSmallError) Error() string {
	return fmt.Sprintf("disk too small for GPT (%d sectors)", e.Sectors)
}

// SystemDiskError reports writing to the disk containing '/'.
type SystemDiskError struct {
	Path   string
	Source string
}

func (e *SystemDiskError) Error() string {
	return fmt.Sprintf("%s contains the root filesystem (%s): refusing to overwrite the system disk (pass --force-system-disk only if you really mean it)", e.Path, e.Source)
}

// MountedDeviceError reports writing to a device with mounted
// partitions. Targets is the pre-joined target list.
type MountedDeviceError struct {
	Path    string
	Targets string
}

func (e *MountedDeviceError) Error() string {
	return fmt.Sprintf("%s has mounted partitions (%s): unmount it first or pass --force", e.Path, e.Targets)
}

// OpenDeviceError wraps a device open failure, with the administrator
// hint for physical targets.
type OpenDeviceError struct {
	Path           string
	Err            error
	PrivilegesHint bool
}

func (e *OpenDeviceError) Error() string {
	if e.PrivilegesHint {
		return fmt.Sprintf("opening %s: %v (writing to a physical disk usually requires administrator or root privileges; re-run with sudo on Linux/macOS, or from an elevated prompt on Windows)", e.Path, e.Err)
	}
	return fmt.Sprintf("opening %s: %v", e.Path, e.Err)
}

func (e *OpenDeviceError) Unwrap() error { return e.Err }

// ImageLargerThanDeviceError reports an image bigger than its target.
type ImageLargerThanDeviceError struct {
	ImageSize  int64
	DevicePath string
	DeviceSize int64
}

func (e *ImageLargerThanDeviceError) Error() string {
	return fmt.Sprintf("image (%s) is larger than device %s (%s)", FormatBytes(e.ImageSize), e.DevicePath, FormatBytes(e.DeviceSize))
}

// InvalidSourceSizeError reports a non-positive DD source size.
type InvalidSourceSizeError struct{ Size int64 }

func (e *InvalidSourceSizeError) Error() string {
	return fmt.Sprintf("invalid source size %d", e.Size)
}

// VerificationFailedError reports a read-back hash mismatch.
type VerificationFailedError struct {
	DeviceHash string
	SourceHash string
}

func (e *VerificationFailedError) Error() string {
	return fmt.Sprintf("verification failed: device SHA-256 %s != source SHA-256 %s", e.DeviceHash, e.SourceHash)
}

// ISOTooSmallError reports a file too small to be an ISO image.
type ISOTooSmallError struct{ Size int64 }

func (e *ISOTooSmallError) Error() string {
	return fmt.Sprintf("file too small to be an ISO image (%d bytes)", e.Size)
}

// NoISO9660Error reports a missing primary volume descriptor.
type NoISO9660Error struct{}

func (e *NoISO9660Error) Error() string {
	return "no ISO9660 Primary Volume Descriptor at sector 16"
}

// NoESPError reports a repair target without an EFI System Partition.
type NoESPError struct{ Path string }

func (e *NoESPError) Error() string {
	return fmt.Sprintf("no EFI System Partition found on %s (GPT ESP or MBR 0xEF partition required)", e.Path)
}

// SinglePartitionRepairError reports a single-partition repair target.
type SinglePartitionRepairError struct{ Path string }

func (e *SinglePartitionRepairError) Error() string {
	return fmt.Sprintf("refusing bootloader repair: %s has a single-partition layout, so its only partition also holds the install files. Rewriting it as an ESP would erase them. Rewrite the USB with notwoe instead", e.Path)
}

// ESPTooSmallForFilesError reports boot files that do not fit the ESP.
type ESPTooSmallForFilesError struct {
	Path  string
	ESP   int64
	Needs int64
}

func (e *ESPTooSmallForFilesError) Error() string {
	return fmt.Sprintf("EFI System Partition on %s is %s, but the boot files from this image need %s", e.Path, FormatBytes(e.ESP), FormatBytes(e.Needs))
}
