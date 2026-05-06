#include "wasmtime_shim.h"

#include <stdlib.h>
#include <string.h>

wasmtime_component_val_t *shim_val_array_new(size_t count) {
  if (count == 0) {
    return NULL;
  }
  return (wasmtime_component_val_t *)calloc(count,
                                            sizeof(wasmtime_component_val_t));
}

void shim_val_array_free(wasmtime_component_val_t *arr, size_t count) {
  if (arr == NULL) {
    return;
  }
  for (size_t i = 0; i < count; i++) {
    wasmtime_component_val_delete(&arr[i]);
  }
  free(arr);
}

wasmtime_component_val_t *shim_val_array_at(wasmtime_component_val_t *arr,
                                            size_t i) {
  return &arr[i];
}

void shim_val_set_string(wasmtime_component_val_t *val, const char *data,
                         size_t len) {
  char *copy = NULL;
  if (len > 0) {
    copy = (char *)malloc(len);
    memcpy(copy, data, len);
  }
  val->kind = WASMTIME_COMPONENT_STRING;
  val->of.string.data = copy;
  val->of.string.size = len;
}

void shim_val_set_resource(wasmtime_component_val_t *val,
                           wasmtime_component_resource_any_t *res) {
  val->kind = WASMTIME_COMPONENT_RESOURCE;
  val->of.resource = res;
}

uint8_t shim_val_kind(const wasmtime_component_val_t *val) { return val->kind; }

const char *shim_val_string_data(const wasmtime_component_val_t *val) {
  return (const char *)val->of.string.data;
}

size_t shim_val_string_size(const wasmtime_component_val_t *val) {
  return val->of.string.size;
}

bool shim_val_result_is_ok(const wasmtime_component_val_t *val) {
  return val->of.result.is_ok;
}

wasmtime_component_val_t *
shim_val_result_inner(wasmtime_component_val_t *val) {
  return val->of.result.val;
}

wasmtime_component_resource_any_t *
shim_val_resource(const wasmtime_component_val_t *val) {
  return val->of.resource;
}

wasmtime_component_resource_any_t *
shim_val_take_resource(wasmtime_component_val_t *val) {
  wasmtime_component_resource_any_t *r = val->of.resource;
  val->of.resource = NULL;
  // Reset kind so wasmtime_component_val_delete is a no-op for this slot.
  val->kind = WASMTIME_COMPONENT_BOOL;
  return r;
}

uint8_t shim_item_kind(const wasmtime_component_item_t *item) {
  return item->kind;
}

wasmtime_component_instance_type_t *
shim_item_instance(const wasmtime_component_item_t *item) {
  return item->of.component_instance;
}
