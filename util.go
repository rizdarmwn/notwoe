package notwoe

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// Small binary helpers. Getters are bounds-safe (return 0 out of range) so
// parsers can never panic on malformed input; callers validate lengths
// where a short buffer must be an error.

func u16le(b []byte, off int) uint16 {
	if off < 0 || off+2 > len(b) {
		return 0
	}
	return uint16(b[off]) | uint16(b[off+1])<<8
}

func u32le(b []byte, off int) uint32 {
	if off < 0 || off+4 > len(b) {
		return 0
	}
	return uint32(b[off]) | uint32(b[off+1])<<8 | uint32(b[off+2])<<16 | uint32(b[off+3])<<24
}

func u64le(b []byte, off int) uint64 {
	if off < 0 || off+8 > len(b) {
		return 0
	}
	return uint64(u32le(b, off)) | uint64(u32le(b, off+4))<<32
}

func put16le(b []byte, off int, v uint16) {
	b[off] = byte(v)
	b[off+1] = byte(v >> 8)
}

func put32le(b []byte, off int, v uint32) {
	b[off] = byte(v)
	b[off+1] = byte(v >> 8)
	b[off+2] = byte(v >> 16)
	b[off+3] = byte(v >> 24)
}

func put64le(b []byte, off int, v uint64) {
	put32le(b, off, uint32(v))
	put32le(b, off+4, uint32(v>>32))
}

func alignUpInt64(x, a int64) int64 {
	if a <= 0 {
		return x
	}
	return (x + a - 1) &^ (a - 1)
}

func alignUpUint64(x, a uint64) uint64 {
	if a == 0 {
		return x
	}
	return (x + a - 1) &^ (a - 1)
}

// --- GUID (GPT mixed-endian) -------------------------------------------------

type GUID [16]byte

func (g GUID) String() string {
	d1 := u32le(g[:], 0)
	d2 := u16le(g[:], 4)
	d3 := u16le(g[:], 6)
	return fmt.Sprintf("%08X-%04X-%04X-%02X%02X-%02X%02X%02X%02X%02X%02X",
		d1, d2, d3, g[8], g[9], g[10], g[11], g[12], g[13], g[14], g[15])
}

func parseGUID(s string) (GUID, error) {
	var g GUID
	parts := strings.Split(s, "-")
	if len(parts) != 5 {
		return g, fmt.Errorf("invalid GUID %q", s)
	}
	want := []int{8, 4, 4, 4, 12}
	var raw []byte
	for i, p := range parts {
		if len(p) != want[i] {
			return g, fmt.Errorf("invalid GUID %q", s)
		}
		for j := 0; j < len(p); j += 2 {
			var v int
			_, err := fmt.Sscanf(p[j:j+2], "%02x", &v)
			if err != nil {
				return g, fmt.Errorf("invalid GUID %q", s)
			}
			raw = append(raw, byte(v))
		}
	}
	// raw is in canonical textual order (most significant byte first);
	// GPT stores the first three fields little-endian.
	put32le(g[:], 0, uint32(raw[0])<<24|uint32(raw[1])<<16|uint32(raw[2])<<8|uint32(raw[3]))
	put16le(g[:], 4, uint16(raw[4])<<8|uint16(raw[5]))
	put16le(g[:], 6, uint16(raw[6])<<8|uint16(raw[7]))
	copy(g[8:], raw[8:16])
	return g, nil
}

var (
	guidESPSys    = mustGUID("C12A7328-F81F-11D2-BA4B-00A0C93EC93B")
	guidBasicData = mustGUID("EBD0A0A2-B9E5-4433-87C0-68B6B6B673A6")
)

func mustGUID(s string) GUID {
	g, err := parseGUID(s)
	if err != nil {
		panic(err)
	}
	return g
}

// --- DOS date/time (FAT) -----------------------------------------------------

func dosDateTime(t time.Time) (date, tm uint16) {
	y := t.Year()
	if y < 1980 {
		y, t = 1980, time.Date(1980, 1, 1, 0, 0, 0, 0, t.Location())
	}
	if y > 2107 {
		y = 2107
	}
	date = uint16(y-1980)<<9 | uint16(t.Month())<<5 | uint16(t.Day())
	tm = uint16(t.Hour())<<11 | uint16(t.Minute())<<5 | uint16(t.Second()/2)
	return date, tm
}

func dosToTime(date, tm uint16) time.Time {
	y := int(date>>9) + 1980
	m := time.Month((date >> 5) & 0x0F)
	d := int(date & 0x1F)
	hh := int(tm >> 11)
	mm := int((tm >> 5) & 0x3F)
	ss := int(tm&0x1F) * 2
	if y == 1980 && m == 0 {
		return time.Time{}
	}
	if m < 1 {
		m = 1
	}
	if d < 1 {
		d = 1
	}
	return time.Date(y, m, d, hh, mm, ss, 0, time.UTC)
}

// exfatTimeCS returns the 10ms-increment byte for a timestamp.
func exfatTimeCS(t time.Time) byte {
	return byte((t.Second()%2)*100 + t.Nanosecond()/10_000_000)
}

// --- UTF-16 helpers ----------------------------------------------------------

func utf16DecodeBE(b []byte) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+2 <= len(b); i += 2 {
		u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
	}
	return string(utf16.Decode(u))
}

// --- human readable sizes ----------------------------------------------------

func FormatBytes(n int64) string {
	if n < 0 {
		return fmt.Sprintf("%d B", n)
	}
	const unit = 1024
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	i := 0
	v := float64(n)
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// normalizeLatinDigits maps localized digits to ASCII: Arabic-Indic
// (٠-٩), Extended Arabic-Indic (۰-۹), and fullwidth (０-９) digits,
// plus the Arabic decimal separator (٫) to '.' and the thousands
// separator (٬) dropped. Size fields in Arabic locales otherwise
// reject perfectly reasonable input.
func normalizeLatinDigits(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= '٠' && r <= '٩':
			return '0' + (r - '٠')
		case r >= '۰' && r <= '۹':
			return '0' + (r - '۰')
		case r >= '０' && r <= '９':
			return '0' + (r - '０')
		case r == '٫':
			return '.'
		case r == '٬':
			return -1
		default:
			return r
		}
	}, s)
}

// ParseSize parses a size like "512MiB", "2G", "1024" (bytes). Suffixes are
// binary (1024-based): B, K/KB/KiB, M/MB/MiB, G/GB/GiB, T/TB/TiB. Digits
// in Arabic-Indic, Extended Arabic-Indic, or fullwidth form are accepted
// and normalized to ASCII.
func ParseSize(s string) (int64, error) {
	s = normalizeLatinDigits(strings.TrimSpace(s))
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	orig := s
	mult := int64(1)
	upper := strings.ToUpper(s)
	for _, suf := range []struct {
		s string
		m int64
	}{
		{"TIB", 1 << 40}, {"TB", 1 << 40}, {"T", 1 << 40},
		{"GIB", 1 << 30}, {"GB", 1 << 30}, {"G", 1 << 30},
		{"MIB", 1 << 20}, {"MB", 1 << 20}, {"M", 1 << 20},
		{"KIB", 1 << 10}, {"KB", 1 << 10}, {"K", 1 << 10},
		{"B", 1},
	} {
		if strings.HasSuffix(upper, suf.s) {
			mult = suf.m
			s = strings.TrimSpace(s[:len(s)-len(suf.s)])
			break
		}
	}
	if s == "" {
		return 0, fmt.Errorf("invalid size %q", orig)
	}
	// allow a decimal mantissa
	var val float64
	hasDot := strings.Contains(s, ".")
	if hasDot {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid size %q", orig)
		}
		val = v
	} else {
		var iv int64
		neg := false
		t := s
		if strings.HasPrefix(t, "-") {
			neg = true
			t = t[1:]
		}
		for _, r := range t {
			if r < '0' || r > '9' {
				return 0, fmt.Errorf("invalid size %q", orig)
			}
			iv = iv*10 + int64(r-'0')
		}
		if neg {
			iv = -iv
		}
		val = float64(iv)
	}
	out := int64(val * float64(mult))
	return out, nil
}

// sanitizeVolumeLabel returns at most maxRunes runes, replacing control and
// separator characters with '_'.
func sanitizeLabel(s string, maxRunes int) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			break
		}
		if r < 0x20 || strings.ContainsRune(`"*/:<>?\|`, r) {
			r = '_'
		}
		b.WriteRune(r)
		n++
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return ""
	}
	return out
}
