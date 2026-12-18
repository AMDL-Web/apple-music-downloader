package main

import (
	"bytes"
	"encoding/binary"
	"strings"
)

// prepareUI adds a compile-only entry point to locally linked Go js/wasm.
// Streaming instantiation alone still leaves thousands of cold functions
// on the first navigation. A disposable worker calls the entry point once.
//
// Append a private i32 global (initially zero). Before any original instruction,
// every selected function returns immediately if this global is nonzero. Only
// the appended entry point can set it, and it only calls guarded functions.
// No existing indices move. This needs no knowledge of Go's resume PCs,
// stack, memory layout or internal calling convention. Never run a Go import
// or business code while preparing. Fall back to stock -s -w on format drift.
func prepareUI(src []byte) ([]byte, bool) {
	const header = "\x00asm\x01\x00\x00\x00"
	if !bytes.HasPrefix(src, []byte(header)) {
		return nil, false
	}
	r := wasmReader{b: src[len(header):]}
	type section struct {
		id   byte
		data []byte
	}
	var sections []section
	var std [12][]byte
	var names []byte
	// In particular, no start section, imported globals, DWARF or relocations.
	order := []byte{1, 2, 3, 4, 5, 6, 7, 9, 10, 11}
	for len(r.b) > 0 {
		id, data := r.byte(), r.vec()
		if r.bad {
			return nil, false
		}
		if id == 0 {
			c := wasmReader{b: data}
			switch string(c.vec()) {
			case "producers", "go:buildid":
			case "name":
				if names != nil || c.byte() != 1 {
					return nil, false
				}
				names = c.vec()
				if !c.done() {
					return nil, false
				}
				continue // Strip the function names after selecting the compile set.
			default:
				return nil, false
			}
		} else {
			if len(order) == 0 || id != order[0] {
				return nil, false
			}
			order = order[1:]
			std[id] = data
		}
		sections = append(sections, section{id, data})
	}
	if len(order) > 0 || names == nil {
		return nil, false
	}
	types := wasmReader{b: std[1]}
	// The guarded calls and the new export use type 0, (i32) -> i32.
	if types.uint() == 0 || !bytes.HasPrefix(types.b, []byte{0x60, 1, 0x7f, 1, 0x7f}) {
		return nil, false
	}
	imports := wasmReader{b: std[2]}
	base := imports.uint()
	for range base {
		if string(imports.vec()) != "gojs" {
			return nil, false
		}
		imports.vec()
		if imports.byte() != 0 || imports.bad {
			return nil, false
		}
		imports.uint()
	}
	if !imports.done() {
		return nil, false
	}
	exports := wasmReader{b: std[7]}
	if exports.uint() != 4 {
		return nil, false
	}
	for _, name := range []string{"run", "resume", "getsp", "mem"} {
		if string(exports.vec()) != name {
			return nil, false
		}
		exports.byte()
		exports.uint()
	}
	if !exports.done() {
		return nil, false
	}

	globals := wasmReader{b: std[6]}
	flag := globals.uint()
	if globals.bad || flag > len(globals.b) {
		return nil, false
	}
	// global.get flag; if; i32.const 0; return; end
	guard := append(putUint([]byte{0x23}, flag), 0x04, 0x40, 0x41, 0, 0x0f, 0x0b)
	// No locals. Set the flag, call each guarded function with 0, drop its
	// dummy return value, then reset the flag before leaving the export.
	calls := putUint([]byte{0, 0x41, 1, 0x24}, flag)
	nt, ft, ct := wasmReader{b: names}, wasmReader{b: std[3]}, wasmReader{b: std[10]}
	n := ft.uint()
	if n <= 0 || n > len(ft.b) || nt.uint() != n || ct.uint() != n {
		return nil, false
	}
	code := putUint(make([]byte, 0, len(std[10])+n*len(guard)), n+1)
	selected := 0
	for i := range n {
		if nt.uint() != base+i {
			return nil, false
		}
		name, typ, body := nt.vec(), ft.uint(), ct.vec()
		if nt.bad || ft.bad || ct.bad {
			return nil, false
		}
		if typ != 0 || !prepareFunction(string(name)) {
			code = putVec(code, body)
			continue
		}
		// Insert after the local declarations, outside all original blocks.
		locals := wasmReader{b: body}
		for range locals.uint() {
			count, t := locals.uint(), locals.byte()
			if count <= 0 || t < 0x7c || t > 0x7f {
				return nil, false
			}
		}
		if locals.bad || len(locals.b) == 0 || body[len(body)-1] != 0x0b {
			return nil, false
		}
		code = putUint(code, len(body)+len(guard))
		code = append(code, body[:len(body)-len(locals.b)]...)
		code = append(code, guard...)
		code = append(code, locals.b...)
		calls = append(putUint(append(calls, 0x41, 0, 0x10), base+i), 0x1a)
		selected++
	}
	if !nt.done() || !ft.done() || !ct.done() || selected == 0 || len(calls) > 256<<10 {
		return nil, false
	}
	calls = append(putUint(append(calls, 0x41, 0, 0x24), flag), 0x41, 1, 0x0b)
	std[10] = putVec(code, calls)
	std[3] = appendEntry(std[3], []byte{0})
	std[6] = appendEntry(std[6], []byte{0x7f, 1, 0x41, 0, 0x0b}) // mutable i32 initialized to 0
	entry := append(putVec(nil, []byte("__amdlWarm")), 0)
	std[7] = appendEntry(std[7], putUint(entry, base+n))
	dst := make([]byte, 0, len(src)+len(calls)+selected*len(guard))
	dst = append(dst, header...)
	for _, s := range sections {
		if s.id != 0 {
			s.data = std[s.id]
		}
		dst = putVec(append(dst, s.id), s.data)
	}
	return dst, true
}

// Select by Go link name, never by function ordinal. Limit eager work to
// desktop UI, its rendering engine and common first-frame helpers.
func prepareFunction(name string) bool {
	if link, ok := strings.CutPrefix(name, "github.com_egoist_mygo_"); ok {
		return prepareMyGo(link)
	}
	for _, prefix := range []string{
		"amdl_apps_desktop_internal_ui.", "amdl_apps_desktop_internal_widgets.",
		"amdl_apps_desktop_internal_artwork.", "amdl_apps_desktop_internal_browserimage.",
		"amdl_apps_desktop_internal_store.", "amdl_apps_desktop_locales.",
		"amdl_internal_client.", "amdl_internal_format.",
		"fmt.", "time.", "slices.", "strings.", "golang.org_x_text_", "type_.eq.",
	} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// Graphics compilers, the software rasterizer and catalog setup can
// compile on demand. UI work runs in the shared generic method bodies.
// Don't eagerly compile all concrete wrappers kept for reflection.
func prepareMyGo(link string) bool {
	pkg, symbol, _ := strings.Cut(link, ".")
	switch pkg {
	case "internal_svg", "internal_raster", "i18n":
		return false
	case "ui":
		// __Generic_arg__.Method or Generic_arg_.Method. Keep private
		// receivers, go.shape bodies and method values used by callbacks.
		receiver, _, method := strings.Cut(strings.TrimPrefix(symbol, "__"), "_.")
		if !method || receiver == "" || receiver[0] < 'A' || receiver[0] > 'Z' || !strings.Contains(receiver, "_") {
			return true
		}
		return strings.Contains(symbol, "_go.shape.") || strings.HasSuffix(symbol, "_fm")
	default:
		return !strings.HasPrefix(pkg, "internal_shader")
	}
}

// WebAssembly vectors and indices use unsigned 32-bit LEB128.
type wasmReader struct {
	b   []byte
	bad bool
}

func (r *wasmReader) byte() byte {
	if len(r.b) == 0 {
		r.bad = true
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}
func (r *wasmReader) uint() int {
	n, l := binary.Uvarint(r.b)
	if l <= 0 || l > 5 || n > 0xffffffff || int(n) < 0 {
		r.bad = true
		return 0
	}
	r.b = r.b[l:]
	return int(n)
}
func (r *wasmReader) vec() []byte {
	n := r.uint()
	if r.bad || n > len(r.b) {
		r.bad = true
		return nil
	}
	x := r.b[:n]
	r.b = r.b[n:]
	return x
}
func (r *wasmReader) done() bool     { return !r.bad && len(r.b) == 0 }
func putUint(b []byte, n int) []byte { return binary.AppendUvarint(b, uint64(n)) }
func putVec(b, data []byte) []byte   { return append(putUint(b, len(data)), data...) }
func appendEntry(src, entry []byte) []byte {
	r := wasmReader{b: src}
	n := r.uint()
	return append(append(putUint(nil, n+1), r.b...), entry...)
}
