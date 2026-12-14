package aidetect

import (
	"debug/pe"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
)

// resVersion is the resource type of a version resource (RT_VERSION).
const resVersion = 16

const (
	fixedInfoSignature = 0xFEEF04BD
	maxVersionBlob     = 64 << 10
	maxResourceDepth   = 4
)

var errNoVersion = errors.New("no version resource")

// readFileVersion returns the four-part file version in a PE file's version
// resource (VS_FIXEDFILEINFO). It reads the headers and the .rsrc section
// only, never executes the file, and bounds every offset it follows.
func readFileVersion(path string) ([4]uint16, error) {
	f, err := pe.Open(path)
	if err != nil {
		return [4]uint16{}, err
	}
	defer func() { _ = f.Close() }()
	for _, s := range f.Sections {
		if s.Name != ".rsrc" {
			continue
		}
		data, err := s.Data()
		if err != nil {
			return [4]uint16{}, err
		}
		return versionFromResources(data, s.VirtualAddress)
	}
	return [4]uint16{}, errNoVersion
}

// versionFromResources walks the resource tree in rsrc, whose first byte sits
// at virtual address base, down to the first version resource.
func versionFromResources(rsrc []byte, base uint32) ([4]uint16, error) {
	entry, err := versionDataEntry(rsrc)
	if err != nil {
		return [4]uint16{}, err
	}
	le := binary.LittleEndian
	// A data entry: RVA, size, code page, reserved.
	if uint64(entry)+16 > uint64(len(rsrc)) {
		return [4]uint16{}, errNoVersion
	}
	rva, size := le.Uint32(rsrc[entry:]), le.Uint32(rsrc[entry+4:])
	if rva < base || size > maxVersionBlob || uint64(rva-base)+uint64(size) > uint64(len(rsrc)) {
		return [4]uint16{}, errNoVersion
	}
	return fixedFileVersion(rsrc[rva-base : rva-base+size])
}

// versionDataEntry follows the first RT_VERSION entry, then the first entry
// of each level below it, to the offset of a data entry.
func versionDataEntry(rsrc []byte) (uint32, error) {
	off := uint32(0)
	for depth := range maxResourceDepth {
		entries, err := resourceEntries(rsrc, off)
		if err != nil {
			return 0, err
		}
		if depth == 0 {
			entries = slices.DeleteFunc(entries, func(e resourceEntry) bool { return e.id != resVersion })
		}
		if len(entries) == 0 {
			return 0, errNoVersion
		}
		next := entries[0].offset
		if next&0x80000000 == 0 {
			return next, nil
		}
		off = next &^ 0x80000000
	}
	return 0, errNoVersion
}

type resourceEntry struct {
	id     uint32
	offset uint32
}

func resourceEntries(rsrc []byte, off uint32) ([]resourceEntry, error) {
	le := binary.LittleEndian
	if uint64(off)+16 > uint64(len(rsrc)) {
		return nil, errNoVersion
	}
	n := uint32(le.Uint16(rsrc[off+12:])) + uint32(le.Uint16(rsrc[off+14:]))
	start := off + 16
	if uint64(start)+uint64(n)*8 > uint64(len(rsrc)) {
		return nil, errNoVersion
	}
	out := make([]resourceEntry, 0, n)
	for i := range n {
		e := start + i*8
		out = append(out, resourceEntry{id: le.Uint32(rsrc[e:]), offset: le.Uint32(rsrc[e+4:])})
	}
	return out, nil
}

// fixedFileVersion finds VS_FIXEDFILEINFO in a VS_VERSIONINFO blob.
func fixedFileVersion(blob []byte) ([4]uint16, error) {
	le := binary.LittleEndian
	for i := 0; i+16 <= len(blob); i += 4 {
		if le.Uint32(blob[i:]) != fixedInfoSignature {
			continue
		}
		ms, ls := le.Uint32(blob[i+8:]), le.Uint32(blob[i+12:])
		return [4]uint16{uint16(ms >> 16), uint16(ms & 0xffff), uint16(ls >> 16), uint16(ls & 0xffff)}, nil
	}
	return [4]uint16{}, errNoVersion
}

// serverVersion names an AssettoServer build by its first three parts:
// the fourth is a build counter.
func serverVersion(v [4]uint16) string {
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
}

// pluginVersion is the file version, without a trailing zero part.
func pluginVersion(v [4]uint16) string {
	s := serverVersion(v)
	if v[3] != 0 {
		s += "." + strconv.Itoa(int(v[3]))
	}
	return s
}

// statKey identifies the state of a file for caching its version.
type statKey struct {
	size    int64
	modTime int64
}

func keyOf(path string) (statKey, error) {
	info, err := os.Stat(path)
	if err != nil {
		return statKey{}, err
	}
	return statKey{info.Size(), info.ModTime().UnixNano()}, nil
}
