# PS2 Memory Card Reader

A CLI tool written in Go to read, explore, and extract files from PlayStation 2 memory card images (.ps2 files).

## Features

- **Read PS2 memory card images** with automatic spare byte detection (raw flash dumps)
- **List saves** and view hierarchical directory structure
- **Extract files** from save games to disk
- **Inspect raw file contents** with hex+ASCII dump
- **Fast FAT traversal** with intelligent caching

## Building

Requires Go 1.20+:

```bash
cd ps2-mem-reader
go build
```

This creates an executable `ps2-mem-reader` (or `ps2-mem-reader.exe` on Windows).

## Usage

By default, the tool reads from `C:\Users\sebas\Documents\ExternalHD\Mcd001.ps2`. Override with `-f`:

```bash
# Show memory card superblock info
./ps2-mem-reader info

# List all save games
./ps2-mem-reader list

# Show full directory tree
./ps2-mem-reader tree

# Extract a save game
./ps2-mem-reader extract SAVENAME /output/path

# View raw bytes of a file
./ps2-mem-reader dump SAVENAME filename.data

# Use a different memory card image
./ps2-mem-reader -f /path/to/card.ps2 list
```


## Browser (WebAssembly) version

The same `ps2mc` parsing code compiles to WASM and runs fully client-side: the
card image is read with the File API into memory, parsed inside WASM, and files
or ZIP archives are produced locally. There are no uploads or API calls.

```bash
./build-wasm.sh          # or: powershell -File build-wasm.ps1
npx serve web            # any static server works (WASM can't load from file://)
```

Then open the page and drop a `.ps2` file onto it. You can browse saves (incl.
hidden ones), view a hex dump of any file, download single files, or download a
single save / the entire card as a ZIP.

Each save's 3D icon (`.ico`/`.icn`, chosen via `icon.sys`) is decoded in WASM
(`ps2mc/icon.go`: geometry, morph shapes, RLE/raw RGB555 texture) and rendered
with WebGL: thumbnails in the list, plus a rotatable viewer (drag to rotate) with
the Shift-JIS save title, `icon.sys` background colours and the raw texture.
The first save's icon is shown automatically when a card is loaded.

### Memory map & read tracing

Below the file list, a **memory map** draws all 8192 clusters of the card
(one square = 1 KB cluster = 2 pages, one row = 16 erase blocks), coloured by
what each holds: superblock, IFC, FAT, directories, each file's data, free
space, reserved areas and backup blocks. Hover a cluster for its pages, image
byte offsets (incl. spare areas), owner and FAT entry. Click it to highlight
the owner's whole cluster chain and open an inspector that shows how the reader
resolves it (`alloc + alloc_offset`, page × 528, and the
`ifc_list → IFC → FAT` double indirection) next to the raw page bytes with
the skipped 16-byte spare/ECC area.

Every read is recorded in WASM (`ps2mc.Tracer`: each page read plus each FAT
lookup) and can be replayed step by step: opening the card (superblock → IFC
→ FAT → directories), or any file or save via its **Trace** button. A
timeline coloured by phase sits under the scrubber; ← / → step (Shift = 100).

Layout:
- `wasm/main.go` – JS bindings (`ps2mc.open`, `ps2mc.readFile`, `ps2mc.extractZip`, `ps2mc.readIcon`, `ps2mc.close`)
- `wasm/visual.go` – `ps2mc.layout`, `ps2mc.traceFile`, `ps2mc.rawPage` for the memory map
- `ps2mc/trace.go`, `ps2mc/layout.go` – read tracer and per-cluster classification
- `web/memmap.js` – memory map, trace playback and inspector
- `web/` – static front-end (`index.html`, `app.js`, `style.css`) plus build outputs `ps2mc.wasm` and `wasm_exec.js`
- `ps2mc.OpenBytes` / `ps2mc.OpenReader` – open an in-memory image (the CLI still uses `ps2mc.Open(path)`)

## How It Works

### File Format Overview

A PS2 memory card is organized as a clustered filesystem:

```
┌──────────────────────────────────────────────────────────┐
│ Page 0           │ Pages 1-15       │ Rest of Card      │
├──────────────────┼──────────────────┼───────────────────┤
│ Superblock       │ Reserved/unused  │ Allocatable Data  │
│ (card metadata)  │                  │ (saves, FAT, etc) │
└──────────────────┴──────────────────┴───────────────────┘
```

**Key sizing**:
- **Page**: 512 bytes (data) + 16 bytes (spare/ECC) = 528 bytes on disk
- **Cluster**: 2 pages = 1024 bytes
- **8MB card**: 16,384 pages = 8 MB logical capacity

### Superblock

The first page contains the superblock—a 340-byte structure at offset 0x00:

| Offset | Field | Size | Example |
|--------|-------|------|---------|
| 0x00 | Magic | 28 B | "Sony PS2 Memory Card Format " |
| 0x1C | Version | 12 B | "1.2.0.0\0..." |
| 0x28 | Page length | 2 B | 512 |
| 0x2A | Pages/cluster | 2 B | 2 |
| 0x30 | Total clusters | 4 B | 8192 |
| 0x34 | Alloc offset | 4 B | 41 |
| 0x38 | Alloc end | 4 B | 8135 |
| 0x3C | Root dir cluster | 4 B | 0 |
| 0x50 | IFC list | 128 B | Indirect FAT cluster numbers |
| 0xD0 | Bad block list | 128 B | Defective block indices |
| 0x150 | Card type | 1 B | 2 (PS2) |
| 0x151 | Card flags | 1 B | Bit flags (ECC support, etc) |

The **IFC list** (Indirect FAT Cluster list) is crucial: it points to clusters that contain the File Allocation Table (FAT).

### File Allocation Table (FAT)

The FAT uses **double-indirect indexing** to map logical allocation chains:

```
Superblock IFC[0] → FAT Cluster 8 → [256 FAT entries per cluster]
                   ↓
           Entry format: 0xABCDEF00
           ├─ MSB (bit 31) = allocation flag (1=allocated, 0=free)
           ├─ Lower 31 bits = next cluster in chain (or 0xFFFFFFF if last)
           └─ 0x00000000 = free cluster
```

**Example**: To find FAT entry for allocatable cluster 100:
1. `fatOffset = 100 % 256 = 100`
2. `indirectIdx = 100 / 256 = 0`
3. `indirectOffset = 0 % 256 = 0`
4. `dblIndirectIdx = 0 / 256 = 0`
5. Read IFC[0] → get absolute cluster 8
6. Read cluster 8 → get FAT cluster number at offset 0
7. Read that FAT cluster → extract entry at offset 100

The reader caches both IFC and FAT clusters in-memory for efficiency.

### Directory Entries

Each directory entry is 512 bytes with this structure:

| Offset | Field | Size | Purpose |
|--------|-------|------|---------|
| 0x00 | Mode | 2 B | Type + permissions (see below) |
| 0x04 | Length | 4 B | File size (bytes) or dir entry count |
| 0x08 | Created | 8 B | Creation timestamp (JST) |
| 0x10 | Cluster | 4 B | First allocatable cluster |
| 0x18 | Modified | 8 B | Modification timestamp (JST) |
| 0x20 | Attr | 4 B | Custom attributes |
| 0x40 | Name | 32 B | Null-terminated filename |

**Mode flags**:
- `0x8000` (DF_EXISTS) = entry is valid
- `0x0010` (DF_FILE) = regular file
- `0x0020` (DF_DIRECTORY) = directory
- `0x2000` (DF_HIDDEN) = hidden file
- `0x0001` (DF_READ), `0x0002` (DF_WRITE) = permissions

**Special entries**:
- **"." entry** (first in each dir): its `Length` field = total entry count for that directory
- **".." entry** (second in each dir): placeholder only
- **Root directory**: special "." entry reflects the root's actual state; its cluster field is unused

### Cluster Chain Following

Files can be fragmented across non-consecutive clusters. The FAT chains them:

```
File starts at cluster 2:
├─ Read cluster 2 → FAT[2] = 0x80000003 (allocated, next is 3)
├─ Read cluster 3 → FAT[3] = 0xFFFFFFFF (allocated, last in chain)
└─ Data = cluster2 + cluster3
```

The reader follows this chain automatically via `ReadClusterChain()`.

### Timestamp Format

8 bytes, stored in Japan Standard Time (JST = UTC+9):

| Byte | Field | Range |
|------|-------|-------|
| 0 | Unused | - |
| 1 | Seconds | 0-59 |
| 2 | Minutes | 0-59 |
| 3 | Hours | 0-23 |
| 4 | Day | 1-31 |
| 5 | Month | 1-12 |
| 6-7 | Year (LE) | 1970-... |

### Root Directory and Navigation

The root directory always starts at allocatable cluster 0. Its first entry (."entry) has:
- `Length` = total number of entries in root
- `Cluster` field unused
- Mode = `0x8427` (directory + exists + other flags)

Subdirectories are just regular entries with `DF_DIRECTORY` flag set. Their `Cluster` points to their first allocatable cluster, and `Length` = entry count.

## Implementation Details

### Spare Byte Handling

.ps2 images come in two flavors:
- **Raw** (528 bytes/page): includes ECC spare bytes
- **Stripped** (512 bytes/page): no spare area

The reader auto-detects this by checking file size:
```go
expectedWithSpare := totalPages * (512 + 16)
if fileSize == expectedWithSpare {
    spareSize = 16
}
```

When reading pages/clusters, the `pageStride()` method accounts for this:
```go
offset := page_number * (512 + spareSize)
```

### Memory Layout

```
PS2 Memory Card (8MB logical)
├─ Cluster 0-40: Metadata (superblock, reserved)
│  ├─ Absolute cluster 0: Superblock + reserved space
│  └─ Absolute cluster 8: IFC cluster
├─ Cluster 8: FAT root (pointed to by IFC[0])
├─ Clusters 9-72: Additional FAT clusters
└─ Clusters 41-8134 (allocatable): Save games, files, subdirectories
```

Allocatable clusters are indexed from 0, but stored at absolute cluster 41+. Internally, the FAT and directory entries use allocatable cluster numbers; the reader adds `AllocOffset=41` to convert to absolute clusters for I/O.

## Project Structure

```
ps2-mem-reader/
├── main.go              # Cobra CLI command definitions
├── ps2mc/
│   ├── types.go         # Superblock, DirEntry, PS2Time structures + parsers
│   ├── reader.go        # MemCard struct, file I/O, FAT traversal, caching
│   └── (future: more formats, advanced features)
├── go.mod
├── go.sum
└── README.md
```

## Example Output

```
$ ps2-mem-reader info
Magic        : Sony PS2 Memory Card Format
Version      : 1.2.0.0
Page size    : 512 bytes
Pages/cluster: 2  →  cluster = 1024 bytes
Total clusters     : 8192
Allocatable        : 8094 clusters  (8094.0 KB)
Image format       : raw with spare area (512+16 bytes/page)
IFC list           : [0]=8

$ ps2-mem-reader tree
/
└── BESCES-51719GAMEDATA/
    ├── garage (1280064 bytes)
    ├── BESCES-51719GAMEDATA (237760 bytes)
    ├── icon0.ico (9796 bytes)
    └── icon.sys (964 bytes)

$ ps2-mem-reader dump BESCES-51719GAMEDATA icon.sys | head -5
00000000  50 53 32 44 00 00 1c 00  00 00 00 00 80 00 00 00  |PS2D............|
00000010  4c 00 00 00 4c 00 00 00  4c 00 00 00 ff 00 00 00  |L...L...L.......|
00000020  4c 00 00 00 4c 00 00 00  4c 00 00 00 ff 00 00 00  |L...L...L.......|
```

## References

- [PlayStation 2 Memory Card File System Format](https://github.com/aaru-dps/docs/blob/devel/PlayStation%202%20Memory%20Card%20File%20System.html)
- [MyMC Documentation (PS2 MCFS)](http://www.csclub.uwaterloo.ca:11068/mymc/ps2mcfs.html)
- [PS2 Save Tools](https://www.ps2savetools.com/)
