package notwoe

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckLatestRelease(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"tag_name":"v1.2.3","name":"ReleaseTime","html_url":"https://example.invalid/r/v1.2.3","published_at":"2026-01-02T03:04:05Z","prerelease":false,"draft":false}`)
	}))
	defer srv.Close()

	// The repository is public: the check is anonymous and sends no
	// token, even when the environment happens to carry one.
	t.Setenv("GITHUB_TOKEN", "test-token-123")
	t.Setenv("GH_TOKEN", "test-token-456")
	info, err := checkLatestRelease(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if info.TagName != "v1.2.3" || info.HTMLURL == "" || info.PublishedAt == "" {
		t.Errorf("info=%+v", info)
	}
	if gotAuth != "" {
		t.Errorf("Authorization=%q, want none on a public-repo check", gotAuth)
	}

	// 404 (e.g. no stable release published yet) is an error.
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer srv404.Close()
	if _, err := checkLatestRelease(context.Background(), srv404.URL); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("404 case err=%v, want 404 mention", err)
	}
}

func TestIsAppImage(t *testing.T) {
	t.Setenv("APPIMAGE", "")
	if IsAppImage() {
		t.Errorf("empty APPIMAGE must not read as an AppImage")
	}
	t.Setenv("APPIMAGE", "/tmp/notwoe-0.1.0-x86_64-portable.AppImage")
	if !IsAppImage() {
		t.Errorf("APPIMAGE set must read as an AppImage")
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
		ok   bool
	}{
		{"v0.1.0", "v0.2.0", -1, true},
		{"1.2.3", "v1.2.3", 0, true},
		{"v1.2.3", "v1.2.4", -1, true},
		{"v2.0.0", "v1.9.9", 1, true},
		{"v1.0.0-alpha", "v1.0.0", -1, true},
		{"v1.0.0", "v1.0.0-alpha", 1, true},
		{"v1.0.0-alpha.1", "v1.0.0-alpha.beta", -1, true},
		{"v1.0.0-alpha", "v1.0.0-alpha.1", -1, true},
		{"v1.2", "v1.2.0", 0, true},
		{"v1.2.3+build5", "v1.2.3", 0, true},
		{"dev", "v1.0.0", 0, false},
		{"v1.0.0", "latest", 0, false},
		{"", "v1.0.0", 0, false},
	}
	for _, c := range cases {
		got, ok := CompareVersions(c.a, c.b)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("CompareVersions(%q,%q)=%d,%v want %d,%v", c.a, c.b, got, ok, c.want, c.ok)
		}
	}
	if !UpdateAvailable("v0.1.0", "v0.2.0") {
		t.Errorf("UpdateAvailable(v0.1.0, v0.2.0) = false")
	}
	if UpdateAvailable("dev", "v0.2.0") {
		t.Errorf("UpdateAvailable(dev, v0.2.0) should be false for unparsable current")
	}
	if UpdateAvailable("v0.2.0", "v0.2.0") {
		t.Errorf("UpdateAvailable(equal) should be false")
	}
}
