//go:build js && wasm

// Command wasm exposes the ps2mc package to JavaScript.
//
// Everything runs inside the browser: the memory card image is passed in as
// a Uint8Array, parsed in WASM memory, and extracted files / ZIP archives are
// returned as Uint8Arrays. No network access is involved.
//
// Exposed global object `ps2mc`:
//
//	ps2mc.open(bytes: Uint8Array) -> { ok, error?, info?, tree? }
//	ps2mc.readFile(path: string) -> { ok, error?, data?: Uint8Array }
//	ps2mc.extractZip(saveName?: string) -> { ok, error?, data?: Uint8Array }
//	ps2mc.readIcon(path: string) -> { ok, error?, icon? }  (decoded 3D icon)
//	ps2mc.layout() -> { ok, regions, ownerOf, owners, ifcClusters, fatClusters, fat }
//	ps2mc.traceFile(path: string) -> { ok, error?, trace }  (reads a file, recording every access)
//	ps2mc.rawPage(page: number) -> { ok, error?, data, spare, offset }
//	ps2mc.close()
//
// The `trace` returned by open / traceFile is a struct of parallel typed arrays
// (one element per event): op (0 = page read, 1 = FAT lookup), kind (index
// into kinds), page, cluster, alloc (-1 = system area), value (FAT entry),
// path (index into paths), plus pageStride for turning pages into offsets.
package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"path"
	"strings"
	"syscall/js"
	"time"

	"ps2-mem-reader/ps2mc"
)

var current *ps2mc.MemCard

func main() {
	api := js.Global().Get("Object").New()
	api.Set("open", js.FuncOf(jsOpen))
	api.Set("readFile", js.FuncOf(jsReadFile))
	api.Set("extractZip", js.FuncOf(jsExtractZip))
	api.Set("readIcon", js.FuncOf(jsReadIcon))
	api.Set("layout", js.FuncOf(jsLayout))
	api.Set("traceFile", js.FuncOf(jsTraceFile))
	api.Set("rawPage", js.FuncOf(jsRawPage))
	api.Set("close", js.FuncOf(func(js.Value, []js.Value) any { current = nil; return nil }))
	js.Global().Set("ps2mc", api)

	if cb := js.Global().Get("onPs2mcReady"); cb.Type() == js.TypeFunction {
		cb.Invoke()
	}
	select {} // keep the Go runtime alive
}

// ─── helpers ─────────────────────────────────────────────────────────────────

func result(v map[string]any) any {
	v["ok"] = true
	return v
}

func fail(err error) any {
	return map[string]any{"ok": false, "error": err.Error()}
}

// guard converts panics (e.g. out-of-range reads on corrupt cards) into errors.
func guard(fn func() any) (out any) {
	defer func() {
		if r := recover(); r != nil {
			out = fail(fmt.Errorf("internal error: %v", r))
		}
	}()
	return fn()
}

func toBytes(v js.Value) []byte {
	b := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(b, v)
	return b
}

func toJSBytes(b []byte) js.Value {
	arr := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(arr, b)
	return arr
}

func visible(entries []*ps2mc.DirEntry) []*ps2mc.DirEntry {
	var out []*ps2mc.DirEntry
	for _, e := range entries {
		n := e.NameStr()
		if e.Exists() && n != "." && n != ".." {
			out = append(out, e)
		}
	}
	return out
}

func timeStr(t ps2mc.PS2Time) string {
	tt := t.ToTime()
	if tt.IsZero() {
		return ""
	}
	return tt.Format(time.RFC3339)
}

// ─── API ─────────────────────────────────────────────────────────────────────

func jsOpen(_ js.Value, args []js.Value) any {
	return guard(func() any {
		if len(args) < 1 {
			return fail(fmt.Errorf("open: missing Uint8Array argument"))
		}
		openTrace := &ps2mc.Tracer{Limit: traceLimit}
		mc, err := ps2mc.OpenBytesTraced(toBytes(args[0]), openTrace)
		if err != nil {
			return fail(err)
		}
		current = mc

		var tree []any
		listTrace, err := mc.Trace(traceLimit, func() (e error) {
			tree, e = buildTree(mc, nil, "", 0)
			return
		})
		if err != nil {
			return fail(err)
		}
		return result(map[string]any{
			"info":  info(mc),
			"tree":  tree,
			"trace": traceJS(append(openTrace.Events, listTrace.Events...)),
		})
	})
}

func info(mc *ps2mc.MemCard) map[string]any {
	sb := mc.SB
	var ifc []any
	for _, v := range sb.IFCList {
		if v != 0 && v != 0xFFFFFFFF {
			ifc = append(ifc, v)
		}
	}
	return map[string]any{
		"magic":           strings.TrimRight(string(sb.Magic[:]), "\x00 "),
		"version":         strings.TrimRight(string(sb.Version[:]), "\x00 "),
		"pageLen":         int(sb.PageLen),
		"pagesPerCluster": int(sb.PagesPerCluster),
		"pagesPerBlock":   int(sb.PagesPerBlock),
		"clusterSize":     int(sb.ClusterSize()),
		"clustersPerCard": int(sb.ClustersPerCard),
		"allocOffset":     int(sb.AllocOffset),
		"allocEnd":        int(sb.AllocEnd),
		"rootDirCluster":  int(sb.RootDirCluster),
		"backupBlock1":    int(sb.BackupBlock1),
		"backupBlock2":    int(sb.BackupBlock2),
		"cardType":        int(sb.CardType),
		"cardFlags":       int(sb.CardFlags),
		"spareSize":       int(mc.SpareSize),
		"ifcList":         ifc,
	}
}

// buildTree returns a JS-friendly nested listing. dir == nil means root.
func buildTree(mc *ps2mc.MemCard, dir *ps2mc.DirEntry, prefix string, depth int) ([]any, error) {
	var entries []*ps2mc.DirEntry
	var err error
	if dir == nil {
		entries, err = mc.ListRootDir()
	} else {
		entries, err = mc.ListSubDir(dir)
	}
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, e := range visible(entries) {
		p := path.Join(prefix, e.NameStr())
		node := map[string]any{
			"name":     e.NameStr(),
			"path":     p,
			"mode":     e.ModeString(),
			"isDir":    e.IsDirectory(),
			"hidden":   e.IsHidden(),
			"length":   int(e.Length),
			"cluster":  int(e.Cluster),
			"created":  timeStr(e.Created),
			"modified": timeStr(e.Modified),
		}
		if e.IsDirectory() && depth < 8 {
			children, err := buildTree(mc, e, p, depth+1)
			if err != nil {
				node["error"] = err.Error()
				children = []any{}
			}
			node["children"] = children
			if meta := saveMeta(mc, e, p); meta != nil {
				for k, v := range meta {
					node[k] = v
				}
			}
		}
		out = append(out, node)
	}
	return out, nil
}

// saveMeta reads icon.sys (if present) and determines which icon file to show.
func saveMeta(mc *ps2mc.MemCard, dir *ps2mc.DirEntry, p string) map[string]any {
	entries, err := mc.ListSubDir(dir)
	if err != nil {
		return nil
	}
	files := map[string]*ps2mc.DirEntry{}
	var fallback string
	for _, e := range visible(entries) {
		if !e.IsFile() {
			continue
		}
		n := e.NameStr()
		files[strings.ToLower(n)] = e
		l := strings.ToLower(n)
		if fallback == "" && (strings.HasSuffix(l, ".ico") || strings.HasSuffix(l, ".icn")) {
			fallback = n
		}
	}
	out := map[string]any{}
	iconFile := fallback
	if sysE, ok := files["icon.sys"]; ok {
		if raw, err := mc.ReadFile(sysE); err == nil {
			if is, err := ps2mc.ParseIconSys(raw); err == nil {
				var bg []any
				for _, c := range is.BgColors {
					bg = append(bg, []any{c[0], c[1], c[2], c[3]})
				}
				out["iconSys"] = map[string]any{
					"title":      toJSBytes(is.TitleRaw),
					"titleBreak": is.TitleBreak,
					"bgColors":   bg,
					"iconNormal": is.IconNormal,
					"iconCopy":   is.IconCopy,
					"iconDelete": is.IconDelete,
				}
				if e, ok := files[strings.ToLower(is.IconNormal)]; ok {
					iconFile = e.NameStr()
				}
			}
		}
	}
	if iconFile != "" {
		out["iconPath"] = path.Join(p, iconFile)
	}
	return out
}

func float32s(f []float32) js.Value {
	b := make([]byte, len(f)*4)
	for i, v := range f {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(v))
	}
	return js.Global().Get("Float32Array").New(toJSBytes(b).Get("buffer"))
}

func jsReadIcon(_ js.Value, args []js.Value) any {
	return guard(func() any {
		if current == nil {
			return fail(fmt.Errorf("no memory card loaded"))
		}
		if len(args) < 1 {
			return fail(fmt.Errorf("readIcon: missing path"))
		}
		e, err := lookup(current, args[0].String())
		if err != nil {
			return fail(err)
		}
		data, err := current.ReadFile(e)
		if err != nil {
			return fail(err)
		}
		ic, err := ps2mc.ParseIcon(data)
		if err != nil {
			return fail(err)
		}
		shapes := make([]any, len(ic.Shapes))
		for i, s := range ic.Shapes {
			shapes[i] = float32s(s)
		}
		icon := map[string]any{
			"vertexCount": ic.VertexCount,
			"texType":     int(ic.TexType),
			"shapes":      shapes,
			"normals":     float32s(ic.Normals),
			"uvs":         float32s(ic.UVs),
			"colors":      toJSBytes(ic.Colors),
		}
		if ic.Texture != nil {
			icon["texture"] = toJSBytes(ic.Texture)
		}
		return result(map[string]any{"icon": icon})
	})
}

// lookup resolves a slash-separated path ("SAVE/file.bin") to a DirEntry.
func lookup(mc *ps2mc.MemCard, p string) (*ps2mc.DirEntry, error) {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	var dir *ps2mc.DirEntry
	for _, part := range parts {
		var entries []*ps2mc.DirEntry
		var err error
		if dir == nil {
			entries, err = mc.ListRootDir()
		} else {
			entries, err = mc.ListSubDir(dir)
		}
		if err != nil {
			return nil, err
		}
		var found *ps2mc.DirEntry
		for _, e := range visible(entries) {
			if e.NameStr() == part {
				found = e
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("%q not found", p)
		}
		dir = found
	}
	return dir, nil
}

func jsReadFile(_ js.Value, args []js.Value) any {
	return guard(func() any {
		if current == nil {
			return fail(fmt.Errorf("no memory card loaded"))
		}
		if len(args) < 1 {
			return fail(fmt.Errorf("readFile: missing path"))
		}
		e, err := lookup(current, args[0].String())
		if err != nil {
			return fail(err)
		}
		data, err := current.ReadFile(e)
		if err != nil {
			return fail(err)
		}
		return result(map[string]any{"data": toJSBytes(data)})
	})
}

// jsExtractZip builds a ZIP of one save directory (if a name is given) or of the whole card.
func jsExtractZip(_ js.Value, args []js.Value) any {
	return guard(func() any {
		if current == nil {
			return fail(fmt.Errorf("no memory card loaded"))
		}
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		var warnings []any

		var addDir func(dir *ps2mc.DirEntry, prefix string, depth int) error
		addDir = func(dir *ps2mc.DirEntry, prefix string, depth int) error {
			var entries []*ps2mc.DirEntry
			var err error
			if dir == nil {
				entries, err = current.ListRootDir()
			} else {
				entries, err = current.ListSubDir(dir)
			}
			if err != nil {
				return err
			}
			for _, e := range visible(entries) {
				p := path.Join(prefix, e.NameStr())
				mod := e.Modified.ToTime()
				if e.IsDirectory() {
					if depth >= 8 {
						continue
					}
					if _, err := zw.CreateHeader(&zip.FileHeader{Name: p + "/", Modified: mod}); err != nil {
						return err
					}
					if err := addDir(e, p, depth+1); err != nil {
						warnings = append(warnings, fmt.Sprintf("%s: %v", p, err))
					}
					continue
				}
				if !e.IsFile() {
					continue
				}
				data, err := current.ReadFile(e)
				if err != nil {
					warnings = append(warnings, fmt.Sprintf("%s: %v", p, err))
					continue
				}
				w, err := zw.CreateHeader(&zip.FileHeader{Name: p, Method: zip.Deflate, Modified: mod})
				if err != nil {
					return err
				}
				if _, err := w.Write(data); err != nil {
					return err
				}
			}
			return nil
		}

		var err error
		if len(args) > 0 && args[0].Type() == js.TypeString && args[0].String() != "" {
			name := args[0].String()
			var d *ps2mc.DirEntry
			d, err = lookup(current, name)
			if err == nil {
				if !d.IsDirectory() {
					err = fmt.Errorf("%q is not a directory", name)
				} else {
					err = addDir(d, d.NameStr(), 1)
				}
			}
		} else {
			err = addDir(nil, "", 0)
		}
		if err != nil {
			return fail(err)
		}
		if err := zw.Close(); err != nil {
			return fail(err)
		}
		return result(map[string]any{"data": toJSBytes(buf.Bytes()), "warnings": warnings})
	})
}
