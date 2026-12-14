//go:build darwin

package notwoe

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	dkioGetBlockSize  = 0x80046418 // _IOR('d', 24, uint32_t)
	dkioGetBlockCount = 0x80086419 // _IOR('d', 25, uint64_t)
)

var diskWholeRe = regexp.MustCompile(`^disk\d+$`)

func ListDevices() ([]DeviceInfo, error) {
	names := diskIdentifiersFromList()
	if len(names) == 0 {
		// Fallback: scan /dev for whole disks.
		entries, err := os.ReadDir("/dev")
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if diskWholeRe.MatchString(e.Name()) {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
	}
	var out []DeviceInfo
	for _, id := range names {
		// List the block device, not the raw /dev/r<id> twin: the raw
		// device is a character device, which every frontend refuses
		// before writing, and the mount/partition safety checks key
		// off /dev/diskN naming (diskutil and mount report that form).
		path := "/dev/" + id
		info := DeviceInfo{Name: id, Path: path}
		if props, err := diskutilInfo(id); err == nil {
			if v, ok := props["Size"].(int64); ok {
				info.Size = v
			}
			if s, ok := props["Media Name"].(string); ok {
				info.Model = s
			}
			if s, ok := props["Removable Media"].(string); ok && strings.Contains(strings.ToLower(s), "removable") {
				info.Removable = true
			}
			if b, ok := props["Removable Media"].(bool); ok {
				info.Removable = b
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func diskIdentifiersFromList() []string {
	out, err := exec.Command("diskutil", "list", "external", "physical").Output()
	if err != nil {
		return nil
	}
	var names []string
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "/dev/") {
			fields := strings.Fields(line)
			if len(fields) > 0 {
				names = append(names, strings.TrimPrefix(fields[0], "/dev/"))
			}
		}
	}
	return names
}

func diskutilInfo(id string) (map[string]any, error) {
	out, err := exec.Command("diskutil", "info", "-plist", "/dev/"+id).Output()
	if err != nil {
		return nil, err
	}
	return parsePlistDict(out)
}

// parsePlistDict parses the simple plist dialect emitted by diskutil using
// only encoding/xml.
func parsePlistDict(data []byte) (map[string]any, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	// find plist start
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "plist" {
			break
		}
	}
	v, err := parsePlistValue(dec)
	if err != nil {
		return nil, err
	}
	if m, ok := v.(map[string]any); ok {
		return m, nil
	}
	return nil, fmt.Errorf("plist root is not a dict")
}

func parsePlistValue(dec *xml.Decoder) (any, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok {
			return parsePlistElement(dec, se)
		}
	}
}

// parsePlistElement parses a value whose start element was just consumed.
func parsePlistElement(dec *xml.Decoder, se xml.StartElement) (any, error) {
	switch se.Name.Local {
	case "dict":
		m := map[string]any{}
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.EndElement:
				return m, nil
			case xml.StartElement:
				if t.Name.Local == "key" {
					key, err := readPlistText(dec)
					if err != nil {
						return nil, err
					}
					val, err := parsePlistValue(dec)
					if err != nil {
						return nil, err
					}
					m[key] = val
				} else {
					if _, err := parsePlistElement(dec, t); err != nil {
						return nil, err
					}
				}
			}
		}
	case "array":
		var arr []any
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.EndElement:
				return arr, nil
			case xml.StartElement:
				v, err := parsePlistElement(dec, t)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
		}
	case "string":
		return readPlistText(dec)
	case "integer":
		s, err := readPlistText(dec)
		if err != nil {
			return nil, err
		}
		n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		return n, nil
	case "real":
		s, err := readPlistText(dec)
		return strings.TrimSpace(s), err
	case "true":
		if _, err := readPlistText(dec); err != nil {
			return nil, err
		}
		return true, nil
	case "false":
		if _, err := readPlistText(dec); err != nil {
			return nil, err
		}
		return false, nil
	default:
		if _, err := readPlistText(dec); err != nil {
			return nil, err
		}
		return nil, nil
	}
}

// readPlistText reads character data until the end of the current element
// (whose start tag was just consumed).
func readPlistText(dec *xml.Decoder) (string, error) {
	var sb strings.Builder
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return sb.String(), err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
			if depth == 0 {
				return sb.String(), nil
			}
		case xml.CharData:
			if depth == 1 {
				sb.Write([]byte(t))
			}
		}
	}
	return sb.String(), nil
}

func platformBlockSize(f *os.File) (int64, error) {
	var blockSize uint32
	var blockCount uint64
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(dkioGetBlockSize), uintptr(unsafe.Pointer(&blockSize)))
	if errno != 0 {
		return 0, errno
	}
	_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(dkioGetBlockCount), uintptr(unsafe.Pointer(&blockCount)))
	if errno != 0 {
		return 0, errno
	}
	return int64(blockSize) * int64(blockCount), nil
}

// rereadPartitionsOS asks DiskArbitration to rescan the disk by verifying
// it; this makes macOS re-read the partition map after a raw-disks write.
func rereadPartitionsOS(f *os.File) {
	dev := strings.TrimPrefix(f.Name(), "/dev/r")
	dev = strings.TrimPrefix(dev, "/dev/")
	if dev == "" {
		return
	}
	_ = exec.Command("diskutil", "verifyDisk", "/dev/"+dev).Run()
}

func deviceMounts(_ string) ([]mountInfo, error) {
	out, err := exec.Command("mount").Output()
	if err != nil {
		return nil, err
	}
	return parseDarwinMount(string(out)), nil
}

func parseDarwinMount(text string) []mountInfo {
	var mounts []mountInfo
	for line := range strings.SplitSeq(text, "\n") {
		// "/dev/disk4s1 on /Volumes/USB (exfat, local, nodev...)"
		srcPart, rest, ok := strings.Cut(line, " on ")
		if !ok || srcPart == "" {
			continue
		}
		src := strings.TrimSpace(srcPart)
		target := rest
		if t, _, ok := strings.Cut(rest, " ("); ok {
			target = t
		}
		mounts = append(mounts, mountInfo{Source: src, Target: strings.TrimSpace(target)})
	}
	return mounts
}
