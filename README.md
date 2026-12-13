# notwoe

A cross-platform, Rufus-like ISO writer with a CLI and a native desktop UI,
written in **pure Go**. The backend (image reading, both write modes, the
FAT32/exFAT/GPT writers) is a stdlib-only library package; the only
third-party dependency is [MyGo](https://mygo.run/) for the GUI.

It has two ways to write a bootable USB stick (or disk image):

| Mode | What it does | Think of it as |
| --- | --- | --- |
| `dd` | Raw byte-for-byte copy of the image to the start of the device, with SHA-256 read-back verification. Works for any ISO/UDF/raw image. | Caligula / `dd` |
| `windows` | Rufus-style partitioned layout for Windows installation media: GPT (or MBR) + a FAT32 **EFI System Partition** holding the UEFI boot files extracted from the ISO, plus a data partition holding the full ISO contents (`install.wim`/`install.esd` intact). | Rufus "standard installation" |

`--mode auto` (the default) picks `windows` when the image is detected as a
Windows installation medium, and `dd` otherwise.

## Quick start

```sh
# Build the CLI (Go 1.27+; the module pins MyGo for the GUI)
make build        # or: go build -o notwoe ./cmd/notwoe

# Run the native UI in development (live reload), or build packaged apps
cd cmd/notwoe-gui && go tool mygo dev
cd cmd/notwoe-gui && go tool mygo build   # build/linux-amd64/, .exe, .app, ...

# See your disks
./notwoe list

# Inspect an image (format, El Torito entries, Windows detection)
./notwoe info ubuntu-24.04.iso
./notwoe info Win11.iso --files --json

# Write a Linux ISO (raw/DD mode)
sudo ./notwoe write --image ubuntu.iso --device /dev/sdb --mode dd

# Write a Windows ISO (Rufus-style)
sudo ./notwoe write --image Win11.iso --device /dev/sdb --mode windows

# Write to a disk-image file instead of a physical device (handy for testing)
./notwoe write --image Win11.iso --device win.img --mode windows --device-size 16GiB --yes
```

Writing to a physical disk requires administrator/root privileges on every
platform. `notwoe` prints a summary and asks you to type `YES` before it
touches the device (pass `--yes` to skip the prompt, e.g. in scripts).

## Native UI

The GUI (`cmd/notwoe-gui`, built with [MyGo](https://mygo.run/)'s native
UI — Go views drawn on the GPU, no webview) is a thin frontend over the
same backend library: pick an image (file dialog or path), pick a device
from the enumerated list or type a disk-image path, choose Auto/DD/Windows
mode (Windows options — partition style, label, ESP/device sizes — appear
for Windows media), review the confirmation dialog with the full plan, and
watch progress (in-window bar + taskbar/Dock progress). All preflight
checks, sizing, and verification are the backend's; the view only holds
signals and posts worker results back to the UI thread.

```sh
cd cmd/notwoe-gui
go tool mygo dev        # develop with live reload
go tool mygo build      # package for this platform (all platforms: -platform darwin/universal,windows/amd64,linux/amd64)
go test                 # view tests run window-less via ui.Tester
```

Icons are [Lucide](https://lucide.dev) SVGs (ISC license, see
`cmd/notwoe-gui/icons/LICENSE.lucide.txt`), embedded and tinted by MyGo's
`ui.Icon`.

MyGo has no AppImage output (its Linux formats are `deb`, `rpm`, and
`pkgbuild`), so `make gui-appimage` wraps the `mygo build` output with
appimagetool (`cmd/notwoe-gui/scripts/make-appimage.sh`) into
`build/appimage/notwoe-<version>-x86_64-portable.AppImage` (the portable
build). For Windows, `make gui-windows-portable` cross-builds the plain
executable and copies it to `notwoe-<version>-windows-amd64-portable.exe`
(run it directly, no installer). Like the `.deb`/`.rpm`
packages it needs GTK 4.14+ on the host.

## Commands

```
notwoe list [--json]
notwoe info <image>|--image <path> [--files] [--json]
notwoe write --image <path> --device <path> [flags]
notwoe version
```

### `write` flags

| Flag | Meaning |
| --- | --- |
| `--image`, `-i` | Source ISO/UDF/raw image (required) |
| `--device`, `-d` | Target block device or disk-image file (required) |
| `--mode auto\|dd\|windows` | Default `auto` |
| `--partition-style gpt\|mbr` | Windows mode only (default `gpt`) |
| `--label <text>` | Volume label (default: ISO volume id, sanitized to 11 chars) |
| `--esp-size <size>` | EFI system partition size, e.g. `512MiB` (auto: max(needed, 256 MiB)) |
| `--device-size <size>` | Size for a new/empty disk-image file, e.g. `16GiB` |
| `--yes`, `-y` | Skip the confirmation prompt |
| `--force` | Allow mounted devices, resizing an existing disk-image file up, and forcing windows mode on non-Windows images |
| `--force-system-disk` | Allow writing to the disk that contains `/` |
| `--skip-verify` | Skip SHA-256 read-back verification |
| `--allow-non-windows` | Windows mode: allow images that are not Windows install media |

Sizes accept plain bytes or `K/M/G/T` suffixes (binary, 1024-based),
e.g. `512MiB`, `16G`, `1.5GiB`.

## How the modes work

### DD mode

Streams the whole image to the device sector-for-sector (4 MiB buffers),
hashing with SHA-256 as it writes, `fsync`s, then reads the device back and
compares hashes. This is the right mode for Linux ISOs, hybrid ISOs, and raw
disk images. On Linux the kernel is asked to re-read the partition table
afterwards (`BLKRREREAD`).

### Windows mode

1. **Preflight (nothing is written yet):** the image is checked for a Windows
   install image (`sources/install.wim|.esd|.swm`) and UEFI boot files
   (`efi/boot/bootx*.efi`). The ESP and data contents are planned and sized;
   the write is refused if the device is too small.
2. **Partition 1 — FAT32 ESP** (GPT type `C12A7328-…`, or MBR type `0xEF`,
   bootable): contains the ISO's `efi/` tree, `boot/` tree, `bootmgr[.efi]`,
   and `sources/boot.wim`/`boot.sdi` — everything UEFI firmware + WinPE need
   to start Setup.
3. **Partition 2 — exFAT data** (GPT Microsoft Basic Data, or MBR `0x07`):
   the complete ISO contents, including the unsplit `install.wim`.
4. The partition table itself is written **last**, after a sync, so an
   interrupted write doesn't leave a stale-looking but broken layout behind.
5. With verification on (default), both partitions are re-read and every
   file's SHA-256 is compared against the source.

**Why exFAT instead of NTFS for partition 2?** notwoe is stdlib-only, so it
ships its own FAT32 and exFAT formatters; a from-scratch *NTFS* writer was
judged too risky to land without a working `chkdsk`. exFAT has no 4 GiB file
limit (so no `install.wim` splitting is needed, unlike single-FAT32 layouts
that must split the WIM), WinPE includes an exFAT driver, and the layout is
validated with `fsck.exfat` plus the Linux kernel exFAT driver. The ESP is
FAT32 because that is what UEFI firmware boots from.

**UEFI only:** legacy BIOS booting would need Microsoft's proprietary
MBR/VBR boot code, which notwoe deliberately does not embed. Use GPT+UEFI
(the default). `--partition-style mbr` exists for older UEFI firmware that
prefers an MBR ESP (`0xEF`).

Out of scope for now: "Windows To Go" (applying the WIM to a live system).

## Image reading

`info` and Windows mode read images through, in preference order:

1. **UDF** (ECMA-167) — exact filenames on Windows' UDF+ISO9660 bridge discs,
   including `<4 GiB`-splitting-free multi-extent files.
2. **ISO9660** with Rock Ridge names, else Joliet (UCS-2) names, else plain
   8.3 names. Multi-extent files are concatenated. El Torito boot catalogs
   (BIOS + UEFI entries) are parsed and shown by `info`.

If UDF parsing fails for any reason, the ISO9660/Joliet view of the same disc
is used automatically.

## Safety

- Refuses to overwrite the image file itself (`--image` == `--device`).
- Refuses mounted devices unless `--force` (Linux/macOS check the mount
  table; Windows checks for drive letters).
- Refuses the disk containing `/` unless `--force-system-disk`.
- Refuses character devices, directories, and undersized targets — all
  *before* writing anything.
- Confirmation prompt unless `--yes`.
- Disk-image files: an existing non-empty file smaller than the image is
  only resized with `--force`; a new/empty file is sized via `--device-size`
  (windows mode) or to the image size (DD mode).

## Platform notes

- **Linux:** lists `/sys/block`; ioctl device sizing; `BLKRREREAD` after writes.
- **macOS:** uses `diskutil` (plist) for listing and raw `/dev/rdiskN` devices
  for writing. macOS may not notice the new partition table until the device
  is reinserted/ejected.
- **Windows:** lists disks via PowerShell `Get-Disk`; write to
  `\\.\PhysicalDriveN` from an **elevated** prompt. `--device \\.\PhysicalDrive2`.

## Development

```sh
make test        # go test ./...  (also runs fsck.fat/fsck.exfat if present; GUI view tests included)
make vet
make cross       # CLI builds for linux/windows/darwin
make gui-build   # packaged native UI apps via go tool mygo build
```

The test suite builds synthetic ISO9660/Joliet/El Torito and UDF images,
round-trips FAT32 and exFAT volumes through the built-in readers, and runs
end-to-end Windows-mode writes verified by SHA-256. If you have real images
in a directory, you can additionally run:

```sh
NOTWOE_TEST_FIXTURES=~/fixtures go test -run TestRealFixtures -v .
```

### Layout

| File | Contents |
| --- | --- |
| `cmd/notwoe/` (`main.go`, `cli.go`, `write_cmd.go`) | CLI frontend: `list`/`info`/`write` commands |
| `cmd/notwoe-gui/` (`main.go`, `service.go`) | Native UI frontend (MyGo): view + write orchestration over the library |
| `internal/testimage/` | Synthetic ISO builder shared by tests |
| `dd.go` | DD mode |
| `windows.go` | Windows-mode orchestration + verification |
| `source.go`, `iso.go`, `udf.go` | ISO9660/Joliet/RockRidge and UDF readers |
| `fat32.go`, `fat32_read.go` | FAT32 formatter/writer and reader |
| `exfat.go`, `exfat_read.go` | exFAT formatter/writer (incl. generated up-case table) and reader |
| `partition.go` | GPT/MBR writers and readers |
| `device*.go` | Cross-platform device listing/opening/sizing |
| `planfs.go` | Shared destination-tree planning for the FS writers |

## License

MIT — see [LICENSE](LICENSE).
