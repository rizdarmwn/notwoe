package main

import (
	"bytes"
	"encoding/json"
	"github.com/rizdarmwn/notwoe"
	"github.com/rizdarmwn/notwoe/internal/testimage"
	"strings"
	"testing"
)

func TestInfoCommandJSON(t *testing.T) {
	img := testimage.Build([]testimage.File{{Path: "HELLO.TXT", Data: []byte("hi")}}, "JSONVOL", true, false)
	p := writeTempCLI(t, "info.iso", img)
	var stdout, stderr bytes.Buffer
	code := run([]string{"info", p, "--files", "--json"}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("info exit=%d stderr=%s", code, stderr.String())
	}
	var out infoJSON
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
	}
	if out.Info.VolumeID != "JSONVOL" {
		t.Errorf("volume=%q", out.Info.VolumeID)
	}
	found := false
	for _, f := range out.Files {
		if strings.EqualFold(f.Path, "hello.txt") {
			found = true
		}
	}
	if !found {
		t.Errorf("hello.txt missing from JSON files: %+v", out.Files)
	}
}

func TestInfoCommandHuman(t *testing.T) {
	img := testimage.Build([]testimage.File{{Path: "HELLO.TXT", Data: []byte("hi")}}, "HUMANVOL", false, false)
	p := writeTempCLI(t, "info2.iso", img)
	var stdout, stderr bytes.Buffer
	// Flags after the positional argument must work (interspersed parsing).
	code := run([]string{"info", p, "--files"}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("info exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "HUMANVOL") || !strings.Contains(stdout.String(), "HELLO.TXT") {
		t.Errorf("unexpected output:\n%s", stdout.String())
	}
}

func TestVersionAndHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"version"}, bytes.NewReader(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("version exit=%d", code)
	}
	if !strings.Contains(stdout.String(), "notwoe") {
		t.Errorf("version output %q", stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"--help"}, bytes.NewReader(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("help exit=%d", code)
	}
	if !strings.Contains(stdout.String(), "notwoe write") {
		t.Errorf("help missing write docs:\n%s", stdout.String())
	}
	if code := run([]string{"bogus"}, bytes.NewReader(nil), &stdout, &stderr); code != 2 {
		t.Errorf("unknown command exit=%d want 2", code)
	}
}

func TestListCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"list", "--json"}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 0 {
		t.Logf("list --json exit=%d stderr=%s (platform may not support listing in this environment)", code, stderr.String())
		return
	}
	var devs []notwoe.DeviceInfo
	if err := json.Unmarshal(stdout.Bytes(), &devs); err != nil {
		t.Fatalf("list JSON invalid: %v", err)
	}
}

func TestCheckUpdateListedInHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, bytes.NewReader(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("help exit=%d", code)
	}
	if !strings.Contains(stdout.String(), "check-update") {
		t.Errorf("help does not list check-update:\n%s", stdout.String())
	}
}
