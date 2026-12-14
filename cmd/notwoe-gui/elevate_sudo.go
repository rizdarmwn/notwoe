package main

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// errAuthFailed marks an elevation failure caused by a wrong password,
// so the GUI can reopen its password dialog for another attempt instead
// of treating it as a terminal write error.
var errAuthFailed = errors.New("authentication failed")

// errAuthReopened is returned internally when an elevated attempt with
// the warning dialog's password was rejected and the password dialog
// has been reopened for another try: the caller stops without touching
// the status line.
var errAuthReopened = errors.New("password dialog reopened")

// sudoWaitError converts a sudo process failure into an error, tagging
// password failures with errAuthFailed.
func sudoWaitError(stderr string, werr error) error {
	msg := strings.TrimSpace(stderr)
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "incorrect password") ||
		strings.Contains(lower, "try again") ||
		strings.Contains(lower, "a password is required") ||
		strings.Contains(lower, "authentication failed") {
		if msg != "" {
			return fmt.Errorf("%w: %s", errAuthFailed, msg)
		}
		return errAuthFailed
	}
	if msg != "" {
		return fmt.Errorf("%s: %w", msg, werr)
	}
	return werr
}

// sudoArgs builds the argv for running exe under sudo with the password
// read from stdin (-S) and no prompt text (-p "").
func sudoArgs(exe string, args []string) []string {
	out := []string{"-S", "-p", "", "--", exe}
	return append(out, args...)
}

// startSudoHelper launches exe elevated via `sudo -S`, feeding password
// (collected in the app's own MyGo dialog) on stdin. handled is false
// when sudo is not installed, so callers can fall back to their system
// prompt (pkexec / osascript). The password buffer is cleared once the
// helper exits.
func startSudoHelper(exe string, args []string, password string) (wait func() error, handled bool, err error) {
	sudoPath, err := exec.LookPath("sudo")
	if err != nil {
		return nil, false, nil
	}
	pw := []byte(password + "\n")
	cmd := exec.Command(sudoPath, sudoArgs(exe, args)...)
	cmd.Stdin = bytes.NewReader(pw)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, true, fmt.Errorf("starting elevated writer: %w", err)
	}
	return func() error {
		defer clear(pw)
		if werr := cmd.Wait(); werr != nil {
			return sudoWaitError(stderr.String(), werr)
		}
		return nil
	}, true, nil
}
