# notwoe

Cross-platform ISO writer with a CLI and a native desktop UI, in pure Go.
The backend (image reading, write modes, FAT32/exFAT/GPT writers) is a
stdlib-only library; the GUI's only third-party dependency is
[MyGo](https://mygo.run/).

## Modes

| Mode | Behavior |
| --- | --- |
| `dd` | Raw byte-for-byte copy (4 MiB buffers, SHA-256 read-back verification). Works for any ISO/UDF/raw image — the right mode for Linux and hybrid ISOs. |
| `windows` | Partitioned layout for Windows installation media (below). |
| `auto` (default) | `windows` when the image is detected as Windows installation media, otherwise `dd`. |

**Windows mode layout** (preflight first; refuses undersized
devices before writing):

1. **FAT32 ESP** (GPT `C12A7328-…` or MBR `0xEF`, bootable) — the
   ISO's `efi/` and `boot/` trees, `bootmgr[.efi]`,
   `sources/boot.wim`/`.sdi`.
2. **exFAT data partition** (GPT Microsoft Basic Data or MBR
   `0x07`) — the complete ISO contents, `install.wim`/`install.esd`
   unsplit.
3. Partition table written **last** (after sync); both partitions
   SHA-256-verified on read-back by default.

Notes:

- exFAT instead of NTFS: it has no 4 GiB file limit (no WIM
  splitting needed), WinPE ships an exFAT driver, and the layout
  is validated with `fsck.exfat` and the kernel exFAT driver.
- **UEFI only** — legacy BIOS would need Microsoft's proprietary
  boot code, which notwoe doesn't embed. `--partition-style mbr`
  is for older UEFI firmware.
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

Physical disks need admin/root. A summary is printed and typing `YES`
confirms (or pass `--yes`).

## Native UI

`cmd/notwoe-gui` is a [MyGo](https://mygo.run/) native-UI frontend (Go views,
GPU-drawn, no webview) over the same backend: image/device pickers, DD/Windows
mode (auto-selected on image load, overridable), confirmation dialog with the
full plan, progress bar + taskbar progress. Devices are removable-only and
re-checked automatically every 10 seconds.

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

## CLI

```text
notwoe list [--json]
notwoe info <image> [--files] [--json]
notwoe write --image <path> --device <path> [flags]
```

| Flag | Meaning |
| --- | --- |
| `--image`, `-i` / `--device`, `-d` | Source image / target device or disk-image file (required) |
| `--mode auto\|dd\|windows` | Default `auto` |
| `--partition-style gpt\|mbr` | Windows mode (default `gpt`) |
| `--label`, `--esp-size`, `--device-size` | Volume label; ESP size; size for a new/empty image file (e.g. `512MiB`, `16G` — binary suffixes) |
| `--yes` | Skip confirmation |
| `--force` | Allow mounted devices, resizing image files, forced Windows mode |
| `--force-system-disk` | Allow overwriting the disk containing `/` |
| `--skip-verify` | Skip SHA-256 read-back |
| `--allow-non-windows` | Windows mode on non-Windows images |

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
