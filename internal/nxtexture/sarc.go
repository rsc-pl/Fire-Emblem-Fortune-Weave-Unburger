package nxtexture

import (
	"encoding/binary"
	"fmt"
)

// SARC is a NintendoWare archive: a header, a file-allocation table (SFAT), a
// name table (SFNT) and a data area. This implementation is intentionally
// limited to reading the member table and replacing one member's bytes when the
// replacement has exactly the original length, so every offset in the header,
// the table and the data area stays valid and every other member keeps its
// exact bytes.
const (
	sarcMagic = "SARC"
	sfatMagic = "SFAT"
	sfntMagic = "SFNT"
)

// SARCEntry is one member of the archive.
type SARCEntry struct {
	Name   string
	Hash   uint32
	Flags  uint32
	Start  int64
	End    int64
	IsDir  bool
	offset int64
}

// Size returns the member's byte length.
func (e SARCEntry) Size() int64 { return e.End - e.Start }

// SARCArchive is a parsed archive that can be mutated member-by-member.
type SARCArchive struct {
	raw        []byte
	ByteOrder  binary.ByteOrder
	HeaderLen  int
	DataOffset int
	Version    uint16
	Entries    []SARCEntry
}

// ParseSARC parses the header, the SFAT node table and the SFNT name table.
func ParseSARC(data []byte) (*SARCArchive, error) {
	if len(data) < 0x20 {
		return nil, fmt.Errorf("SARC file is %d bytes, too short for a header", len(data))
	}
	if string(data[:4]) != sarcMagic {
		return nil, fmt.Errorf("not a SARC file: magic %q", data[:4])
	}
	var order binary.ByteOrder
	switch {
	case data[6] == 0xFF && data[7] == 0xFE:
		order = binary.LittleEndian
	case data[6] == 0xFE && data[7] == 0xFF:
		order = binary.BigEndian
	default:
		return nil, fmt.Errorf("SARC byte-order mark is invalid: %02x%02x", data[6], data[7])
	}
	headerLen := int(order.Uint16(data[4:]))
	fileSize := order.Uint32(data[8:])
	dataOffset := int(order.Uint32(data[12:]))
	version := order.Uint16(data[16:])
	if headerLen < 0x14 || headerLen > len(data) {
		return nil, fmt.Errorf("SARC header length %d is invalid", headerLen)
	}
	if int64(fileSize) != int64(len(data)) {
		return nil, fmt.Errorf("SARC declares %d bytes but the file is %d", fileSize, len(data))
	}
	if dataOffset < headerLen || dataOffset > len(data) {
		return nil, fmt.Errorf("SARC data offset %d is invalid", dataOffset)
	}
	sfat := headerLen
	if sfat+12 > len(data) || string(data[sfat:sfat+4]) != sfatMagic {
		return nil, fmt.Errorf("SARC SFAT table is missing at %#x", sfat)
	}
	nodesOff := sfat + int(order.Uint16(data[sfat+4:]))
	count := int(order.Uint16(data[sfat+6:]))
	sfnt := nodesOff + count*16
	if sfnt+8 > len(data) || string(data[sfnt:sfnt+4]) != sfntMagic {
		return nil, fmt.Errorf("SARC SFNT name table is missing at %#x", sfnt)
	}
	strBase := sfnt + int(order.Uint16(data[sfnt+4:]))
	a := &SARCArchive{
		raw:        append([]byte(nil), data...),
		ByteOrder:  order,
		HeaderLen:  headerLen,
		DataOffset: dataOffset,
		Version:    version,
		Entries:    make([]SARCEntry, 0, count),
	}
	for i := 0; i < count; i++ {
		node := sfat + 12 + i*16
		if node+16 > len(data) {
			return nil, fmt.Errorf("SARC node %d is outside the file", i)
		}
		hash := order.Uint32(data[node:])
		attrs := order.Uint32(data[node+4:])
		start := order.Uint32(data[node+8:])
		end := order.Uint32(data[node+12:])
		// Attributes bit 24 marks a file node; the low 24 bits hold the name
		// offset inside the SFNT name blob in units of four bytes.
		nameOff := strBase + int(attrs&0xFFFFFF)*4
		if nameOff >= len(data) {
			return nil, fmt.Errorf("SARC node %d name offset is outside the file", i)
		}
		nameEnd := nameOff
		for nameEnd < len(data) && data[nameEnd] != 0 {
			nameEnd++
		}
		if nameEnd >= len(data) {
			return nil, fmt.Errorf("SARC node %d name is not terminated", i)
		}
		absStart := int64(dataOffset) + int64(start)
		absEnd := int64(dataOffset) + int64(end)
		if absEnd > int64(len(data)) || absStart > absEnd {
			return nil, fmt.Errorf("SARC node %d range %d..%d is outside the file", i, absStart, absEnd)
		}
		a.Entries = append(a.Entries, SARCEntry{
			Name:   string(data[nameOff:nameEnd]),
			Hash:   hash,
			Flags:  attrs,
			Start:  absStart,
			End:    absEnd,
			IsDir:  attrs&0x01000000 == 0,
			offset: int64(start),
		})
	}
	return a, nil
}

// Member returns the single regular file member with the exact name.
func (a *SARCArchive) Member(name string) (*SARCEntry, error) {
	var found *SARCEntry
	for i := range a.Entries {
		e := &a.Entries[i]
		if e.IsDir || e.Name != name {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("SARC contains %q more than once", name)
		}
		found = e
	}
	if found == nil {
		return nil, fmt.Errorf("SARC does not contain %q", name)
	}
	return found, nil
}

// ReadMember returns a copy of one member's bytes.
func (a *SARCArchive) ReadMember(name string) ([]byte, error) {
	e, err := a.Member(name)
	if err != nil {
		return nil, err
	}
	out := make([]byte, e.Size())
	copy(out, a.raw[e.Start:e.End])
	return out, nil
}

// ExactlyOneFile reports whether the archive has exactly one regular member and
// no directory entries. The shipped Layout/Textures archive satisfies this; a
// general SARC would need member-by-member handling instead.
func (a *SARCArchive) ExactlyOneFile() bool {
	files, dirs := 0, 0
	for _, e := range a.Entries {
		if e.IsDir {
			dirs++
			continue
		}
		files++
	}
	return files == 1 && dirs == 0
}

// ReplaceMember overwrites one member's bytes in place. The replacement must
// have exactly the original length so no offset, table entry or trailing byte
// changes.
func (a *SARCArchive) ReplaceMember(name string, data []byte) error {
	e, err := a.Member(name)
	if err != nil {
		return err
	}
	if int64(len(data)) != e.Size() {
		return fmt.Errorf("%s: replacement is %d bytes, the archive member is %d", name, len(data), e.Size())
	}
	copy(a.raw[e.Start:e.End], data)
	return nil
}

// Bytes returns the archive bytes.
func (a *SARCArchive) Bytes() []byte { return a.raw }
