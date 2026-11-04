package ps2mc

import (
	"fmt"
	"path"
)

// Region classifies what an absolute cluster is used for.
type Region uint8

const (
	RegionReserved   Region = iota // system area not otherwise used (rest of block 0, gaps)
	RegionSuperblock               // cluster holding the superblock (page 0)
	RegionIFC                      // indirect FAT cluster
	RegionFAT                      // FAT cluster
	RegionDir                      // directory entries
	RegionFile                     // file data
	RegionFree                     // allocatable, FAT says free
	RegionOrphan                   // allocatable, FAT says allocated but no directory references it
	RegionBackup                   // erase-block backup area
	RegionBeyond                   // past the allocatable area (not a backup block)
)

// Owner is a directory or file and the chain of absolute clusters it occupies.
type Owner struct {
	Path   string
	IsDir  bool
	Hidden bool
	Length uint32   // bytes (file) or entry count (dir)
	Chain  []uint32 // absolute cluster numbers, in chain order
	Error  string   // set if the chain could not be followed completely
}

// Layout maps every absolute cluster of the card to a region and owner.
type Layout struct {
	Regions     []Region // indexed by absolute cluster
	OwnerOf     []int32  // owner index per absolute cluster, -1 if none
	Owners      []Owner
	IFCClusters []uint32 // absolute
	FATClusters []uint32 // absolute, in FAT order
	FAT         []uint32 // raw FAT entries, indexed by allocatable cluster
}

// FATLen returns the number of FAT entries (allocatable clusters).
func (mc *MemCard) FATLen() int { return len(mc.fat) }

// Chain returns the absolute clusters of the chain starting at allocatable cluster start.
func (mc *MemCard) Chain(start uint32) ([]uint32, error) {
	var out []uint32
	cur := start
	for steps := 0; steps <= len(mc.fat); steps++ {
		if cur >= uint32(len(mc.fat)) {
			return out, errOutOfRange(cur, len(mc.fat))
		}
		out = append(out, cur+mc.SB.AllocOffset)
		next, ok, err := mc.FATNext(cur)
		if err != nil {
			return out, err
		}
		if !ok {
			return out, nil
		}
		cur = next
	}
	return out, errLoop(start)
}

// BuildLayout classifies every cluster of the card by walking the IFC/FAT
// structures and the whole directory tree (hidden entries included).
func (mc *MemCard) BuildLayout() *Layout {
	sb := mc.SB
	n := sb.ClustersPerCard
	l := &Layout{
		Regions: make([]Region, n),
		OwnerOf: make([]int32, n),
		FAT:     append([]uint32(nil), mc.fat...),
	}
	for i := range l.OwnerOf {
		l.OwnerOf[i] = -1
	}
	set := func(c uint32, r Region) {
		if c < n {
			l.Regions[c] = r
		}
	}

	// Allocatable area: free / allocated according to the FAT.
	for i, e := range mc.fat {
		r := RegionFree
		if e&FATAllocBit != 0 {
			r = RegionOrphan // until a directory claims it
		}
		set(uint32(i)+sb.AllocOffset, r)
	}
	for c := sb.AllocOffset + uint32(len(mc.fat)); c < n; c++ {
		set(c, RegionBeyond)
	}
	cpb := uint32(sb.PagesPerBlock / sb.PagesPerCluster) // clusters per erase block
	for _, b := range []uint32{sb.BackupBlock1, sb.BackupBlock2} {
		for c := b * cpb; c < (b+1)*cpb; c++ {
			set(c, RegionBackup)
		}
	}
	set(0, RegionSuperblock)

	// IFC and FAT clusters.
	epc := sb.ClusterSize() / 4
	for _, ifc := range sb.IFCList {
		if ifc == 0 || ifc == 0xFFFFFFFF {
			continue
		}
		l.IFCClusters = append(l.IFCClusters, ifc)
		set(ifc, RegionIFC)
		data, err := mc.readCluster(ifc)
		if err != nil {
			continue
		}
		for j := uint32(0); j < epc; j++ {
			fc := readUint32LE(data, j*4)
			if fc == 0 || fc == 0xFFFFFFFF {
				break
			}
			l.FATClusters = append(l.FATClusters, fc)
			set(fc, RegionFAT)
		}
	}

	// Directory tree.
	claim := func(o Owner, r Region) {
		idx := int32(len(l.Owners))
		l.Owners = append(l.Owners, o)
		for _, c := range o.Chain {
			if c < n && l.OwnerOf[c] == -1 {
				l.OwnerOf[c] = idx
				l.Regions[c] = r
			}
		}
	}
	var walk func(start uint32, count uint32, p string, hidden bool, depth int)
	walk = func(start uint32, count uint32, p string, hidden bool, depth int) {
		chain, err := mc.Chain(start)
		o := Owner{Path: p, IsDir: true, Hidden: hidden, Length: count, Chain: chain}
		if err != nil {
			o.Error = err.Error()
		}
		claim(o, RegionDir)
		if depth > 8 {
			return
		}
		entries, err := mc.ReadDirEntries(start, count)
		if err != nil {
			return
		}
		for _, e := range entries {
			name := e.NameStr()
			if !e.Exists() || name == "." || name == ".." {
				continue
			}
			cp := path.Join(p, name)
			switch {
			case e.IsDirectory():
				walk(e.Cluster, e.Length, cp, hidden || e.IsHidden(), depth+1)
			case e.IsFile():
				fo := Owner{Path: cp, Hidden: hidden || e.IsHidden(), Length: e.Length}
				if e.Cluster != 0xFFFFFFFF && e.Length > 0 {
					chain, err := mc.Chain(e.Cluster)
					fo.Chain = chain
					if err != nil {
						fo.Error = err.Error()
					}
				}
				claim(fo, RegionFile)
			}
		}
	}
	if root, err := mc.ReadClusterChain(sb.RootDirCluster, 512); err == nil {
		if dot, err := ParseDirEntry(root); err == nil {
			cnt := dot.Length
			if cnt < 2 {
				cnt = 2
			}
			walk(sb.RootDirCluster, cnt, "/", false, 0)
		}
	}
	return l
}

func errOutOfRange(c uint32, n int) error {
	return fmt.Errorf("cluster %d out of FAT range (%d)", c, n)
}

func errLoop(start uint32) error {
	return fmt.Errorf("cluster chain from %d loops or is too long", start)
}
