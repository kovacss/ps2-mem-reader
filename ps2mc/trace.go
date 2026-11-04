package ps2mc

import "bytes"

// Read tracing: records every physical page read from the image (and every
// in-memory FAT lookup) so a front-end can visualise how the card is read.

// Trace operation types.
const (
	OpRead      = "read" // a page was read from the image
	OpFATLookup = "fat"  // a cached FAT entry was consulted to follow a chain
)

// Trace / region kinds.
const (
	KindSuperblock = "superblock"
	KindIFC        = "ifc"
	KindFAT        = "fat"
	KindDir        = "dir"
	KindFile       = "file"
)

// TraceEvent is one step of a read trace.
type TraceEvent struct {
	Op      string // OpRead or OpFATLookup
	Kind    string // what the read was for (KindSuperblock, KindIFC, ...)
	Path    string // file name for KindFile reads, else ""
	Page    uint32 // absolute page number (OpRead)
	Cluster uint32 // absolute cluster number
	Alloc   int64  // allocatable cluster index, -1 if outside the allocatable area
	Offset  int64  // byte offset of the page in the image file (OpRead)
	Length  int64  // bytes read (OpRead)
	Value   uint32 // FAT entry value (OpFATLookup)
}

// Tracer collects TraceEvents. A nil *Tracer is valid and records nothing.
type Tracer struct {
	Events []TraceEvent
	Limit  int // stop recording after this many events (0 = unlimited)
	kind   string
	path   string
}

func (t *Tracer) record(e TraceEvent) {
	if t == nil || (t.Limit > 0 && len(t.Events) >= t.Limit) {
		return
	}
	if e.Kind == "" {
		e.Kind = t.kind
	}
	t.Events = append(t.Events, e)
}

// with sets the current read purpose and returns a func restoring the previous one.
func (t *Tracer) with(kind, path string) func() {
	if t == nil {
		return func() {}
	}
	pk, pp := t.kind, t.path
	t.kind, t.path = kind, path
	return func() { t.kind, t.path = pk, pp }
}

// OpenBytesTraced opens an in-memory image and returns the trace of the open.
func OpenBytesTraced(data []byte, t *Tracer) (*MemCard, error) {
	return OpenReaderTraced(bytes.NewReader(data), int64(len(data)), t)
}

// Trace runs fn while recording all reads done on mc into a new Tracer.
func (mc *MemCard) Trace(limit int, fn func() error) (*Tracer, error) {
	t := &Tracer{Limit: limit}
	prev := mc.tracer
	mc.tracer = t
	defer func() { mc.tracer = prev }()
	err := fn()
	return t, err
}

// PageStride returns the number of bytes each page occupies in the image file.
func (mc *MemCard) PageStride() int64 { return mc.pageStride() }

// RawPage returns the data and spare (ECC) bytes of a page exactly as stored
// in the image. spare is empty for images without spare areas.
func (mc *MemCard) RawPage(page uint32) (data, spare []byte, err error) {
	buf := make([]byte, mc.pageStride())
	if _, err := mc.f.ReadAt(buf, int64(page)*mc.pageStride()); err != nil {
		return nil, nil, err
	}
	return buf[:mc.SB.PageLen], buf[mc.SB.PageLen:], nil
}
