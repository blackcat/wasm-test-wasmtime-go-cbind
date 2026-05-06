// Generic, component-agnostic Go wrapper around the wasmtime component-model
// C API. Knows how to load a WASI p2 component and call functions whose args
// and results are restricted to `string` and resource handles.
//
// Both the Go-direct demo (direct.go) and the Tengo runtime (tengo.go) are
// built on top of this — neither knows anything about specific WIT names.

package main

/*
#cgo CFLAGS: -I${SRCDIR}/third_party/wasmtime-c-api/include -Wno-unused-parameter
#cgo LDFLAGS: -L${SRCDIR}/third_party/wasmtime-c-api/lib -lwasmtime
#cgo darwin LDFLAGS: -Wl,-rpath,${SRCDIR}/third_party/wasmtime-c-api/lib
#cgo linux LDFLAGS: -Wl,-rpath,${SRCDIR}/third_party/wasmtime-c-api/lib

#include <stdlib.h>
#include <wasm.h>
#include <wasi.h>
#include <wasmtime.h>
#include <wasmtime/component.h>

#include "wasmtime_shim.h"
*/
import "C"

import (
	"fmt"
	"os"
	"strings"
	"unsafe"
)

// Component is a loaded + instantiated WASI p2 component.
//
// Owns the wasmtime engine, store, linker, and component handles for its
// whole lifetime; Close() releases them in the correct order.
type Component struct {
	engine    *C.wasm_engine_t
	component *C.wasmtime_component_t
	linker    *C.wasmtime_component_linker_t
	store     *C.wasmtime_store_t
	ctx       *C.wasmtime_context_t
	instance  C.wasmtime_component_instance_t
}

// Resource is a typed handle to a guest-defined resource. Borrow/own
// distinction is handled implicitly by wasmtime based on the WIT signature
// of the call site.
type Resource struct {
	raw    *C.wasmtime_component_resource_any_t
	ctx    *C.wasmtime_context_t
	closed bool
}

// Value is either a string or a resource. It's the only data shape this
// PoC marshals across the WIT boundary.
type Value struct {
	kind valueKind
	str  string
	res  *Resource
}

type valueKind uint8

const (
	valueKindNone valueKind = iota
	valueKindString
	valueKindResource
)

// StringValue wraps a string for use as an arg or result.
func StringValue(s string) Value { return Value{kind: valueKindString, str: s} }

// ResourceValue wraps a resource handle for use as an arg or result.
func ResourceValue(r *Resource) Value { return Value{kind: valueKindResource, res: r} }

// IsString reports whether v carries a string.
func (v Value) IsString() bool { return v.kind == valueKindString }

// IsResource reports whether v carries a resource handle.
func (v Value) IsResource() bool { return v.kind == valueKindResource }

// String returns the underlying string (panics if not a string).
func (v Value) String() string {
	if v.kind != valueKindString {
		panic("Value.String() called on non-string Value")
	}
	return v.str
}

// Resource returns the underlying handle (panics if not a resource).
func (v Value) Resource() *Resource {
	if v.kind != valueKindResource {
		panic("Value.Resource() called on non-resource Value")
	}
	return v.res
}

// LoadComponent reads, compiles, and instantiates a component from disk.
func LoadComponent(path string) (*Component, error) {
	bytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read component: %w", err)
	}
	if len(bytes) == 0 {
		return nil, fmt.Errorf("empty component bytes")
	}

	engine := C.wasm_engine_new()

	var component *C.wasmtime_component_t
	cerr := C.wasmtime_component_new(
		engine,
		(*C.uint8_t)(unsafe.Pointer(&bytes[0])),
		C.size_t(len(bytes)),
		&component,
	)
	if e := goError(cerr); e != nil {
		C.wasm_engine_delete(engine)
		return nil, fmt.Errorf("compile: %w", e)
	}

	linker := C.wasmtime_component_linker_new(engine)

	// Wire up the WASI p2 host implementation for any wasi:* imports the
	// component pulls in via stdlib (stdio, env, exit, …). For components
	// built on `wasm32-wasip2`, this is the cheapest way to satisfy them.
	if cerr := C.wasmtime_component_linker_add_wasip2(linker); cerr != nil {
		e := goError(cerr)
		C.wasmtime_component_linker_delete(linker)
		C.wasmtime_component_delete(component)
		C.wasm_engine_delete(engine)
		return nil, fmt.Errorf("link wasip2: %w", e)
	}

	store := C.wasmtime_store_new(engine, nil, nil)
	ctx := C.wasmtime_store_context(store)

	// Provide a runtime WASI context so the wired-up imports have somewhere
	// to read/write. `inherit_*` makes the component's stdio share the host's.
	wasiConfig := C.wasi_config_new()
	C.wasi_config_inherit_stdin(wasiConfig)
	C.wasi_config_inherit_stdout(wasiConfig)
	C.wasi_config_inherit_stderr(wasiConfig)
	C.wasi_config_inherit_env(wasiConfig)
	if cerr := C.wasmtime_context_set_wasi(ctx, wasiConfig); cerr != nil {
		e := goError(cerr)
		C.wasmtime_store_delete(store)
		C.wasmtime_component_linker_delete(linker)
		C.wasmtime_component_delete(component)
		C.wasm_engine_delete(engine)
		return nil, fmt.Errorf("set wasi context: %w", e)
	}

	var instance C.wasmtime_component_instance_t
	if cerr := C.wasmtime_component_linker_instantiate(linker, ctx, component, &instance); cerr != nil {
		e := goError(cerr)
		C.wasmtime_store_delete(store)
		C.wasmtime_component_linker_delete(linker)
		C.wasmtime_component_delete(component)
		C.wasm_engine_delete(engine)
		return nil, fmt.Errorf("instantiate: %w", e)
	}

	return &Component{
		engine:    engine,
		component: component,
		linker:    linker,
		store:     store,
		ctx:       ctx,
		instance:  instance,
	}, nil
}

// Close releases everything owned by the component. Safe to call multiple
// times. After Close, the Component must not be used.
func (c *Component) Close() {
	if c == nil || c.engine == nil {
		return
	}
	C.wasmtime_store_delete(c.store)
	C.wasmtime_component_linker_delete(c.linker)
	C.wasmtime_component_delete(c.component)
	C.wasm_engine_delete(c.engine)
	c.engine = nil
}

// Call invokes a single-result function on the component.
//
//   - iface: interface name (e.g. "demo:tables/api"); empty if the function
//     is exported at the component root.
//   - name: function export name within that interface (e.g.
//     "[static]table.from-json", "[method]table.find-column").
//   - args: input values; only string and resource are supported.
//
// Result interpretation:
//   - Bare `string` / resource return: returned as a Value.
//   - `result<X, string>`, Ok branch: X returned as a Value.
//   - `result<X, string>`, Err branch: returns a Value{} and a Go error
//     wrapping the err string.
//   - Trap (e.g. guest panic): returns a Value{} and a Go error.
func (c *Component) Call(iface, name string, args []Value) (Value, error) {
	fn, err := c.lookupFunc(iface, name)
	if err != nil {
		return Value{}, err
	}

	cArgsLen := C.size_t(len(args))
	cArgs := C.shim_val_array_new(cArgsLen)
	defer C.shim_val_array_free(cArgs, cArgsLen)

	for i, a := range args {
		slot := C.shim_val_array_at(cArgs, C.size_t(i))
		switch a.kind {
		case valueKindString:
			setStringSlot(slot, a.str)
		case valueKindResource:
			if a.res == nil || a.res.raw == nil {
				return Value{}, fmt.Errorf("arg %d: nil resource handle", i)
			}
			// Clone so that val_delete on the arg slot doesn't release the caller's handle.
			clone := C.wasmtime_component_resource_any_clone(a.res.raw)
			C.shim_val_set_resource(slot, clone)
		default:
			return Value{}, fmt.Errorf("arg %d: unsupported value kind", i)
		}
	}

	results := C.shim_val_array_new(1)
	defer C.shim_val_array_free(results, 1)

	if err := callRaw(&fn, c.ctx, cArgs, cArgsLen, results, 1); err != nil {
		return Value{}, err
	}

	return c.interpretResult(C.shim_val_array_at(results, 0))
}

func (c *Component) interpretResult(r *C.wasmtime_component_val_t) (Value, error) {
	kind := C.shim_val_kind(r)
	if kind == C.WASMTIME_COMPONENT_RESULT {
		inner := C.shim_val_result_inner(r)
		if !bool(C.shim_val_result_is_ok(r)) {
			ik := C.shim_val_kind(inner)
			if ik != C.WASMTIME_COMPONENT_STRING {
				return Value{}, fmt.Errorf("err branch: expected string, got kind %d", int(ik))
			}
			return Value{}, fmt.Errorf("%s", goString(inner))
		}
		return c.interpretBare(inner)
	}
	return c.interpretBare(r)
}

func (c *Component) interpretBare(v *C.wasmtime_component_val_t) (Value, error) {
	switch C.shim_val_kind(v) {
	case C.WASMTIME_COMPONENT_STRING:
		return StringValue(goString(v)), nil
	case C.WASMTIME_COMPONENT_RESOURCE:
		raw := C.shim_val_take_resource(v)
		return ResourceValue(&Resource{raw: raw, ctx: c.ctx}), nil
	default:
		return Value{}, fmt.Errorf("unsupported result kind %d", int(C.shim_val_kind(v)))
	}
}

func (c *Component) lookupFunc(iface, name string) (C.wasmtime_component_func_t, error) {
	var ifaceIdx *C.wasmtime_component_export_index_t
	if iface != "" {
		idx, err := getExportIndex(c.component, nil, iface)
		if err != nil {
			return C.wasmtime_component_func_t{}, err
		}
		defer C.wasmtime_component_export_index_delete(idx)
		ifaceIdx = idx
	}

	funcIdx, err := getExportIndex(c.component, ifaceIdx, name)
	if err != nil {
		return C.wasmtime_component_func_t{}, err
	}
	defer C.wasmtime_component_export_index_delete(funcIdx)

	var f C.wasmtime_component_func_t
	if !bool(C.wasmtime_component_instance_get_func(&c.instance, c.ctx, funcIdx, &f)) {
		return C.wasmtime_component_func_t{}, fmt.Errorf("function not bound: %q", name)
	}
	return f, nil
}

// Close drops + frees a resource. Returns an error if the drop traps (which
// happens, for example, after the guest has panicked — the instance becomes
// poisoned and any re-entry fails). The handle is always freed regardless.
func (r *Resource) Close() error {
	if r == nil || r.raw == nil || r.closed {
		return nil
	}
	r.closed = true
	cerr := C.wasmtime_component_resource_any_drop(r.ctx, r.raw)
	var dropErr error
	if cerr != nil {
		dropErr = goError(cerr)
	}
	C.wasmtime_component_resource_any_delete(r.raw)
	r.raw = nil
	return dropErr
}

func getExportIndex(
	component *C.wasmtime_component_t,
	parent *C.wasmtime_component_export_index_t,
	name string,
) (*C.wasmtime_component_export_index_t, error) {
	cName := C.CString(name)
	defer C.free(unsafe.Pointer(cName))
	idx := C.wasmtime_component_get_export_index(component, parent, cName, C.size_t(len(name)))
	if idx == nil {
		return nil, fmt.Errorf("export not found: %q", name)
	}
	return idx, nil
}

func callRaw(
	fn *C.wasmtime_component_func_t,
	ctx *C.wasmtime_context_t,
	args *C.wasmtime_component_val_t,
	argsLen C.size_t,
	results *C.wasmtime_component_val_t,
	resultsLen C.size_t,
) error {
	if cerr := C.wasmtime_component_func_call(fn, ctx, args, argsLen, results, resultsLen); cerr != nil {
		return fmt.Errorf("call: %w", goError(cerr))
	}
	if cerr := C.wasmtime_component_func_post_return(fn, ctx); cerr != nil {
		return fmt.Errorf("post-return: %w", goError(cerr))
	}
	return nil
}

func setStringSlot(val *C.wasmtime_component_val_t, s string) {
	if len(s) == 0 {
		C.shim_val_set_string(val, nil, 0)
		return
	}
	cs := C.CString(s)
	defer C.free(unsafe.Pointer(cs))
	C.shim_val_set_string(val, cs, C.size_t(len(s)))
}

func goString(val *C.wasmtime_component_val_t) string {
	data := C.shim_val_string_data(val)
	size := C.shim_val_string_size(val)
	if size == 0 {
		return ""
	}
	return C.GoStringN(data, C.int(size))
}

// ComponentSchema is the auto-discovered shape of a component's exports.
// Built from wasmtime's component-type API — no hand-written WIT mirror needed.
type ComponentSchema struct {
	Interfaces map[string]*InterfaceSchema // by canonical export name (e.g. "demo:tables/api")
	Funcs      map[string]string           // standalone funcs at component root: friendly name -> export name
}

// InterfaceSchema is the auto-discovered shape of a single interface export.
type InterfaceSchema struct {
	Resources map[string]*ResourceSchema // by simple name (e.g. "table")
	Funcs     map[string]string          // standalone funcs in the interface: friendly name -> export name
}

// ResourceSchema groups all funcs (constructor, statics, methods) attached
// to a resource. Friendly name -> full export name within the interface.
type ResourceSchema struct {
	Funcs map[string]string
}

// Schema walks the component's type tree and returns a description of its
// exports. Used to drive runtime-discovered bindings (see tengo.go).
func (c *Component) Schema() *ComponentSchema {
	ty := C.wasmtime_component_type(c.component)
	defer C.wasmtime_component_type_delete(ty)

	schema := &ComponentSchema{
		Interfaces: map[string]*InterfaceSchema{},
		Funcs:      map[string]string{},
	}

	count := C.wasmtime_component_type_export_count(ty, c.engine)
	for i := C.size_t(0); i < count; i++ {
		var nameC *C.char
		var nameLen C.size_t
		var item C.wasmtime_component_item_t
		if !bool(C.wasmtime_component_type_export_nth(ty, c.engine, i, &nameC, &nameLen, &item)) {
			continue
		}
		name := C.GoStringN(nameC, C.int(nameLen))

		switch C.shim_item_kind(&item) {
		case C.WASMTIME_COMPONENT_ITEM_COMPONENT_INSTANCE:
			schema.Interfaces[name] = walkInstance(C.shim_item_instance(&item), c.engine)
		case C.WASMTIME_COMPONENT_ITEM_COMPONENT_FUNC:
			schema.Funcs[friendlyName(name)] = name
		}

		C.wasmtime_component_item_delete(&item)
	}
	return schema
}

func walkInstance(inst *C.wasmtime_component_instance_type_t, engine *C.wasm_engine_t) *InterfaceSchema {
	is := &InterfaceSchema{
		Resources: map[string]*ResourceSchema{},
		Funcs:     map[string]string{},
	}

	count := C.wasmtime_component_instance_type_export_count(inst, engine)
	for i := C.size_t(0); i < count; i++ {
		var nameC *C.char
		var nameLen C.size_t
		var item C.wasmtime_component_item_t
		if !bool(C.wasmtime_component_instance_type_export_nth(inst, engine, i, &nameC, &nameLen, &item)) {
			continue
		}
		name := C.GoStringN(nameC, C.int(nameLen))
		kind := C.shim_item_kind(&item)
		C.wasmtime_component_item_delete(&item)

		switch kind {
		case C.WASMTIME_COMPONENT_ITEM_COMPONENT_FUNC:
			res, member := parseResourceMember(name)
			if res != "" {
				if _, ok := is.Resources[res]; !ok {
					is.Resources[res] = &ResourceSchema{Funcs: map[string]string{}}
				}
				is.Resources[res].Funcs[friendlyName(member)] = name
			} else {
				is.Funcs[friendlyName(name)] = name
			}
		case C.WASMTIME_COMPONENT_ITEM_RESOURCE:
			if _, ok := is.Resources[name]; !ok {
				is.Resources[name] = &ResourceSchema{Funcs: map[string]string{}}
			}
		}
	}
	return is
}

// parseResourceMember decodes the canonical-ABI prefixes:
//
//	"[static]X.foo"      -> ("X", "foo")
//	"[method]X.foo"      -> ("X", "foo")
//	"[constructor]X"     -> ("X", "new")
//	"foo"                -> ("",  "foo")
//
// Returning "" for resource means the export is a standalone function.
func parseResourceMember(name string) (resource, member string) {
	if !strings.HasPrefix(name, "[") {
		return "", name
	}
	end := strings.Index(name, "]")
	if end <= 0 {
		return "", name
	}
	tag := name[1:end]
	rest := name[end+1:]
	if dot := strings.Index(rest, "."); dot >= 0 {
		return rest[:dot], rest[dot+1:]
	}
	switch tag {
	case "constructor":
		return rest, "new"
	default:
		// e.g. [resource-drop]X — internal infrastructure, treat as standalone-on-resource
		return rest, tag
	}
}

func friendlyName(s string) string {
	return strings.ReplaceAll(s, "-", "_")
}

func goError(err *C.wasmtime_error_t) error {
	if err == nil {
		return nil
	}
	var msg C.wasm_byte_vec_t
	C.wasmtime_error_message(err, &msg)
	s := C.GoStringN(msg.data, C.int(msg.size))
	C.wasm_byte_vec_delete(&msg)
	C.wasmtime_error_delete(err)
	return fmt.Errorf("%s", s)
}
