package notwoe

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Version is the running build's version, set at link time
// (-X github.com/rizdarmwn/notwoe.Version=...). Development builds
// report "dev".
var Version = "dev"

const latestReleaseURL = "https://api.github.com/repos/rizdarmwn/notwoe/releases/latest"

// ReleasesURL is the public GitHub releases page: where updates (and
// the AppImage, which carries gh-releases-zsync update information
// pointing here) are downloaded from.
const ReleasesURL = "https://github.com/rizdarmwn/notwoe/releases"

// IsAppImage reports whether the running process is an AppImage (the
// AppImage runtime sets APPIMAGE to the image path). Such builds are
// updated by downloading the new AppImage from GitHub Releases, never
// by patching files in place.
func IsAppImage() bool {
	return os.Getenv("APPIMAGE") != ""
}

// ReleaseInfo is the subset of a GitHub release the update check needs.
type ReleaseInfo struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Prerelease  bool   `json:"prerelease"`
	Draft       bool   `json:"draft"`
}

// CheckLatestRelease fetches the newest stable (non-prerelease,
// non-draft) GitHub release from the endpoint GitHub calls "latest".
// The repository is public, so the check is anonymous: no token is
// read from the environment or sent, whatever the caller has set.
func CheckLatestRelease(ctx context.Context) (ReleaseInfo, error) {
	return checkLatestRelease(ctx, latestReleaseURL)
}

func checkLatestRelease(ctx context.Context, url string) (ReleaseInfo, error) {
	var info ReleaseInfo
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return info, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "notwoe/"+Version)
	// Public repository: the request is deliberately anonymous. No
	// Authorization header is ever sent (see the env-scrubbing test).
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return info, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return info, fmt.Errorf("github releases: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return info, fmt.Errorf("decoding release response: %w", err)
	}
	if info.TagName == "" {
		return info, fmt.Errorf("github releases: response has no tag_name")
	}
	return info, nil
}

// UpdateAvailable reports whether latest is a strictly newer version
// than current. Unparsable versions (e.g. development builds) never
// report an update.
func UpdateAvailable(current, latest string) bool {
	cmp, ok := CompareVersions(current, latest)
	return ok && cmp < 0
}

// CompareVersions compares two semver-ish version strings
// ("v1.2.3", "1.2.3-beta.1", …): -1, 0 or +1, and whether both parsed.
// Missing core components count as zero; build metadata is ignored.
func CompareVersions(a, b string) (int, bool) {
	pa, oka := parseSemver(a)
	pb, okb := parseSemver(b)
	if !oka || !okb {
		return 0, false
	}
	for i := range 3 {
		if pa.core[i] != pb.core[i] {
			if pa.core[i] < pb.core[i] {
				return -1, true
			}
			return 1, true
		}
	}
	// A release outranks any of its prereleases.
	if len(pa.pre) == 0 && len(pb.pre) == 0 {
		return 0, true
	}
	if len(pa.pre) == 0 {
		return 1, true
	}
	if len(pb.pre) == 0 {
		return -1, true
	}
	for i := 0; i < len(pa.pre) && i < len(pb.pre); i++ {
		x, y := pa.pre[i], pb.pre[i]
		if x == y {
			continue
		}
		xn, xIsNum := parseNumeric(x)
		yn, yIsNum := parseNumeric(y)
		switch {
		case xIsNum && yIsNum:
			if xn < yn {
				return -1, true
			}
			return 1, true
		case xIsNum: // numeric identifiers rank below alphanumeric
			return -1, true
		case yIsNum:
			return 1, true
		default:
			if x < y {
				return -1, true
			}
			return 1, true
		}
	}
	switch {
	case len(pa.pre) < len(pb.pre):
		return -1, true
	case len(pa.pre) > len(pb.pre):
		return 1, true
	}
	return 0, true
}

type semver struct {
	core [3]int
	pre  []string
}

func parseSemver(v string) (semver, bool) {
	var sv semver
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	if v == "" {
		return sv, false
	}
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i] // build metadata is ignored
	}
	core := v
	if i := strings.IndexByte(v, '-'); i >= 0 {
		core = v[:i]
		if pre := v[i+1:]; pre != "" {
			sv.pre = strings.Split(pre, ".")
		}
	}
	parts := strings.Split(core, ".")
	if len(parts) > 3 {
		return sv, false
	}
	for i, p := range parts {
		n, ok := parseNumeric(p)
		if !ok {
			return sv, false
		}
		sv.core[i] = n
	}
	return sv, true
}

func parseNumeric(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}
