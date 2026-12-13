#!/bin/sh
# Build an AppImage for notwoe from the MyGo Linux build output.
#
# MyGo itself does not generate AppImages (its Linux formats are deb, rpm
# and pkgbuild — see linux.formats in the distribution docs), so this script
# wraps the `go tool mygo build` output with appimagetool
# (https://github.com/AppImage/appimagetool).
#
# The resulting AppImage contains the notwoe binary, desktop entry and icon.
# Like the .deb/.rpm packages, it needs GTK 4.14 or newer on the host
# (MyGo loads GTK at run time); the binary itself only links libc/libdl.
#
# The AppImage embeds gh-releases-zsync update information pointing at
# the public GitHub repository's releases, so AppImage updaters (e.g.
# AppImageUpdate) fetch the newest portable AppImage asset straight
# from GitHub Releases. Override with $UPDATE_INFO to target another
# repository or a non-"latest" tag channel.
set -eu

cd "$(dirname "$0")/.."

ARCH=$(uname -m)
case "$ARCH" in
x86_64) ;;
*)
	echo "make-appimage: only x86_64 is supported by this script (got $ARCH)" >&2
	exit 1
	;;
esac

BIN="build/linux-amd64/notwoe"
# Always rebuild so a stale binary from an earlier build is never packaged.
echo "make-appimage: building linux/amd64 with MyGo"
go tool mygo build -platform linux/amd64
if [ ! -x "$BIN" ]; then
	echo "make-appimage: $BIN missing after build" >&2
	exit 1
fi

VERSION=$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' mygo.json | head -n 1)
if [ -z "$VERSION" ]; then
	VERSION="0.1.0"
fi

# Locate appimagetool: $APPIMAGETOOL, then PATH, then download the
# continuous build to a cache file.
TOOL="${APPIMAGETOOL:-}"
if [ -z "$TOOL" ] && command -v appimagetool >/dev/null 2>&1; then
	TOOL=$(command -v appimagetool)
fi
if [ -z "$TOOL" ]; then
	TOOL="${TMPDIR:-/tmp}/appimagetool-x86_64.AppImage"
	if [ ! -x "$TOOL" ]; then
		echo "make-appimage: downloading appimagetool to $TOOL"
		curl -fsSL -o "$TOOL" \
			https://github.com/AppImage/appimagetool/releases/download/continuous/appimagetool-x86_64.AppImage
		chmod +x "$TOOL"
	fi
fi

APPDIR="build/appimage/AppDir"
rm -rf build/appimage
mkdir -p "$APPDIR/usr/bin" \
	"$APPDIR/usr/share/applications" \
	"$APPDIR/usr/share/icons/hicolor/512x512/apps"

cp "$BIN" "$APPDIR/usr/bin/notwoe"
chmod 755 "$APPDIR/usr/bin/notwoe"
cp build/linux-amd64/notwoe.desktop "$APPDIR/usr/share/applications/notwoe.desktop"
cp build/linux-amd64/notwoe.desktop "$APPDIR/notwoe.desktop"
cp build/linux-amd64/notwoe-512x512.png "$APPDIR/usr/share/icons/hicolor/512x512/apps/notwoe.png"
cp build/linux-amd64/notwoe-512x512.png "$APPDIR/notwoe.png"
ln -s usr/bin/notwoe "$APPDIR/AppRun"

OUT="build/appimage/notwoe-$VERSION-$ARCH-portable.AppImage"
# Update information for gh-releases-zsync updaters: owner|repo|channel
# plus the asset glob (see https://github.com/AppImageCommunity/
# gh-releases-zsync). The release must publish the AppImage under a
# name matching *portable*.AppImage for updates to resolve.
UPDATE_INFO="${UPDATE_INFO:-gh-releases-zsync|rizdarmwn|notwoe|latest|*portable*.AppImage}"
echo "make-appimage: building $OUT with $TOOL (update info: $UPDATE_INFO)"
ARCH="$ARCH" APPIMAGE_EXTRACT_AND_RUN=1 "$TOOL" -n -u "$UPDATE_INFO" "$APPDIR" "$OUT"
chmod +x "$OUT"
# appimagetool drops the .zsync sidecar in the current directory when
# update information is provided; keep it next to the AppImage so both
# files can be uploaded to the GitHub release together (the .zsync
# enables delta updates for gh-releases-zsync updaters).
ZSYNC="notwoe-$VERSION-$ARCH-portable.AppImage.zsync"
if [ -f "$ZSYNC" ]; then
	mv "$ZSYNC" "build/appimage/$ZSYNC"
fi
echo "make-appimage: wrote $OUT ($(du -h "$OUT" | cut -f1)) (updates via gh-releases-zsync from GitHub Releases)"
echo "make-appimage: upload $OUT and build/appimage/$ZSYNC to the GitHub release"
echo "make-appimage: note: needs GTK 4.14+ installed on the host, like the .deb/.rpm packages"
