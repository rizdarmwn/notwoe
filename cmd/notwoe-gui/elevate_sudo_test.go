package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestSudoArgs(t *testing.T) {
	got := sudoArgs("/usr/bin/notwoe-gui", []string{"write-helper", "req.json", "prog.jsonl"})
	want := []string{"-S", "-p", "", "--", "/usr/bin/notwoe-gui", "write-helper", "req.json", "prog.jsonl"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sudoArgs = %v, want %v", got, want)
	}
}

// TestStartSudoHelperPlumbing exercises startSudoHelper against a fake
// sudo on PATH that verifies the password read from stdin (the way real
// sudo -S behaves) and then execs the "helper".
func TestStartSudoHelperPlumbing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake sudo is a POSIX shell script")
	}
	dir := t.TempDir()
	fakeExe := filepath.Join(dir, "fake-helper")
	if err := os.WriteFile(fakeExe, []byte("#!/bin/sh\nprintf '{\"finished\":true,\"result\":\"ok\"}\\n' >> \"$3\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeSudo := filepath.Join(dir, "sudo")
	sudoScript := "#!/bin/sh\nIFS= read -r pw || true\n[ \"$pw\" = \"testpw\" ] || { echo \"sudo: 1 incorrect password attempt\" >&2; exit 1; }\nshift 4\nexec \"$@\"\n"
	if err := os.WriteFile(fakeSudo, []byte(sudoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	prog := filepath.Join(dir, "prog.jsonl")
	wait, handled, err := startSudoHelper(fakeExe, []string{"write-helper", "req.json", prog}, "testpw")
	if err != nil || !handled {
		t.Fatalf("startSudoHelper handled=%v err=%v", handled, err)
	}
	if err := wait(); err != nil {
		t.Fatalf("wait with correct password: %v", err)
	}
	raw, err := os.ReadFile(prog)
	if err != nil || !strings.Contains(string(raw), `"ok"`) {
		t.Fatalf("progress file = %q err=%v", raw, err)
	}

	// Wrong password: sudo stderr must surface from wait.
	wait, handled, err = startSudoHelper(fakeExe, []string{"write-helper", "req.json", prog}, "wrongpw")
	if err != nil || !handled {
		t.Fatalf("startSudoHelper(wrong) handled=%v err=%v", handled, err)
	}
	if err := wait(); err == nil || !strings.Contains(err.Error(), "incorrect password") {
		t.Fatalf("wait with wrong password err=%v, want incorrect-password message", err)
	}
}

func TestSudoWaitErrorAuthFailed(t *testing.T) {
	werr := fmt.Errorf("exit status 1")
	err := sudoWaitError("sudo: 1 incorrect password attempt\n", werr)
	if !errors.Is(err, errAuthFailed) {
		t.Errorf("incorrect-password error = %v, want wrapped errAuthFailed", err)
	}
	if !strings.Contains(err.Error(), "incorrect password") {
		t.Errorf("error %q should retain sudo's message", err)
	}
	err = sudoWaitError("some other failure", werr)
	if errors.Is(err, errAuthFailed) {
		t.Errorf("generic failure classified as auth failed: %v", err)
	}
	if err := sudoWaitError("", werr); err != werr {
		t.Errorf("empty stderr: got %v want bare wait error", err)
	}
}
