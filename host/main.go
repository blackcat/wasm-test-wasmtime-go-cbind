// Demo Go host that loads a WASI p2 component and calls its exported
// resource methods using only string-typed args. The component is built
// against `wasm32-unknown-unknown` and has zero WASI imports, so we don't
// need to provide any p2 host implementation.
//
// Wired up against wasmtime v41 C API in ../host/third_party/wasmtime-c-api.

package main

/*
#cgo CFLAGS: -I${SRCDIR}/third_party/wasmtime-c-api/include -Wno-unused-parameter
#cgo LDFLAGS: -L${SRCDIR}/third_party/wasmtime-c-api/lib -lwasmtime
#cgo darwin LDFLAGS: -Wl,-rpath,${SRCDIR}/third_party/wasmtime-c-api/lib
#cgo linux LDFLAGS: -Wl,-rpath,${SRCDIR}/third_party/wasmtime-c-api/lib

#include <stdlib.h>
#include <wasm.h>
#include <wasmtime.h>
#include <wasmtime/component.h>

#include "wasmtime_shim.h"
*/
import "C"

import (
	"fmt"
	"os"
	"unsafe"
)

const (
	interfaceName   = "demo:tables/api"
	fromJSONName    = "[static]table.from-json"
	findColumnName  = "[method]table.find-column"
	alwaysPanicName = "[static]table.always-panic"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: host <component.wasm>")
		os.Exit(2)
	}

	wasmBytes, err := os.ReadFile(os.Args[1])
	if err != nil {
		fatalf("read component: %v", err)
	}

	engine := C.wasm_engine_new()
	defer C.wasm_engine_delete(engine)

	component, err := compileComponent(engine, wasmBytes)
	if err != nil {
		fatalf("compile: %v", err)
	}
	defer C.wasmtime_component_delete(component)

	linker := C.wasmtime_component_linker_new(engine)
	defer C.wasmtime_component_linker_delete(linker)

	store := C.wasmtime_store_new(engine, nil, nil)
	defer C.wasmtime_store_delete(store)
	ctx := C.wasmtime_store_context(store)

	var instance C.wasmtime_component_instance_t
	if cerr := C.wasmtime_component_linker_instantiate(linker, ctx, component, &instance); cerr != nil {
		fatalf("instantiate: %v", goError(cerr))
	}

	ifaceIdx, err := getExportIndex(component, nil, interfaceName)
	if err != nil {
		fatalf("%v", err)
	}
	defer C.wasmtime_component_export_index_delete(ifaceIdx)

	fromJSONFunc, err := lookupFunc(component, ctx, &instance, ifaceIdx, fromJSONName)
	if err != nil {
		fatalf("%v", err)
	}
	findColFunc, err := lookupFunc(component, ctx, &instance, ifaceIdx, findColumnName)
	if err != nil {
		fatalf("%v", err)
	}
	panicFunc, err := lookupFunc(component, ctx, &instance, ifaceIdx, alwaysPanicName)
	if err != nil {
		fatalf("%v", err)
	}

	// 1. Build a table.
	spec := `{"columns":[` +
		`{"name":"sample_id","type":"i32"},` +
		`{"name":"barcode","type":"string"},` +
		`{"name":"counts","type":"f64"}` +
		`]}`
	fmt.Printf(">> from-json(%s)\n", spec)
	table, err := callFromJSON(ctx, &fromJSONFunc, spec)
	if err != nil {
		fatalf("from-json: %v", err)
	}
	fmt.Println("   -> table resource handle acquired")
	defer func() {
		if cerr := C.wasmtime_component_resource_any_drop(ctx, table); cerr != nil {
			fmt.Fprintf(os.Stderr, "drop: %v\n", goError(cerr))
		}
		C.wasmtime_component_resource_any_delete(table)
	}()

	// 2. Look up some columns.
	for _, sel := range []string{
		`{"name":"sample_id"}`,
		`{"name":"counts"}`,
		`{"name":"missing"}`,
	} {
		fmt.Printf(">> find-column(%s)\n", sel)
		ok, value, err := callFindColumn(ctx, &findColFunc, table, sel)
		if err != nil {
			fmt.Printf("   call error: %v\n", err)
			continue
		}
		if ok {
			fmt.Printf("   ok:  %s\n", value)
		} else {
			fmt.Printf("   err: %s\n", value)
		}
	}

	// 3. Trigger a guest panic and observe it as a host-side call error.
	msg := "everything is on fire"
	fmt.Printf(">> always-panic(%q)\n", msg)
	if _, err := callAlwaysPanic(ctx, &panicFunc, msg); err != nil {
		fmt.Printf("   trap: %v\n", err)
	} else {
		fmt.Println("   wat — call returned normally?")
	}

	// 4. Try to use the same table after the trap — the instance is poisoned.
	postSel := `{"name":"sample_id"}`
	fmt.Printf(">> find-column(%s)  [post-trap]\n", postSel)
	ok, value, err := callFindColumn(ctx, &findColFunc, table, postSel)
	switch {
	case err != nil:
		fmt.Printf("   call error: %v\n", err)
	case ok:
		fmt.Printf("   ok:  %s\n", value)
	default:
		fmt.Printf("   err: %s\n", value)
	}
}

// compileComponent compiles the on-disk component bytes via wasmtime.
func compileComponent(engine *C.wasm_engine_t, bytes []byte) (*C.wasmtime_component_t, error) {
	if len(bytes) == 0 {
		return nil, fmt.Errorf("empty component bytes")
	}
	var component *C.wasmtime_component_t
	cerr := C.wasmtime_component_new(
		engine,
		(*C.uint8_t)(unsafe.Pointer(&bytes[0])),
		C.size_t(len(bytes)),
		&component,
	)
	if e := goError(cerr); e != nil {
		return nil, e
	}
	return component, nil
}

// getExportIndex resolves an export name to an index, optionally nested
// inside `parent` (e.g. an interface index).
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

// lookupFunc resolves a function export under `parent` and binds it to
// the instance, returning the call-ready function handle.
func lookupFunc(
	component *C.wasmtime_component_t,
	ctx *C.wasmtime_context_t,
	instance *C.wasmtime_component_instance_t,
	parent *C.wasmtime_component_export_index_t,
	name string,
) (C.wasmtime_component_func_t, error) {
	idx, err := getExportIndex(component, parent, name)
	if err != nil {
		return C.wasmtime_component_func_t{}, err
	}
	defer C.wasmtime_component_export_index_delete(idx)

	var f C.wasmtime_component_func_t
	if !bool(C.wasmtime_component_instance_get_func(instance, ctx, idx, &f)) {
		return C.wasmtime_component_func_t{}, fmt.Errorf("function not bound: %q", name)
	}
	return f, nil
}

// callFromJSON calls `[static]table.from-json(string) -> result<own<table>, string>`.
// On Ok, returns the (owned) resource handle. On Err, returns the error string.
func callFromJSON(
	ctx *C.wasmtime_context_t,
	fn *C.wasmtime_component_func_t,
	spec string,
) (*C.wasmtime_component_resource_any_t, error) {
	args := C.shim_val_array_new(1)
	defer C.shim_val_array_free(args, 1)
	setStringArg(C.shim_val_array_at(args, 0), spec)

	results := C.shim_val_array_new(1)
	defer C.shim_val_array_free(results, 1)

	if err := callFunc(fn, ctx, args, 1, results, 1); err != nil {
		return nil, err
	}

	r0 := C.shim_val_array_at(results, 0)
	if k := C.shim_val_kind(r0); k != C.WASMTIME_COMPONENT_RESULT {
		return nil, fmt.Errorf("expected result kind, got %d", int(k))
	}
	inner := C.shim_val_result_inner(r0)
	if !bool(C.shim_val_result_is_ok(r0)) {
		return nil, fmt.Errorf("guest returned err: %s", goString(inner))
	}
	if k := C.shim_val_kind(inner); k != C.WASMTIME_COMPONENT_RESOURCE {
		return nil, fmt.Errorf("expected resource in ok branch, got kind %d", int(k))
	}
	return C.shim_val_take_resource(inner), nil
}

// callFindColumn calls
//
//	[method]table.find-column(borrow<table>, string) -> result<string, string>
//
// We pass a clone of the resource handle so the cleanup of the arg val
// doesn't release the caller's handle.
func callFindColumn(
	ctx *C.wasmtime_context_t,
	fn *C.wasmtime_component_func_t,
	table *C.wasmtime_component_resource_any_t,
	selector string,
) (bool, string, error) {
	args := C.shim_val_array_new(2)
	defer C.shim_val_array_free(args, 2)

	clone := C.wasmtime_component_resource_any_clone(table)
	C.shim_val_set_resource(C.shim_val_array_at(args, 0), clone)
	setStringArg(C.shim_val_array_at(args, 1), selector)

	results := C.shim_val_array_new(1)
	defer C.shim_val_array_free(results, 1)

	if err := callFunc(fn, ctx, args, 2, results, 1); err != nil {
		return false, "", err
	}

	r0 := C.shim_val_array_at(results, 0)
	if k := C.shim_val_kind(r0); k != C.WASMTIME_COMPONENT_RESULT {
		return false, "", fmt.Errorf("expected result kind, got %d", int(k))
	}
	inner := C.shim_val_result_inner(r0)
	if k := C.shim_val_kind(inner); k != C.WASMTIME_COMPONENT_STRING {
		return false, "", fmt.Errorf("expected string in result, got kind %d", int(k))
	}
	return bool(C.shim_val_result_is_ok(r0)), goString(inner), nil
}

// callAlwaysPanic calls `[static]table.always-panic(string) -> string`.
// The guest is expected to trap (Rust panic compiles to `unreachable` under
// `panic = "abort"`); we surface that as an error.
func callAlwaysPanic(
	ctx *C.wasmtime_context_t,
	fn *C.wasmtime_component_func_t,
	message string,
) (string, error) {
	args := C.shim_val_array_new(1)
	defer C.shim_val_array_free(args, 1)
	setStringArg(C.shim_val_array_at(args, 0), message)

	results := C.shim_val_array_new(1)
	defer C.shim_val_array_free(results, 1)

	if err := callFunc(fn, ctx, args, 1, results, 1); err != nil {
		return "", err
	}
	r0 := C.shim_val_array_at(results, 0)
	if k := C.shim_val_kind(r0); k != C.WASMTIME_COMPONENT_STRING {
		return "", fmt.Errorf("expected string result, got kind %d", int(k))
	}
	return goString(r0), nil
}

// callFunc wraps wasmtime_component_func_call + post_return error handling.
func callFunc(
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

func setStringArg(val *C.wasmtime_component_val_t, s string) {
	if len(s) == 0 {
		C.shim_val_set_string(val, nil, 0)
		return
	}
	// CString allocates a nul-terminated copy via malloc; the shim copies again
	// into a wasmtime-owned buffer, so we free immediately after.
	c := C.CString(s)
	defer C.free(unsafe.Pointer(c))
	C.shim_val_set_string(val, c, C.size_t(len(s)))
}

func goString(val *C.wasmtime_component_val_t) string {
	data := C.shim_val_string_data(val)
	size := C.shim_val_string_size(val)
	if size == 0 {
		return ""
	}
	return C.GoStringN(data, C.int(size))
}

// goError consumes a wasmtime error and returns it as a Go error (or nil).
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

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", args...)
	os.Exit(1)
}
