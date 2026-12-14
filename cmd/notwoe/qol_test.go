package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Asking for subcommand help is not an error: every command must print
// its usage to stdout and exit 0, like the top-level --help.
func TestSubcommandHelpIsSuccessOnStdout(t *testing.T) {
	for _, args := range [][]string{
		{"write", "--help"},
		{"write", "-h"},
		{"list", "--help"},
		{"info", "--help"},
		{"check", "--help"},
		{"repair", "--help"},
		{"check-update", "--help"},
		{"help", "write"},
		{"help", "list"},
		{"help", "check"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, bytes.NewReader(nil), &stdout, &stderr); code != 0 {
			t.Errorf("%v: exit=%d want 0 (stderr=%q)", args, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "Usage:") {
			t.Errorf("%v: stdout missing usage, got %q", args, stdout.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("%v: help polluted stderr with %q", args, stderr.String())
		}
	}
}

func TestUnknownCommandSuggestion(t *testing.T) {
	for name, want := range map[string]string{
		"writ":  "write",
		"chek":  "check",
		"Write": "write",
		"lst":   "list",
	} {
		var stdout, stderr bytes.Buffer
		code := run([]string{name}, bytes.NewReader(nil), &stdout, &stderr)
		if code != 2 {
			t.Errorf("%s: exit=%d want 2", name, code)
		}
		if !strings.Contains(stderr.String(), "did you mean \""+want+"\"") {
			t.Errorf("%s: stderr missing suggestion %q:\n%s", name, want, stderr.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"bogus"}, bytes.NewReader(nil), &stdout, &stderr); code != 2 {
		t.Errorf("bogus: exit=%d want 2", code)
	}
	if strings.Contains(stderr.String(), "did you mean") {
		t.Errorf("bogus: unexpected suggestion:\n%s", stderr.String())
	}
	if got := suggestCommand("infoo"); got != "info" {
		t.Errorf("suggestCommand(infoo) = %q want info", got)
	}
}

// A lowercase "yes" at the destructive prompt is a typo, not an abort:
// the prompt explains itself and asks again; a following YES proceeds.
func TestConfirmRepromptsOnLowercaseYes(t *testing.T) {
	data := patternBytesCLI(91, 50_000)
	srcPath := writeTempCLI(t, "in.iso", data)
	dstPath := filepath.Join(t.TempDir(), "disk.img")
	var stderr bytes.Buffer
	code := run([]string{"write", "--image", srcPath, "--device", dstPath, "--mode", "dd"},
		bytes.NewReader([]byte("yes\nYES\n")), ioDiscard{}, &stderr)
	if code != 0 {
		t.Fatalf("exit=%d after retry, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "type YES (in capitals)") {
		t.Errorf("stderr missing re-prompt explanation:\n%s", stderr.String())
	}
	got, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:len(data)], data) {
		t.Errorf("contents mismatch after confirmed retry")
	}
}

// A new disk-image file in a missing folder must fail before the YES
// prompt, not after the user has confirmed a write that cannot start.
func TestWriteNewFileParentPreflight(t *testing.T) {
	srcPath := writeTempCLI(t, "in.iso", patternBytesCLI(93, 10_000))
	dstPath := filepath.Join(t.TempDir(), "no-such-dir", "disk.img")
	var stdout, stderr bytes.Buffer
	code := run([]string{"write", "--image", srcPath, "--device", dstPath, "--mode", "dd"},
		bytes.NewReader([]byte("YES\n")), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit=%d want 1, stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "existing, writable folder") {
		t.Errorf("stderr missing parent-folder hint:\n%s", stderr.String())
	}
	if strings.Contains(stderr.String(), "Type YES") {
		t.Errorf("prompted before preflight failed:\n%s", stderr.String())
	}
	if _, err := os.Stat(dstPath); !os.IsNotExist(err) {
		t.Errorf("device file was created despite preflight failure")
	}
}

func TestInvalidSizeErrorHint(t *testing.T) {
	srcPath := writeTempCLI(t, "in.iso", patternBytesCLI(95, 10_000))
	var stdout, stderr bytes.Buffer
	code := run([]string{"write", "--image", srcPath, "--device", filepath.Join(t.TempDir(), "d.img"), "--esp-size", "bogus"},
		bytes.NewReader(nil), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit=%d want 2", code)
	}
	if !strings.Contains(stderr.String(), "--esp-size") || !strings.Contains(stderr.String(), "512MiB") {
		t.Errorf("stderr missing size-format hint:\n%s", stderr.String())
	}
}

// info on an existing raw (non-ISO) file should name the DD next step,
// not leave the sector-level parse error as the whole answer.
func TestInfoRawImageHint(t *testing.T) {
	p := writeTempCLI(t, "raw.img", patternBytesCLI(97, 100_000))
	var stdout, stderr bytes.Buffer
	code := run([]string{"info", p}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit=%d want 1", code)
	}
	if !strings.Contains(stderr.String(), "info reads ISO/UDF images only") || !strings.Contains(stderr.String(), "--mode dd") {
		t.Errorf("stderr missing raw-image hint:\n%s", stderr.String())
	}
}

// A mistyped flag names the closest defined flag, before the usage text,
// instead of only Go's stock "flag provided but not defined" line.
func TestUnknownFlagSuggestion(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"write", "--imag", "x"}, "--image"},
		{[]string{"write", "--devce", "x"}, "--device"},
		{[]string{"list", "--jso"}, "--json"},
		{[]string{"info", "--filesx"}, "--files"},
		{[]string{"check", "--pasess", "2"}, "--passes"},
		{[]string{"repair", "--labael", "x"}, "--label"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(tc.args, bytes.NewReader(nil), &stdout, &stderr)
		if code != 2 {
			t.Errorf("%v: exit=%d want 2", tc.args, code)
		}
		suggestion := "did you mean " + tc.want + "?"
		i := strings.Index(stderr.String(), suggestion)
		if i < 0 {
			t.Errorf("%v: stderr missing %q:\n%s", tc.args, suggestion, stderr.String())
			continue
		}
		if j := strings.Index(stderr.String(), "Usage:"); j >= 0 && i > j {
			t.Errorf("%v: suggestion printed after usage:\n%s", tc.args, stderr.String())
		}
		if strings.Contains(stderr.String(), "flag provided but not defined") {
			t.Errorf("%v: stock flag error not replaced by suggestion:\n%s", tc.args, stderr.String())
		}
	}
}

// A flag that is not a plausible typo of anything defined keeps the stock
// error (and usage), with no misleading suggestion. A defined flag with a
// bad value likewise keeps its stock diagnostics.
func TestUnknownFlagNoSuggestion(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"write", "--bogusflag", "x"}, "flag provided but not defined: -bogusflag"},
		{[]string{"list", "--zzzz"}, "flag provided but not defined: -zzzz"},
		{[]string{"write", "--integrity-passes", "abc"}, "invalid value"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(tc.args, bytes.NewReader(nil), &stdout, &stderr)
		if code != 2 {
			t.Errorf("%v: exit=%d want 2", tc.args, code)
		}
		if !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%v: stderr missing %q:\n%s", tc.args, tc.want, stderr.String())
		}
		if !strings.Contains(stderr.String(), "Usage:") {
			t.Errorf("%v: stderr missing usage:\n%s", tc.args, stderr.String())
		}
		if strings.Contains(stderr.String(), "did you mean") {
			t.Errorf("%v: unexpected suggestion:\n%s", tc.args, stderr.String())
		}
	}
}

func TestSuggestFlagName(t *testing.T) {
	candidates := []string{"d", "device", "device-size", "force", "i", "image", "json", "mode", "y", "yes"}
	for name, want := range map[string]string{
		"imag":      "image",
		"IMAGE":     "image",
		"dev":       "device", // prefix: shortest match wins over device-size
		"devce":     "device",
		"jso":       "json",
		"forse":     "force",
		"bogusflag": "",
		"x":         "", // single letter: no suggestion
		"zz":        "",
	} {
		if got := suggestFlagName(name, candidates); got != want {
			t.Errorf("suggestFlagName(%q) = %q want %q", name, got, want)
		}
	}
}

func TestShellJoin(t *testing.T) {
	if got := shellJoin([]string{"--image", "ubuntu.iso"}); got != "--image ubuntu.iso" {
		t.Errorf("plain join = %q", got)
	}
	if got := shellJoin([]string{"--image", "my iso.iso"}); got != "--image 'my iso.iso'" {
		t.Errorf("quoted join = %q", got)
	}
	if got := shellJoin([]string{""}); got != "''" {
		t.Errorf("empty join = %q", got)
	}
}
