package ps2mc

import (
	"encoding/binary"
	"fmt"
	"math"
)

// PS2 save icons (.ico / .icn) are small 3D models with an optional
// 128x128 RGB555 texture. Layout:
//
//	header (20 B): magic 0x00010000, shapeCount, texType, unknown(float 1.0), vertexCount
//	vertices     : per vertex: shapeCount × pos(4×s16), normal(4×s16), uv(2×s16), color(4×u8)
//	animation    : header (20 B) + frames (8 B + keys × 8 B each)
//	texture      : uncompressed (32 KiB) or RLE-compressed if texType & 8
//
// Fixed-point values are scaled by 4096.

const (
	IconMagic     = 0x00010000
	IconTexWidth  = 128
	IconTexHeight = 128
	iconTexPixels = IconTexWidth * IconTexHeight
)

// Icon is a decoded PS2 3D icon.
type Icon struct {
	ShapeCount  int
	TexType     uint32
	VertexCount int
	// Shapes[s] holds xyz positions for animation shape s (len = VertexCount*3).
	Shapes  [][]float32
	Normals []float32 // xyz per vertex
	UVs     []float32 // uv per vertex (0..1)
	Colors  []uint8   // rgba per vertex
	// Texture is 128x128 RGBA8 (nil if the icon has no texture).
	Texture []uint8
}

type iconReader struct {
	b   []byte
	off int
}

func (r *iconReader) need(n int) error {
	if r.off+n > len(r.b) || n < 0 {
		return fmt.Errorf("icon truncated at offset 0x%X (need %d bytes)", r.off, n)
	}
	return nil
}

func (r *iconReader) u32() (uint32, error) {
	if err := r.need(4); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint32(r.b[r.off:])
	r.off += 4
	return v, nil
}

func (r *iconReader) s16() int16 {
	v := int16(binary.LittleEndian.Uint16(r.b[r.off:]))
	r.off += 2
	return v
}

// ParseIcon decodes a PS2 .ico/.icn file.
func ParseIcon(data []byte) (*Icon, error) {
	r := &iconReader{b: data}
	magic, err := r.u32()
	if err != nil {
		return nil, err
	}
	if magic != IconMagic {
		return nil, fmt.Errorf("not a PS2 icon (magic 0x%08X)", magic)
	}
	shapes, _ := r.u32()
	texType, _ := r.u32()
	r.u32() // unknown, usually float 1.0
	verts, err := r.u32()
	if err != nil {
		return nil, err
	}
	if shapes == 0 || shapes > 16 || verts > 100000 {
		return nil, fmt.Errorf("implausible icon header: shapes=%d vertices=%d", shapes, verts)
	}

	ic := &Icon{ShapeCount: int(shapes), TexType: texType, VertexCount: int(verts)}
	ic.Shapes = make([][]float32, shapes)
	for s := range ic.Shapes {
		ic.Shapes[s] = make([]float32, 0, verts*3)
	}
	ic.Normals = make([]float32, 0, verts*3)
	ic.UVs = make([]float32, 0, verts*2)
	ic.Colors = make([]uint8, 0, verts*4)

	const fx = 4096.0
	perVertex := int(shapes)*8 + 8 + 4 + 4
	if err := r.need(perVertex * int(verts)); err != nil {
		return nil, err
	}
	for v := 0; v < int(verts); v++ {
		for s := 0; s < int(shapes); s++ {
			x, y, z := r.s16(), r.s16(), r.s16()
			r.s16()
			ic.Shapes[s] = append(ic.Shapes[s], float32(x)/fx, float32(y)/fx, float32(z)/fx)
		}
		nx, ny, nz := r.s16(), r.s16(), r.s16()
		r.s16()
		ic.Normals = append(ic.Normals, float32(nx)/fx, float32(ny)/fx, float32(nz)/fx)
		u, w := r.s16(), r.s16()
		ic.UVs = append(ic.UVs, float32(u)/fx, float32(w)/fx)
		ic.Colors = append(ic.Colors, r.b[r.off:r.off+4]...)
		r.off += 4
	}

	// Animation section: skip it, we only need its length to find the texture.
	if err := skipAnimation(r); err != nil {
		return ic, nil // geometry is still usable without texture
	}

	if tex, err := decodeIconTexture(r, texType); err == nil {
		ic.Texture = tex
	}
	return ic, nil
}

func skipAnimation(r *iconReader) error {
	if err := r.need(20); err != nil {
		return err
	}
	r.off += 16 // magic, frame length, speed, play offset
	frames, _ := r.u32()
	if frames > 4096 {
		return fmt.Errorf("implausible frame count %d", frames)
	}
	for i := uint32(0); i < frames; i++ {
		// frame: shape id (u32), key count (u32), keys × (time f32, value f32)
		if err := r.need(8); err != nil {
			return err
		}
		r.off += 4
		keys, _ := r.u32()
		if keys > 65536 {
			return fmt.Errorf("implausible key count %d", keys)
		}
		if err := r.need(int(keys) * 8); err != nil {
			return err
		}
		r.off += int(keys) * 8
	}
	return nil
}

func decodeIconTexture(r *iconReader, texType uint32) ([]uint8, error) {
	px := make([]uint16, 0, iconTexPixels)
	if texType&8 != 0 {
		size, err := r.u32()
		if err != nil {
			return nil, err
		}
		if err := r.need(int(size)); err != nil {
			return nil, err
		}
		end := r.off + int(size)
		for r.off+2 <= end && len(px) < iconTexPixels {
			code := uint16(r.s16())
			if code&0x8000 != 0 { // literal run
				n := int(0x10000 - uint32(code))
				for i := 0; i < n && r.off+2 <= end; i++ {
					px = append(px, uint16(r.s16()))
				}
			} else { // repeat run
				if r.off+2 > end {
					break
				}
				v := uint16(r.s16())
				for i := 0; i < int(code); i++ {
					px = append(px, v)
				}
			}
		}
	} else {
		if err := r.need(iconTexPixels * 2); err != nil {
			return nil, err
		}
		for i := 0; i < iconTexPixels; i++ {
			px = append(px, uint16(r.s16()))
		}
	}
	if len(px) > iconTexPixels {
		px = px[:iconTexPixels]
	}
	rgba := make([]uint8, iconTexPixels*4)
	for i, v := range px {
		rgba[i*4+0] = uint8((v & 0x1F) << 3)
		rgba[i*4+1] = uint8(((v >> 5) & 0x1F) << 3)
		rgba[i*4+2] = uint8(((v >> 10) & 0x1F) << 3)
		rgba[i*4+3] = 255
	}
	return rgba, nil
}

// IconSys is the parsed icon.sys metadata of a save directory.
type IconSys struct {
	TitleRaw    []byte // Shift-JIS encoded title (NUL-trimmed)
	TitleBreak  int    // byte offset of the line break in the title
	BgAlpha     uint32
	BgColors    [4][4]uint32 // corner colors, RGBA (0..255)
	Ambient     [3]float32
	IconNormal  string
	IconCopy    string
	IconDelete  string
}

// ParseIconSys decodes an icon.sys file (964 bytes, magic "PS2D").
func ParseIconSys(b []byte) (*IconSys, error) {
	if len(b) < 964 || string(b[0:4]) != "PS2D" {
		return nil, fmt.Errorf("not a valid icon.sys")
	}
	is := &IconSys{TitleBreak: int(binary.LittleEndian.Uint16(b[6:]))}
	is.BgAlpha = binary.LittleEndian.Uint32(b[0x0C:])
	for c := 0; c < 4; c++ {
		for k := 0; k < 4; k++ {
			is.BgColors[c][k] = binary.LittleEndian.Uint32(b[0x10+c*16+k*4:])
		}
	}
	for k := 0; k < 3; k++ {
		is.Ambient[k] = math.Float32frombits(binary.LittleEndian.Uint32(b[0xA0+k*4:]))
	}
	is.TitleRaw = cstr(b[0xC0 : 0xC0+68])
	is.IconNormal = string(cstr(b[0x104 : 0x104+64]))
	is.IconCopy = string(cstr(b[0x144 : 0x144+64]))
	is.IconDelete = string(cstr(b[0x184 : 0x184+64]))
	return is, nil
}

func cstr(b []byte) []byte {
	for i, c := range b {
		if c == 0 {
			return b[:i]
		}
	}
	return b
}
