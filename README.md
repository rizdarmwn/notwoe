<p align="center">
  <img src="cmd/notwoe-gui/resources/icon.png" width="128"
       alt="notwoe logo">
</p>

<h1 align="center">notwoe</h1>

<p align="center">
  <strong>Cross-platform ISO writer with a CLI and a native
  desktop UI, in pure Go.</strong>
</p>

> [!WARNING]
> **notwoe is a personal side project, highly experimental and under
> active development.** It writes raw disk images and can destroy
> everything on the target device. Use it at your own risk: always
> double-check the target device, back up anything precious, and
> expect breaking changes and bugs between releases. macOS and
> Windows support has never been tested on a real machine: all
> development and testing happens on Linux, so treat those
> platforms as unproven.

The backend (image reading, write modes, FAT32/exFAT/GPT writers) is a
stdlib-only library; the GUI's only third-party dependency is
[MyGo](https://mygo.run/).

<p align="center">
  <img src="screenshots/gui-windows.png" width="880"
       alt="notwoe GUI with a Windows 11 image loaded: detected
       layout, partition bar, and the three-step flow">
</p>

<p align="center"><em>Windows 11 media detected automatically —
layout, partition bar, and verification at a glance.</em></p>

<p align="center">
  <img src="screenshots/gui-idle.png" width="880"
       alt="notwoe GUI at first launch">
</p>

<p align="center"><em>At first launch: choose an image, choose a
device, click Write.</em></p>

## Modes

| Mode | Behavior |
| --- | --- |
| `dd` | Raw byte-for-byte copy (4 MiB buffers, SHA-256 read-back verification). Works for any ISO/UDF/raw image — the right mode for Linux and hybrid ISOs. |
| `windows` | Partitioned layout for Windows installation media (below). |
| `auto` (default) | `windows` when the image is detected as Windows installation media, otherwise `dd`. |

**Windows mode layouts** (preflight first; refuses undersized
devices before writing). Partition table written **last** (after
sync); the result is SHA-256-verified on read-back by default.

- `standard` (default): **FAT32 ESP** (GPT `C12A7328-…` or MBR
  `0xEF`) with the ISO's `efi/` and `boot/` trees, `bootmgr[.efi]`,
  `sources/boot.wim`/`.sdi`; plus a data partition (**exFAT** by
  default, FAT32 optionally) with the complete ISO contents,
  `install.wim`/`install.esd` unsplit.
- `single-fat32`: one FAT32 partition holding everything. An
  `install.wim` over FAT32's 4 GiB-1 limit is split into
  `install.swm`, `install2.swm`, … parts (solid ESDs cannot be
  split; use the standard layout for those).

**Boot mode:** `uefi` (default) targets UEFI firmware. `legacy`
requires MBR and installs original MBR/VBR boot code (see
`bootcode/`) so BIOS firmware chainloads `bootmgr` from the FAT32
volume; verified under SeaBIOS/QEMU against this project's test
ISO (same Windows logo as booting the ISO directly).

Notes:

- exFAT instead of NTFS: it has no 4 GiB file limit (no WIM
  splitting needed), WinPE ships an exFAT driver, and the layout
  is validated with `fsck.exfat` and the kernel exFAT driver.
- `notwoe repair` rewrites only a device's ESP from an image
  (bootloader repair), leaving other partitions untouched; it
  refuses single-partition devices.
- **Flash check:** `notwoe check --device <dev>` (or **Check flash**
  in the GUI) writes position-dependent test patterns to every
  block and reads them back — it detects bad blocks and
  fake-capacity flash, and is destructive. `--check-flash` runs
  the same check before a write.
- Windows To Go is out of scope.

**Image reading:** UDF (exact names, preferred on bridge discs) with automatic
fallback to ISO9660 — Rock Ridge, else Joliet, else 8.3 names; multi-extent
files concatenated; El Torito (BIOS+UEFI) catalogs parsed by `info`.

## Quick start

```sh
make build                                   # CLI (Go 1.27+)
sudo ./notwoe write --image ubuntu.iso --device /dev/sdb            # auto mode
sudo ./notwoe write --image Win11.iso  --device /dev/sdb --mode windows
./notwoe write --image Win11.iso --device win.img \
  --mode windows --device-size 16GiB --yes
./notwoe list && ./notwoe info Win11.iso --files --json
```

Physical disks need admin/root: run those commands with `sudo` (without
it, notwoe now stops before the confirmation prompt and prints the same
command with `sudo` prefixed). A summary is printed and typing `YES`
confirms (or pass `--yes`). First time? Write to a disk-image file as in
the last example above — no USB drive and no `sudo` needed, and the GUI's
**Help** (**First time? Try a disk-image file**) explains the flow.
`notwoe help write` (or `notwoe write --help`) lists every write flag.

## Native UI

`cmd/notwoe-gui` is a [MyGo](https://mygo.run/) native-UI frontend (Go views,
GPU-drawn, no webview) over the same backend: image/device pickers, DD/Windows
mode (auto-selected from the image contents on load, overridable; including
single-FAT32 and legacy BIOS options, bootloader repair, and a flash
integrity check), confirmation dialog with the
full plan, progress bar + taskbar progress. Devices are removable-only and
re-checked automatically every 10 seconds. The GUI is available in
ten languages — English, Bahasa Indonesia, 简体中文， 繁體中文，
日本語， Русский， العربية， Deutsch, Español, and Français
(language picker in the footer; it follows the system language by
default). The CLI remains English-only.

```sh
cd cmd/notwoe-gui && go tool mygo dev     # live-reload development
cd cmd/notwoe-gui && go tool mygo build   # packaged apps
make gui-appimage         # portable AppImage build
make gui-windows-portable # plain Windows portable exe
```

If writing fails for lack of permission, the GUI asks for the administrator
password (asked in the app's own dialog, fed to `sudo` for the helper;
pkexec/UAC remain as fallbacks) and runs **only the write step** elevated
via a hidden `write-helper` mode of the same binary — the GUI itself
never needs sudo (don't run the GUI/AppImage itself with sudo; that breaks
the display session).

MyGo itself has no AppImage output (Linux formats are `deb`/`rpm`/`pkgbuild`),
hence the wrapper script; like the packages it needs GTK 4.14+ on the host.
The AppImage embeds [gh-releases-zsync](https://github.com/AppImageCommunity/gh-releases-zsync)
update information for the public GitHub repository, so AppImage updaters
fetch the newest portable AppImage straight from
[GitHub Releases](https://github.com/rizdarmwn/notwoe/releases).

## Updates

Both frontends check the latest stable release on the public GitHub
repository — anonymously, no token needed — in the GUI footer (with a
link to the release page; on an AppImage the button offers the new
AppImage download) and on the CLI via `notwoe check-update`. The
AppImage itself also carries gh-releases-zsync update information
pointing at GitHub Releases, so external AppImage updaters can update
it in place.

## CLI

```text
notwoe list [--json]
notwoe info <image> [--files] [--json]
notwoe write --image <path> --device <path> [flags]
notwoe repair --image <path> --device <path> [flags]
notwoe check --device <path> [--passes N] [flags]
notwoe check-update [--json]
```

| Flag | Meaning |
| --- | --- |
| `--image`, `-i` / `--device`, `-d` | Source image / target device or disk-image file (required) |
| `--mode auto\|dd\|windows` | Default `auto` |
| `--layout standard\|single-fat32` | Windows mode layout (default `standard`) |
| `--boot-mode uefi\|legacy` | Windows mode boot (default `uefi`; `legacy` requires MBR) |
| `--partition-style gpt\|mbr` | Windows mode (default `gpt`) |
| `--data-format exfat\|fat32` | Standard-layout data partition (default `exfat`) |
| `--split-part-size` | Max `install.swm` part in single-FAT32 (default 4 GiB-1) |
| `--esp-cluster-size`, `--data-cluster-size` | Cluster sizes, e.g. `4KiB` (auto by default) |
| `--label`, `--esp-size`, `--device-size` | Volume label; ESP size; size for a new/empty image file (e.g. `512MiB`, `16G` — binary suffixes) |
| `--yes` | Skip confirmation |
| `--force` | Allow mounted devices, resizing image files, forced Windows mode |
| `--force-system-disk` | Allow overwriting the disk containing `/` |
| `--skip-verify` | Skip SHA-256 read-back |
| `--check-flash`, `--integrity-passes N` | Bad-block/flash-integrity check before writing (1–8 passes, default 1) |
| `--allow-non-windows` | Windows mode on non-Windows images |

## Bulk writes

Write one image to several devices in a single session: tick **Bulk
mode** in the GUI device section (or repeat `--device` on the CLI).
Every target is preflighted before anything is written and confirmed
once; devices are then written one after another, continuing past
individual failures. One administrator password prompt covers all
privileged devices. The results list each device as done (verified),
failed, cancelled mid-write, or not attempted — a partial batch exits
non-zero (CLI) and can be re-run by selecting only the devices that
still need the image. Single-device tools (bootloader repair,
standalone flash check) are unavailable while Bulk mode is on.

## Safety

- Refuses `--image` == `--device`, mounted devices (unless `--force`), the
  system disk (unless `--force-system-disk`), character devices, and
  undersized targets — all before writing.
- Disk-image files: sized via `--device-size` (Windows mode) or to the image
  (DD); an existing smaller file is only resized with `--force`.

## Platforms

| OS | Notes |
| --- | --- |
| Linux | `/sys/block` listing, ioctl sizing, `BLKRREREAD` after writes |
| macOS | `diskutil` listing, raw `/dev/rdiskN` writes; reinsert/eject may be needed for the new table to appear |
| Windows | PowerShell `Get-Disk` listing; write to `\\.\PhysicalDriveN` from an elevated prompt |

## Development

```sh
make test    # full suite (also runs fsck.fat/fsck.exfat if present)
make vet && make cross   # CLI binaries for linux/windows/darwin
NOTWOE_TEST_FIXTURES=~/fixtures go test -run TestRealFixtures -v .
```

Layout: library in the repo root (`dd.go`, `windows.go`, `iso.go`/`udf.go`,
`fat32*.go`, `exfat*.go`, `partition.go`, `device*.go`), CLI in `cmd/notwoe/`,
GUI in `cmd/notwoe-gui/`, shared test builder in `internal/testimage/`.

## Credits

- GUI icons: [Lucide](https://lucide.dev) (ISC license, see
  `cmd/notwoe-gui/icons/LICENSE.lucide.txt`).
- GUI framework: [MyGo](https://mygo.run/).
- Inspired by [Rufus](https://rufus.ie) — the partitioned-USB workflow this
  tool reimplements in pure Go. Please support the original project.

## License

MIT — see [LICENSE](LICENSE).
