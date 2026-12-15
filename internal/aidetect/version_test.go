package aidetect

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf16"
)

// buildPE returns a minimal PE32+ file whose only section is a .rsrc holding a
// version resource with the given fixed file version. A nil version leaves the
// resource tree empty.
func buildPE(ver *[4]uint16) []byte {
	const rawOff, rva = 0x200, 0x1000
	le := binary.LittleEndian
	rsrc := make([]byte, 0, 256)
	u16 := func(v uint16) { rsrc = le.AppendUint16(rsrc, v) }
	u32 := func(v uint32) { rsrc = le.AppendUint32(rsrc, v) }
	dir := func(entries int) {
		u32(0)
		u32(0)
		u16(0)
		u16(0)
		u16(0)
		u16(uint16(entries))
	}
	if ver == nil {
		dir(0)
	} else {
		dir(1)
		u32(16)
		u32(0x80000000 | 24) // RT_VERSION -> subdirectory
		dir(1)
		u32(1)
		u32(0x80000000 | 48)
		dir(1)
		u32(0x409)
		u32(72) // data entry
		u32(rva + 88)
		u32(40 + 52)
		u32(0)
		u32(0)
		// VS_VERSIONINFO
		u16(40 + 52)
		u16(52)
		u16(0)
		for _, c := range utf16.Encode([]rune("VS_VERSION_INFO\x00")) {
			u16(c)
		}
		u16(0) // pad to a 4-byte boundary
		u32(0xFEEF04BD)
		u32(0x10000)
		u32(uint32(ver[0])<<16 | uint32(ver[1]))
		u32(uint32(ver[2])<<16 | uint32(ver[3]))
		for range 9 {
			u32(0)
		}
	}
	f := make([]byte, rawOff)
	copy(f, "MZ")
	le.PutUint32(f[0x3c:], 0x40)
	copy(f[0x40:], "PE\x00\x00")
	h := f[0x44:]
	le.PutUint16(h[0:], 0x8664)
	le.PutUint16(h[2:], 1)    // sections
	le.PutUint16(h[16:], 240) // optional header size
	le.PutUint16(h[18:], 0x22)
	o := f[0x44+20:]
	le.PutUint16(o[0:], 0x20b)
	le.PutUint32(o[108:], 16)
	s := f[0x44+20+240:]
	copy(s, ".rsrc")
	le.PutUint32(s[8:], uint32(len(rsrc)))
	le.PutUint32(s[12:], rva)
	le.PutUint32(s[16:], uint32(len(rsrc)))
	le.PutUint32(s[20:], rawOff)
	le.PutUint32(s[36:], 0x40000040)
	return append(f, rsrc...)
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadFileVersion(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.exe")
	writeFile(t, p, buildPE(&[4]uint16{0, 0, 54, 26}))
	got, err := readFileVersion(p)
	if err != nil || got != [4]uint16{0, 0, 54, 26} {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestReadFileVersionRefusesGarbage(t *testing.T) {
	good := buildPE(&[4]uint16{1, 2, 3, 4})
	for name, data := range map[string][]byte{
		"empty":         {},
		"text":          []byte("not an executable at all"),
		"mz only":       []byte("MZ" + string(make([]byte, 100))),
		"truncated":     good[:len(good)-40],
		"cut in header": good[:0x80],
		"no version":    buildPE(nil),
	} {
		p := filepath.Join(t.TempDir(), "x")
		writeFile(t, p, data)
		if v, err := readFileVersion(p); err == nil {
			t.Errorf("%s: got %v, want an error", name, v)
		}
	}
	if _, err := readFileVersion(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing file gave no error")
	}
}

func TestFormatVersions(t *testing.T) {
	for _, tc := range []struct {
		in           [4]uint16
		server, file string
	}{
		{[4]uint16{0, 0, 54, 26}, "0.0.54", "0.0.54.26"},
		{[4]uint16{0, 7, 0, 0}, "0.7.0", "0.7.0"},
		{[4]uint16{0, 0, 55, 0}, "0.0.55", "0.0.55"},
	} {
		if got := serverVersion(tc.in); got != tc.server {
			t.Errorf("serverVersion(%v) = %q, want %q", tc.in, got, tc.server)
		}
		if got := pluginVersion(tc.in); got != tc.file {
			t.Errorf("pluginVersion(%v) = %q, want %q", tc.in, got, tc.file)
		}
	}
}

// ACH_REAL_SERVER_DIR names a real AssettoServer folder, for a manual check
// against genuine binaries; the test is skipped without it.
func TestRealBinaries(t *testing.T) {
	dir := os.Getenv("ACH_REAL_SERVER_DIR")
	if dir == "" {
		t.Skip("set ACH_REAL_SERVER_DIR to check real binaries")
	}
	v, err := readFileVersion(filepath.Join(dir, "AssettoServer.exe"))
	if err != nil || serverVersion(v) != "0.0.54" {
		t.Errorf("AssettoServer.exe = %v, %v", v, err)
	}
	if v, err := readFileVersion(filepath.Join(dir, "plugins", "RubberbandPlugin", "RubberbandPlugin.dll")); err != nil || pluginVersion(v) != "0.7.0" {
		t.Errorf("RubberbandPlugin.dll = %v, %v", v, err)
	}
}

func osChtimes(path string, t time.Time) error { return os.Chtimes(path, t, t) }
