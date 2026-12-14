package notwoe

import "testing"

func TestListedDeviceSize(t *testing.T) {
	devs := []DeviceInfo{
		{Name: "sdb", Path: "/dev/sdb", Size: 32 << 30},
		{Name: "sdc", Path: "/dev/sdc", Size: 0},
	}
	if size, ok := listedDeviceSize(devs, "/dev/sdb"); !ok || size != 32<<30 {
		t.Errorf("listedDeviceSize(/dev/sdb) = %d, %v; want %d, true", size, ok, int64(32<<30))
	}
	// An unlisted or zero-size device must not fabricate a size: the
	// caller keeps the original permission error.
	if _, ok := listedDeviceSize(devs, "/dev/sdc"); ok {
		t.Errorf("zero-size device reported a size")
	}
	if _, ok := listedDeviceSize(devs, "/dev/sdz"); ok {
		t.Errorf("unlisted device reported a size")
	}
	// Disk-image files are never in the listing.
	if _, ok := listedDeviceSize(devs, "disk.img"); ok {
		t.Errorf("disk-image file reported a listed size")
	}
}
