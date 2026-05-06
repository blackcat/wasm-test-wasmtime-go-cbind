// Thin C shim around wasmtime's component_val_t. The val_t is a tagged
// union and reaching into its fields from cgo is painful, so we expose the
// reads/writes we need through plain functions instead.

#ifndef WASMTIME_SHIM_H
#define WASMTIME_SHIM_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#include <wasmtime/component/func.h>
#include <wasmtime/component/instance.h>
#include <wasmtime/component/types/component.h>
#include <wasmtime/component/types/instance.h>
#include <wasmtime/component/val.h>

// Allocate `count` zero-initialized vals (kind = BOOL, payload = 0).
// Safe to pass to wasmtime_component_val_delete on each slot afterwards.
wasmtime_component_val_t *shim_val_array_new(size_t count);

// Calls wasmtime_component_val_delete on each slot, then frees the array.
void shim_val_array_free(wasmtime_component_val_t *arr, size_t count);

// Returns a pointer to slot `i` in the array.
wasmtime_component_val_t *shim_val_array_at(wasmtime_component_val_t *arr,
                                            size_t i);

// Sets `val` to a STRING val. Copies `len` bytes from `data` into a heap
// buffer the val will own (released by wasmtime_component_val_delete).
void shim_val_set_string(wasmtime_component_val_t *val, const char *data,
                         size_t len);

// Sets `val` to a RESOURCE val that takes ownership of the given handle.
// Pass a clone if you don't want the val_delete on `val` to release your
// own handle.
void shim_val_set_resource(wasmtime_component_val_t *val,
                           wasmtime_component_resource_any_t *res);

// Returns val->kind (one of WASMTIME_COMPONENT_*).
uint8_t shim_val_kind(const wasmtime_component_val_t *val);

// STRING accessors.
const char *shim_val_string_data(const wasmtime_component_val_t *val);
size_t shim_val_string_size(const wasmtime_component_val_t *val);

// RESULT accessors. inner() returns the heap pointer to the inner val
// (owned by `val`'s val_delete).
bool shim_val_result_is_ok(const wasmtime_component_val_t *val);
wasmtime_component_val_t *shim_val_result_inner(wasmtime_component_val_t *val);

// RESOURCE accessor — borrowed pointer, still owned by `val`.
wasmtime_component_resource_any_t *
shim_val_resource(const wasmtime_component_val_t *val);

// Take the resource out of `val`. After this call `val` is reset (kind=BOOL)
// so val_delete won't release the resource.
wasmtime_component_resource_any_t *
shim_val_take_resource(wasmtime_component_val_t *val);

// ---- Component type introspection ----
//
// Cgo can't reach into a C union, so we expose typed accessors for the
// kind+payload pair returned by wasmtime_component_type_*_export_nth.

uint8_t shim_item_kind(const wasmtime_component_item_t *item);

// Valid only when shim_item_kind(item) == WASMTIME_COMPONENT_ITEM_COMPONENT_INSTANCE.
wasmtime_component_instance_type_t *
shim_item_instance(const wasmtime_component_item_t *item);

#endif // WASMTIME_SHIM_H
