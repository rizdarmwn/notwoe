//go:build linux

package notwoe

import "testing"

func TestParseProcPartitions(t *testing.T) {
	text := "major minor  #blocks  name\n" +
		"   8        0  234441352 sda\n" +
		"   8        1   1048576 sda1\n" +
		" 259        0  250059096 nvme0n1\n" +
		"\n   7        0     262144 loop0\n"
	m := parseProcPartitions(text)
	if m["sda"] != 234441352*1024 {
		t.Errorf("sda=%d", m["sda"])
	}
	if m["nvme0n1"] != 250059096*1024 {
		t.Errorf("nvme=%d", m["nvme0n1"])
	}
	if _, ok := m["#blocks"]; ok {
		t.Errorf("header parsed as device")
	}
}

func TestParseProcMounts(t *testing.T) {
	text := "/dev/sda2 / ext4 rw,relatime 0 1\n" +
		"/dev/sdb1 /media/My\\040USB vfat rw 0 0\n" +
		"proc /proc proc rw,nosuid 0 0\n"
	mounts := parseProcMounts(text)
	if len(mounts) != 3 {
		t.Fatalf("got %d mounts", len(mounts))
	}
	aff := mountsAffecting(mounts, "/dev/sdb")
	if len(aff) != 1 || aff[0].Target != "/media/My USB" {
		t.Errorf("sdb mounts=%+v", aff)
	}
	if !mountContainsRoot(mountsAffecting(mounts, "/dev/sda")) {
		t.Errorf("root mount not detected for sda")
	}
	if mountContainsRoot(mountsAffecting(mounts, "/dev/sdb")) {
		t.Errorf("sdb falsely contains root")
	}
}
