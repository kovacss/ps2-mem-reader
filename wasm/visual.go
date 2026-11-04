//go:build js && wasm

package main

import (
	"encoding/binary"
	"fmt"
	"syscall/js"

	"ps2-mem-reader/ps2mc"
)

// traceLimit caps recorded events so huge reads can't exhaust memory.
const traceLimit = 200000

func uint32s(v []uint32) js.Value {
	b := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[i*4:], x)
	}
	return js.Global().Get("Uint32Array").New(toJSBytes(b).Get("buffer"))
}

func int32s(v []int32) js.Value {
	b := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[i*4:], uint32(x))
	}
	return js.Global().Get("Int32Array").New(toJSBytes(b).Get("buffer"))
}

func traceJS(ev []ps2mc.TraceEvent) map[string]any {
	n := len(ev)
	op := make([]byte, n)
	kind := make([]byte, n)
	page := make([]uint32, n)
	cluster := make([]uint32, n)
	alloc := make([]int32, n)
	value := make([]uint32, n)
	pathIdx := make([]int32, n)
	kinds, kindIdx := []any{}, map[string]int{}
	paths, pIdx := []any{""}, map[string]int{"": 0}
	for i, e := range ev {
		if e.Op == ps2mc.OpFATLookup {
			op[i] = 1
		}
		k, ok := kindIdx[e.Kind]
		if !ok {
			k = len(kinds)
			kindIdx[e.Kind] = k
			kinds = append(kinds, e.Kind)
		}
		kind[i] = byte(k)
		p, ok := pIdx[e.Path]
		if !ok {
			p = len(paths)
			pIdx[e.Path] = p
			paths = append(paths, e.Path)
		}
		pathIdx[i] = int32(p)
		page[i], cluster[i], alloc[i], value[i] = e.Page, e.Cluster, int32(e.Alloc), e.Value
	}
	out := map[string]any{
		"count": n, "op": toJSBytes(op), "kind": toJSBytes(kind), "kinds": kinds,
		"page": uint32s(page), "cluster": uint32s(cluster), "alloc": int32s(alloc),
		"value": uint32s(value), "path": int32s(pathIdx), "paths": paths,
		"truncated": n >= traceLimit,
	}
	if current != nil {
		out["pageStride"] = int(current.PageStride())
	}
	return out
}

func jsLayout(_ js.Value, _ []js.Value) any {
	return guard(func() any {
		if current == nil {
			return fail(fmt.Errorf("no memory card loaded"))
		}
		l := current.BuildLayout()
		regions := make([]byte, len(l.Regions))
		for i, r := range l.Regions {
			regions[i] = byte(r)
		}
		owners := make([]any, len(l.Owners))
		for i, o := range l.Owners {
			m := map[string]any{
				"path": o.Path, "isDir": o.IsDir, "hidden": o.Hidden,
				"length": int(o.Length), "chain": uint32s(o.Chain),
			}
			if o.Error != "" {
				m["error"] = o.Error
			}
			owners[i] = m
		}
		return result(map[string]any{
			"regions":     toJSBytes(regions),
			"ownerOf":     int32s(l.OwnerOf),
			"owners":      owners,
			"ifcClusters": uint32s(l.IFCClusters),
			"fatClusters": uint32s(l.FATClusters),
			"fat":         uint32s(l.FAT),
		})
	})
}

func jsTraceFile(_ js.Value, args []js.Value) any {
	return guard(func() any {
		if current == nil {
			return fail(fmt.Errorf("no memory card loaded"))
		}
		if len(args) < 1 {
			return fail(fmt.Errorf("traceFile: missing path"))
		}
		p := args[0].String()
		size := 0
		t, err := current.Trace(traceLimit, func() error {
			e, err := lookup(current, p)
			if err != nil {
				return err
			}
			if e.IsDirectory() {
				_, err = current.ListSubDir(e)
				return err
			}
			data, err := current.ReadFile(e)
			size = len(data)
			return err
		})
		if err != nil {
			return fail(err)
		}
		return result(map[string]any{"trace": traceJS(t.Events), "size": size})
	})
}

func jsRawPage(_ js.Value, args []js.Value) any {
	return guard(func() any {
		if current == nil {
			return fail(fmt.Errorf("no memory card loaded"))
		}
		if len(args) < 1 {
			return fail(fmt.Errorf("rawPage: missing page number"))
		}
		page := uint32(args[0].Int())
		data, spare, err := current.RawPage(page)
		if err != nil {
			return fail(err)
		}
		return result(map[string]any{
			"data": toJSBytes(data), "spare": toJSBytes(spare),
			"offset": float64(int64(page) * current.PageStride()),
		})
	})
}
