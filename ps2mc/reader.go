package ps2mc

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
)

// MemCard represents an open PS2 memory card image.
type MemCard struct {
	f         io.ReaderAt
	closer    io.Closer
	SB        *Superblock
	fat       []uint32 // cached flat FAT table (indexed by allocatable cluster)
	spareSize int64    // 16 if the image includes spare bytes per page, 0 otherwise
	SpareSize int64    // exported copy for callers

	tracer *Tracer // non-nil while a read trace is being recorded
}

// Open opens a PS2 memory card image file and parses its superblock.
func Open(path string) (*MemCard, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}

	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("stat: %w", err)
	}
	mc, err := OpenReader(f, fi.Size())
	if err != nil {
		f.Close()
		return nil, err
	}
	mc.closer = f
	return mc, nil
}

// OpenBytes opens a memory card image held entirely in memory (used by the WASM build).
func OpenBytes(data []byte) (*MemCard, error) {
	return OpenReader(bytes.NewReader(data), int64(len(data)))
}

// OpenReader opens a memory card image from any io.ReaderAt of the given size.
func OpenReader(r io.ReaderAt, size int64) (*MemCard, error) {
	return OpenReaderTraced(r, size, nil)
}

// OpenReaderTraced is OpenReader, recording every page read and FAT lookup
// done while opening (superblock, IFC and FAT clusters) into t (may be nil).
func OpenReaderTraced(r io.ReaderAt, size int64, t *Tracer) (*MemCard, error) {
	mc := &MemCard{f: r, tracer: t}
	defer func() { mc.tracer = nil }()

	// Read page 0 (superblock)
	page0 := make([]byte, 512)
	if _, err := r.ReadAt(page0, 0); err != nil {
		return nil, fmt.Errorf("read superblock: %w", err)
	}
	mc.tracer.record(TraceEvent{Op: OpRead, Kind: KindSuperblock, Page: 0, Cluster: 0, Alloc: -1, Offset: 0, Length: 512})

	var err error
	mc.SB, err = ParseSuperblock(page0)
	if err != nil {
		return nil, fmt.Errorf("parse superblock: %w", err)
	}

	magic := strings.TrimRight(string(mc.SB.Magic[:]), "\x00")
	if magic != SuperblockMagic {
		return nil, fmt.Errorf("invalid magic: %q (expected %q)", magic, SuperblockMagic)
	}
	if mc.SB.CardType != CardTypePS2 {
		return nil, fmt.Errorf("unsupported card type: %d (expected %d)", mc.SB.CardType, CardTypePS2)
	}
	if mc.SB.PageLen == 0 || mc.SB.PagesPerCluster == 0 {
		return nil, fmt.Errorf("invalid geometry: page_len=%d pages_per_cluster=%d", mc.SB.PageLen, mc.SB.PagesPerCluster)
	}

	// Auto-detect whether the image includes 16-byte spare areas per page.
	// Standard .ps2 = 16384 pages × 528 bytes = 8,650,752 bytes (with spare)
	// Stripped .ps2  = 16384 pages × 512 bytes = 8,388,608 bytes (no spare)
	totalPages := int64(mc.SB.ClustersPerCard) * int64(mc.SB.PagesPerCluster)
	if size == totalPages*(int64(mc.SB.PageLen)+16) {
		mc.spareSize = 16
	}
	mc.SpareSize = mc.spareSize

	if err := mc.buildFAT(); err != nil {
		return nil, fmt.Errorf("build FAT: %w", err)
	}
	return mc, nil
}

// Close closes the underlying file (no-op for in-memory images).
func (mc *MemCard) Close() error {
	if mc.closer != nil {
		return mc.closer.Close()
	}
	return nil
}

// pageStride returns the raw byte stride per page in the image file.
// Standard .ps2 images include 16 spare bytes after each 512-byte page (528 total).
// Some tools strip the spare area, leaving plain 512-byte pages.
func (mc *MemCard) pageStride() int64 {
	return mc.spareSize + int64(mc.SB.PageLen)
}

// readPage reads the data portion of a single page (skipping spare bytes).
func (mc *MemCard) readPage(pageNum uint32) ([]byte, error) {
	offset := int64(pageNum) * mc.pageStride()
	buf := make([]byte, mc.SB.PageLen)
	if _, err := mc.f.ReadAt(buf, offset); err != nil {
		return nil, fmt.Errorf("readPage(%d) at offset 0x%X: %w", pageNum, offset, err)
	}
	if mc.tracer != nil {
		abs := pageNum / uint32(mc.SB.PagesPerCluster)
		alloc := int64(-1)
		if abs >= mc.SB.AllocOffset {
			alloc = int64(abs - mc.SB.AllocOffset)
		}
		mc.tracer.record(TraceEvent{Op: OpRead, Kind: mc.tracer.kind, Path: mc.tracer.path,
			Page: pageNum, Cluster: abs, Alloc: alloc, Offset: offset, Length: int64(mc.SB.PageLen)})
	}
	return buf, nil
}

// readCluster reads the raw bytes of absolute cluster number c.
// It reads pages_per_cluster pages and concatenates only the data portions.
func (mc *MemCard) readCluster(absCluster uint32) ([]byte, error) {
	firstPage := absCluster * uint32(mc.SB.PagesPerCluster)
	buf := make([]byte, 0, mc.SB.ClusterSize())
	for p := uint32(0); p < uint32(mc.SB.PagesPerCluster); p++ {
		pageData, err := mc.readPage(firstPage + p)
		if err != nil {
			return nil, fmt.Errorf("readCluster(%d): %w", absCluster, err)
		}
		buf = append(buf, pageData...)
	}
	return buf, nil
}

// readAllocCluster reads the raw bytes of an allocatable cluster (relative to alloc_offset).
func (mc *MemCard) readAllocCluster(allocCluster uint32) ([]byte, error) {
	return mc.readCluster(allocCluster + mc.SB.AllocOffset)
}

// buildFAT reads all FAT entries into mc.fat using the double-indirect IFC structure.
// It caches IFC and FAT clusters to avoid redundant reads.
func (mc *MemCard) buildFAT() error {
	// AllocEnd is the number of allocatable clusters (relative to AllocOffset):
	// on an 8 MB card 41 + 8135 = 8176 = first cluster of backup block 1022.
	allocCount := mc.SB.AllocEnd
	if max := mc.SB.ClustersPerCard - mc.SB.AllocOffset; allocCount > max {
		allocCount = max
	}
	mc.fat = make([]uint32, allocCount)

	epc := mc.SB.ClusterSize() / 4 // entries (uint32s) per cluster

	// Cache: IFC cluster data keyed by its absolute cluster number.
	ifcCache := make(map[uint32][]byte)
	// Cache: FAT cluster data keyed by its absolute cluster number.
	fatCache := make(map[uint32][]byte)

	getIFC := func(absCluster uint32) ([]byte, error) {
		if d, ok := ifcCache[absCluster]; ok {
			return d, nil
		}
		defer mc.tracer.with(KindIFC, "")()
		d, err := mc.readCluster(absCluster)
		if err != nil {
			return nil, err
		}
		ifcCache[absCluster] = d
		return d, nil
	}

	getFAT := func(absCluster uint32) ([]byte, error) {
		if d, ok := fatCache[absCluster]; ok {
			return d, nil
		}
		defer mc.tracer.with(KindFAT, "")()
		d, err := mc.readCluster(absCluster)
		if err != nil {
			return nil, err
		}
		fatCache[absCluster] = d
		return d, nil
	}

	for idx := uint32(0); idx < allocCount; idx++ {
		fatOffset := idx % epc
		indirectIdx := idx / epc
		indirectOffset := indirectIdx % epc
		dblIndirectIdx := indirectIdx / epc

		if dblIndirectIdx >= 32 {
			return fmt.Errorf("FAT index %d exceeds IFC list capacity", idx)
		}

		ifcClusterNum := mc.SB.IFCList[dblIndirectIdx]
		if ifcClusterNum == 0xFFFFFFFF || ifcClusterNum == 0 {
			break // no more IFC clusters
		}

		ifcData, err := getIFC(ifcClusterNum)
		if err != nil {
			return fmt.Errorf("read IFC cluster %d: %w", ifcClusterNum, err)
		}

		fatClusterNum := readUint32LE(ifcData, indirectOffset*4)
		if fatClusterNum == 0xFFFFFFFF || fatClusterNum == 0 {
			break // no FAT cluster here
		}

		fatData, err := getFAT(fatClusterNum)
		if err != nil {
			return fmt.Errorf("read FAT cluster %d: %w", fatClusterNum, err)
		}

		mc.fat[idx] = readUint32LE(fatData, fatOffset*4)
	}
	return nil
}

// FATNext returns the next allocatable cluster in a chain.
// Returns (next, true) if there is a next cluster, or (0, false) if this is the last.
// Returns an error if the FAT entry is invalid.
func (mc *MemCard) FATNext(allocCluster uint32) (uint32, bool, error) {
	if allocCluster >= uint32(len(mc.fat)) {
		return 0, false, fmt.Errorf("cluster %d out of FAT range (%d)", allocCluster, len(mc.fat))
	}
	entry := mc.fat[allocCluster]
	if mc.tracer != nil {
		mc.tracer.record(TraceEvent{Op: OpFATLookup, Kind: mc.tracer.kind, Path: mc.tracer.path,
			Cluster: allocCluster + mc.SB.AllocOffset, Alloc: int64(allocCluster), Value: entry})
	}
	if entry == FATEOF {
		return 0, false, nil // end of chain
	}
	if entry&FATAllocBit == 0 {
		return 0, false, fmt.Errorf("cluster %d FAT entry 0x%08X indicates free (not allocated)", allocCluster, entry)
	}
	next := entry & FATEOFMask
	return next, true, nil
}

// ReadClusterChain follows the FAT chain starting at startCluster and returns all data.
// maxBytes caps the read to avoid runaway chains.
func (mc *MemCard) ReadClusterChain(startCluster uint32, maxBytes uint32) ([]byte, error) {
	var result []byte
	cur := startCluster

	for steps := 0; ; steps++ {
		if steps > len(mc.fat) {
			return nil, fmt.Errorf("cluster chain from %d loops or is too long", startCluster)
		}
		data, err := mc.readAllocCluster(cur)
		if err != nil {
			return nil, err
		}
		result = append(result, data...)
		if maxBytes > 0 && uint32(len(result)) >= maxBytes {
			result = result[:maxBytes]
			return result, nil
		}

		next, hasNext, err := mc.FATNext(cur)
		if err != nil {
			return nil, err
		}
		if !hasNext {
			break
		}
		cur = next
	}
	return result, nil
}

// ReadDirEntries reads all directory entries from a directory at the given allocatable cluster.
// count is the number of entries (from the directory's DirEntry.Length).
func (mc *MemCard) ReadDirEntries(startCluster uint32, count uint32) ([]*DirEntry, error) {
	// Each cluster holds (clusterSize / 512) dir entries
	entriesPerCluster := mc.SB.ClusterSize() / 512
	totalBytes := count * 512

	defer mc.tracer.with(KindDir, "")()
	raw, err := mc.ReadClusterChain(startCluster, totalBytes)
	if err != nil {
		return nil, err
	}

	entries := make([]*DirEntry, 0, count)
	for i := uint32(0); i < count && int((i+1)*512) <= len(raw); i++ {
		de, err := ParseDirEntry(raw[i*512:])
		if err != nil {
			return nil, fmt.Errorf("parse dir entry %d: %w", i, err)
		}
		_ = entriesPerCluster
		entries = append(entries, de)
	}
	return entries, nil
}

// ReadFile reads the full contents of a file described by the given DirEntry.
func (mc *MemCard) ReadFile(de *DirEntry) ([]byte, error) {
	if !de.IsFile() {
		return nil, fmt.Errorf("%q is not a file", de.NameStr())
	}
	if de.Cluster == 0xFFFFFFFF {
		return []byte{}, nil // empty file
	}
	defer mc.tracer.with(KindFile, de.NameStr())()
	return mc.ReadClusterChain(de.Cluster, de.Length)
}

// ListRootDir returns all valid (existing) entries in the root directory.
// The root dir's "." entry is the first entry (index 0).
func (mc *MemCard) ListRootDir() ([]*DirEntry, error) {
	// Root dir is at allocatable cluster RootDirCluster (always 0)
	rootStart := mc.SB.RootDirCluster

	// Read first 2 entries to find the "." entry with the actual count
	// The "." entry is index 0 and its Length field holds the total entry count.
	restore := mc.tracer.with(KindDir, "")
	raw, err := mc.ReadClusterChain(rootStart, 512)
	restore()
	if err != nil {
		return nil, fmt.Errorf("read root dir dot entry: %w", err)
	}

	dotEntry, err := ParseDirEntry(raw[:512])
	if err != nil {
		return nil, err
	}

	totalEntries := dotEntry.Length
	if totalEntries < 2 {
		totalEntries = 2
	}

	return mc.ReadDirEntries(rootStart, totalEntries)
}

// ListSubDir returns all entries in a subdirectory.
func (mc *MemCard) ListSubDir(de *DirEntry) ([]*DirEntry, error) {
	if !de.IsDirectory() {
		return nil, fmt.Errorf("%q is not a directory", de.NameStr())
	}
	return mc.ReadDirEntries(de.Cluster, de.Length)
}

func readUint32LE(b []byte, offset uint32) uint32 {
	o := int(offset)
	return uint32(b[o]) | uint32(b[o+1])<<8 | uint32(b[o+2])<<16 | uint32(b[o+3])<<24
}
