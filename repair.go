package notwoe

// Bootloader repair: rewrite a device's EFI System Partition from a
// Windows installation image, leaving the data partition untouched.
// This recovers USBs whose ESP was corrupted or deleted (wrong format,
// failed write) without rewriting the whole image.

import (
	"fmt"
	"strings"
)

// RepairBootloader rewrites the EFI System Partition on dev from src's
// boot files. opts.Force allows a source that is not detected as Windows
// media; opts.Verify (default off here unless set) re-reads the ESP and
// compares every file hash. It returns a human-readable summary.
func RepairBootloader(src *Source, dev *BlockDevice, opts WindowsOptions) (string, error) {
	win := src.info.Windows
	if !win.IsWindows && !opts.Force {
		return "", fmt.Errorf("image does not look like a Windows installation medium (install image: %q, UEFI boot file: %q, boot.wim: %q); pass --force to override", win.InstallImage, win.UEFIBootFile, win.BootWimFile)
	}
	espFiles := espFilesForWindows(src.Files())
	if len(espFiles) == 0 {
		return "", fmt.Errorf("no UEFI boot files (efi/) found in image; cannot repair a bootloader from it (use --mode dd to write the image raw)")
	}

	bootMode := strings.ToLower(strings.TrimSpace(opts.BootMode))
	switch bootMode {
	case "", "uefi", "legacy", "bios":
	default:
		return "", fmt.Errorf("invalid boot mode %q (want uefi or legacy)", opts.BootMode)
	}

	// Locate the existing ESP from the partition table.
	totalSectors := uint64(dev.Size()) / 512
	var espStart, espSectors uint64
	var espName string
	var partCount int
	legacyESP := false
	if parts, _, err := ReadGPT(dev, totalSectors); err == nil {
		partCount = len(parts)
		for _, p := range parts {
			if p.TypeGUID == guidESPSys {
				espStart, espSectors, espName = p.StartSector, p.SectorCount, p.Name
				break
			}
		}
	}
	if espSectors == 0 {
		parts, err := ReadMBR(dev)
		if err != nil {
			return "", fmt.Errorf("locating EFI System Partition: %v (not a GPT or MBR disk?)", err)
		}
		partCount = len(parts)
		for _, p := range parts {
			if p.TypeByte == 0xEF || p.TypeByte == 0x0C || p.TypeByte == 0x0B {
				espStart, espSectors = p.StartSector, p.SectorCount
				legacyESP = p.TypeByte == 0x0C && p.Bootable
				break
			}
		}
	}
	if espSectors == 0 {
		return "", fmt.Errorf("no EFI System Partition found on %s (GPT ESP or MBR 0xEF partition required)", dev.Path())
	}
	if partCount == 1 {
		return "", fmt.Errorf("refusing bootloader repair: %s has a single-partition layout, so its only partition also holds the install files — rewriting it as an ESP would erase them. Rewrite the USB with notwoe instead", dev.Path())
	}
	switch bootMode {
	case "legacy", "bios":
		legacyESP = true
	case "uefi":
		legacyESP = false
	}
	espBytes := int64(espSectors * 512)

	label := sanitizeLabel(opts.Label, 11)
	if label == "" {
		label = sanitizeLabel(espName, 11)
	}
	if label == "" {
		label = sanitizeLabel(src.info.VolumeID, 11)
	}
	if label == "" {
		label = "ESP"
	}
	volumeID := opts.VolumeID
	if volumeID == 0 {
		volumeID = RandomVolumeID()
	}
	espSpc, err := fat32SectorsFromBytes(opts.ESPClusterSize)
	if err != nil {
		return "", err
	}

	espPlans, espTrackers := trackedPlanFiles(src, espFiles, opts.Verify)
	espPlan, err := planFAT32(espPlans, fat32Options{
		Label:             label,
		VolumeID:          volumeID,
		AllowSmall:        espBytes < 512<<20,
		SectorsPerCluster: espSpc,
	})
	if err != nil {
		return "", fmt.Errorf("planning ESP repair: %w", err)
	}
	if espPlan.requiredBytes() > espBytes {
		return "", fmt.Errorf("EFI System Partition on %s is %s, but the boot files from this image need %s", dev.Path(), FormatBytes(espBytes), FormatBytes(espPlan.requiredBytes()))
	}

	prog := opts.Progress
	espTotal := sumFileSizes(espFiles)
	if prog != nil {
		total := espTotal
		if opts.Verify {
			total += espTotal
		}
		prog.SetTotal(total)
		prog.StartPhase("Repairing EFI System Partition (FAT32)", espTotal)
	}
	espOffset := int64(espStart * 512)
	var espBootCode []byte
	if legacyESP {
		espBootCode = legacyFAT32BootCode("legacy")
	}
	if err := writeFAT32(dev, espOffset, espSectors, espPlan,
		fat32Options{Label: label, VolumeID: volumeID, AllowSmall: espBytes < 512<<20, SectorsPerCluster: espSpc, BootCode: espBootCode},
		addProgress(prog)); err != nil {
		return "", fmt.Errorf("writing repaired ESP: %w", err)
	}
	if prog != nil {
		prog.EndPhase()
	}
	if err := dev.Sync(); err != nil {
		return "", fmt.Errorf("syncing device: %w", err)
	}
	rereadPartitions(dev)

	if opts.Verify {
		if prog != nil {
			prog.StartPhase("Verifying EFI System Partition", espTotal)
		}
		if err := verifyFATPartition(dev, espOffset, trackerHashes(espTrackers), prog, "ESP"); err != nil {
			return "", err
		}
		if prog != nil {
			prog.EndPhase()
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Bootloader repaired: rewrote the EFI System Partition on %s from %s (%d files, ESP %s).", dev.Path(), src.info.ImagePath, len(espFiles), FormatBytes(espBytes))
	if legacyESP {
		b.WriteString("\nLegacy BIOS boot code restored in the partition boot sector.")
	}
	if opts.Verify {
		b.WriteString("\nVerification: SHA-256 read-back OK")
	}
	return b.String(), nil
}
