# Product

<!-- impeccable:product-schema 1 -->

## Platform

adaptive

## Users

People making bootable USB drives: home users writing Linux or
Windows installer USBs from ISO image files. They arrive with an
ISO on disk and a USB drive, and need media that boots the
installer — correctly partitioned for Windows media, or copied
byte-for-byte for Linux/hybrid images.

## Product Purpose

notwoe writes disk images to USB drives on Linux, macOS, and
Windows, through a terminal interface (CLI) and a native desktop
windowed interface (GUI) backed by one shared engine. It offers
raw byte-for-byte copying (DD mode), partitioned Windows layouts
(a FAT32 EFI System Partition plus an exFAT/FAT32 data partition,
or a single FAT32 partition with oversized install images split
into `.swm` parts), GPT/MBR partition tables, UEFI and legacy
BIOS boot, EFI System Partition repair, a destructive
bad-block/flash-integrity check, and update checking. Success
means the written media boots the installer, is verified by
SHA-256 read-back, and no wrong device is ever wiped.

## Positioning

A pure-Go, safety-first ISO writer: the backend is standard-library
only, every write is verified by SHA-256 read-back by default, and
dangerous targets (mounted devices, the system disk, the source
file itself, undersized devices) are refused before anything is
written. The GUI and CLI share the same backend, options, and
defaults, so behaviour learned in one applies to the other.

## Operating Context

Desktop systems: Linux, macOS, and Windows. The GUI is a native
MyGo application; physical disks need administrator rights (the
GUI runs only the write step elevated through a helper, never
the whole app). Devices are removable drives detected
automatically. Automatic choices (mode, partition sizes, cluster
sizes, volume label) are backend recommendations derived from the
selected ISO's contents, shown to the user and overridable.

## Capabilities and Constraints

- DD mode copies any ISO/UDF/raw image byte-for-byte with SHA-256
  verification; Windows mode builds GPT or MBR layouts (standard
  two-partition or single-FAT32 with WIM splitting), for UEFI
  firmware or legacy BIOS (own MBR/VBR boot code in `bootcode/`).
- Bootloader repair rewrites only the EFI System Partition from a
  Windows image and refuses single-partition devices.
- The flash-integrity check overwrites the whole device with
  position-dependent test patterns and reads them back; it
  detects bad blocks and fake-capacity flash and runs standalone
  or before a write.
- Safety constraints are durable product behaviour: wipe
  confirmations, mounted/system-disk refusals, character-device
  refusals, and undersized-target refusals happen before writing.
- Accessibility is a preserved constraint: every control carries
  a visible label and an assistive-technology name/description,
  headings and status announcements use proper roles, and labels
  focus their fields.
- Update checking reads the latest stable GitHub release from the
  public repository anonymously (no token is read or sent). The
  AppImage carries gh-releases-zsync update information pointing at
  GitHub Releases, so AppImage updaters fetch the new AppImage
  asset directly; the GUI and CLI link to the release page.

## Brand Commitments

The product name is notwoe. GUI icons are Lucide icons (ISC
license, credited in the README). The README credits its
inspiration in a single bottom Credits line, nowhere else.

## Evidence on Hand

`README.md` documents modes, layouts, flags, and safety rules.
The test suite builds synthetic ISO images in code and runs
external checks (`fsck.fat`/`fsck.exfat`) when available.
User-provided test ISOs live in the gitignored `isos/` folder.
There are no testimonials, press mentions, or case studies;
none should be invented.

## Product Principles

- Safety before speed: refuse first, write second, confirm always.
- Verify what was written: read-back hashing is the default.
- One engine, two frontends: CLI and GUI never diverge.
- Explain every automatic choice in plain words, in the label
  or the description of the control it belongs to.

## Accessibility & Inclusion

Every interactive control has a label and a description;
automatic defaults are explained where they appear. Headings,
alerts, and status use live-region roles so screen readers
announce progress and failures.
