package ps2mc

import (
	"encoding/binary"
	"fmt"
	"time"
)

// Magic bytes at start of superblock
const SuperblockMagic = "Sony PS2 Memory Card Format "

// Special FAT values
const (
	FATFree    = 0x00000000 // MSB clear = free
	FATEOFMask = 0x7FFFFFFF // mask to check if last cluster
	FATAllocBit = 0x80000000 // set when cluster is allocated
	FATEOF     = 0xFFFFFFFF // end of chain
)

// File mode flags
const (
	ModeRead      = 0x0001
	ModeWrite     = 0x0002
	ModeExecute   = 0x0004
	ModeProtected = 0x0008
	ModeFile      = 0x0010
	ModeDirectory = 0x0020
	ModeSubDir    = 0x0040 // subdirectory (not root)
	ModeCopied    = 0x0080
	Mode0400      = 0x0400
	ModePocketStn = 0x0800
	ModePSX       = 0x1000
	ModeHidden    = 0x2000
	ModeExists    = 0x8000
)

// Card type
const (
	CardTypePS2 = 2
)

// Card flags
const (
	FlagUseECC     = 0x01
	FlagBadBlock   = 0x08
	FlagEraseZeros = 0x10
)

// PS2Time is the 8-byte timestamp used in directory entries.
// All timestamps are in Japan Standard Time (UTC+9).
type PS2Time struct {
	_     uint8  // unused
	Sec   uint8
	Min   uint8
	Hour  uint8
	Day   uint8
	Month uint8
	Year  uint16
}

// ToTime converts a PS2Time to a Go time.Time (UTC).
func (t PS2Time) ToTime() time.Time {
	if t.Year == 0 {
		return time.Time{}
	}
	// PS2 timestamps are JST (UTC+9)
	jst := time.FixedZone("JST", 9*60*60)
	return time.Date(int(t.Year), time.Month(t.Month), int(t.Day),
		int(t.Hour), int(t.Min), int(t.Sec), 0, jst).UTC()
}

func (t PS2Time) String() string {
	if t.Year == 0 {
		return "0000-00-00 00:00:00"
	}
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d",
		t.Year, t.Month, t.Day, t.Hour, t.Min, t.Sec)
}

// Superblock is the first structure in a PS2 memory card (at page 0).
// Total size: 340 bytes (we read exactly what we need via offsets).
type Superblock struct {
	Magic           [28]byte  // 0x00  "Sony PS2 Memory Card Format "
	Version         [12]byte  // 0x1C  "1.2.0.0\0..."
	PageLen         uint16    // 0x28  bytes per page (512)
	PagesPerCluster uint16    // 0x2A  pages per cluster (2)
	PagesPerBlock   uint16    // 0x2C  pages per erase block (16)
	_               uint16    // 0x2E  unused (0xFF00)
	ClustersPerCard uint32    // 0x30  total clusters
	AllocOffset     uint32    // 0x34  first allocatable cluster
	AllocEnd        uint32    // 0x38  last allocatable cluster + 1
	RootDirCluster  uint32    // 0x3C  root dir first cluster (always 0)
	BackupBlock1    uint32    // 0x40
	BackupBlock2    uint32    // 0x44
	_               [8]byte   // 0x48  unused
	IFCList         [32]uint32 // 0x50  indirect FAT cluster numbers
	BadBlockList    [32]uint32 // 0xD0  bad block list
	CardType        uint8     // 0x150
	CardFlags       uint8     // 0x151
}

// ClusterSize returns the size of one cluster in bytes.
func (sb *Superblock) ClusterSize() uint32 {
	return uint32(sb.PageLen) * uint32(sb.PagesPerCluster)
}

// DirEntry is one directory entry (512 bytes total).
type DirEntry struct {
	Mode     uint16   // 0x00
	_        uint16   // 0x02  padding
	Length   uint32   // 0x04  bytes (file) or entry count (dir)
	Created  PS2Time  // 0x08
	Cluster  uint32   // 0x10  first cluster index (allocatable-relative)
	DirEntry uint32   // 0x14  parent dir entry index (for "." entries)
	Modified PS2Time  // 0x18
	Attr     uint32   // 0x20
	_        [28]byte // 0x24
	Name     [32]byte // 0x40
	_        [416]byte // 0x60  padding to reach 512 bytes
}

// NameStr returns the null-terminated name as a Go string.
func (d *DirEntry) NameStr() string {
	for i, b := range d.Name {
		if b == 0 {
			return string(d.Name[:i])
		}
	}
	return string(d.Name[:])
}

// IsDirectory returns true if this entry is a directory.
func (d *DirEntry) IsDirectory() bool {
	return d.Mode&ModeDirectory != 0
}

// IsFile returns true if this entry is a regular file.
func (d *DirEntry) IsFile() bool {
	return d.Mode&ModeFile != 0
}

// Exists returns true if this entry is in use.
func (d *DirEntry) Exists() bool {
	return d.Mode&ModeExists != 0
}

// IsHidden returns true if this entry is hidden.
func (d *DirEntry) IsHidden() bool {
	return d.Mode&ModeHidden != 0
}

// IsCopyProtected returns true if this entry is copy-protected.
func (d *DirEntry) IsCopyProtected() bool {
	return d.Mode&ModeProtected != 0
}

// ModeString returns a human-readable mode string.
func (d *DirEntry) ModeString() string {
	var t string
	if d.IsDirectory() {
		t = "d"
	} else {
		t = "-"
	}
	r := "-"
	if d.Mode&ModeRead != 0 {
		r = "r"
	}
	w := "-"
	if d.Mode&ModeWrite != 0 {
		w = "w"
	}
	p := "-"
	if d.IsCopyProtected() {
		p = "P"
	}
	h := "-"
	if d.IsHidden() {
		h = "H"
	}
	return t + r + w + p + h
}

// ParseSuperblock parses raw bytes into a Superblock struct.
// The raw slice must be at least 340 bytes.
func ParseSuperblock(raw []byte) (*Superblock, error) {
	if len(raw) < 340 {
		return nil, fmt.Errorf("superblock data too short: %d bytes", len(raw))
	}
	sb := &Superblock{}
	copy(sb.Magic[:], raw[0x00:0x1C])
	copy(sb.Version[:], raw[0x1C:0x28])
	sb.PageLen = binary.LittleEndian.Uint16(raw[0x28:])
	sb.PagesPerCluster = binary.LittleEndian.Uint16(raw[0x2A:])
	sb.PagesPerBlock = binary.LittleEndian.Uint16(raw[0x2C:])
	// 0x2E: skip unused
	sb.ClustersPerCard = binary.LittleEndian.Uint32(raw[0x30:])
	sb.AllocOffset = binary.LittleEndian.Uint32(raw[0x34:])
	sb.AllocEnd = binary.LittleEndian.Uint32(raw[0x38:])
	sb.RootDirCluster = binary.LittleEndian.Uint32(raw[0x3C:])
	sb.BackupBlock1 = binary.LittleEndian.Uint32(raw[0x40:])
	sb.BackupBlock2 = binary.LittleEndian.Uint32(raw[0x44:])
	// 0x48: skip 8 unknown bytes
	for i := 0; i < 32; i++ {
		sb.IFCList[i] = binary.LittleEndian.Uint32(raw[0x50+i*4:])
	}
	for i := 0; i < 32; i++ {
		sb.BadBlockList[i] = binary.LittleEndian.Uint32(raw[0xD0+i*4:])
	}
	sb.CardType = raw[0x150]
	sb.CardFlags = raw[0x151]
	return sb, nil
}

// ParseDirEntry parses 512 raw bytes into a DirEntry.
func ParseDirEntry(raw []byte) (*DirEntry, error) {
	if len(raw) < 512 {
		return nil, fmt.Errorf("dir entry data too short: %d bytes", len(raw))
	}
	d := &DirEntry{}
	d.Mode = binary.LittleEndian.Uint16(raw[0x00:])
	// 0x02: padding skip
	d.Length = binary.LittleEndian.Uint32(raw[0x04:])
	d.Created = parsePS2Time(raw[0x08:])
	d.Cluster = binary.LittleEndian.Uint32(raw[0x10:])
	d.DirEntry = binary.LittleEndian.Uint32(raw[0x14:])
	d.Modified = parsePS2Time(raw[0x18:])
	d.Attr = binary.LittleEndian.Uint32(raw[0x20:])
	// 0x24: 28 unused bytes
	copy(d.Name[:], raw[0x40:0x60])
	return d, nil
}

func parsePS2Time(b []byte) PS2Time {
	return PS2Time{
		Sec:   b[1],
		Min:   b[2],
		Hour:  b[3],
		Day:   b[4],
		Month: b[5],
		Year:  binary.LittleEndian.Uint16(b[6:]),
	}
}
