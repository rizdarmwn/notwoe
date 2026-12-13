//go:build linux

package main

import (
	"reflect"
	"testing"
)

func TestPkexecArgs(t *testing.T) {
	got := pkexecArgs("/usr/bin/notwoe-gui", []string{"--flag", "x y"})
	want := []string{"/usr/bin/notwoe-gui", "--flag", "x y"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pkexecArgs = %v, want %v", got, want)
	}
	if got := pkexecArgs("/bin/app", nil); len(got) != 1 || got[0] != "/bin/app" {
		t.Errorf("pkexecArgs no args = %v", got)
	}
}
