// Tengo runtime + `wasi` builtin module.
//
// The host stays component-agnostic: it only knows how to load a component
// and call functions whose args/results are strings or resource handles.
// The mapping from raw `(iface, func, args)` calls to a nice domain API
// (e.g. `tables.from_json(spec)`) lives next to the Rust component as a
// Tengo source module — see component/tengo/tables.tengo.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/d5/tengo/v2"
	"github.com/d5/tengo/v2/stdlib"
)

// runTengo loads `scriptPath` as the entrypoint, registers all sibling
// `.tengo` files in the same directory as importable source modules (so a
// component release can ship multiple `.tengo` modules together), and runs
// the script. The component path is exposed to the script via a global
// variable named `component_path` so the script doesn't need to hardcode it.
func runTengo(scriptPath, componentPath string) error {
	src, err := os.ReadFile(scriptPath)
	if err != nil {
		return fmt.Errorf("read script: %w", err)
	}

	modules := tengo.NewModuleMap()
	modules.AddMap(stdlib.GetModuleMap("fmt", "json", "text", "enum"))
	modules.AddBuiltinModule("wasi", wasiBuiltinAttrs())

	scriptDir := filepath.Dir(scriptPath)
	entries, err := os.ReadDir(scriptDir)
	if err != nil {
		return fmt.Errorf("scan script dir: %w", err)
	}
	absEntry, err := filepath.Abs(scriptPath)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tengo") {
			continue
		}
		full, err := filepath.Abs(filepath.Join(scriptDir, e.Name()))
		if err != nil {
			return err
		}
		if full == absEntry {
			continue // skip the entrypoint itself
		}
		modSrc, err := os.ReadFile(full)
		if err != nil {
			return fmt.Errorf("read module %s: %w", e.Name(), err)
		}
		modules.AddSourceModule(strings.TrimSuffix(e.Name(), ".tengo"), modSrc)
	}

	script := tengo.NewScript(src)
	script.SetImports(modules)
	if err := script.Add("component_path", componentPath); err != nil {
		return fmt.Errorf("set component_path: %w", err)
	}

	_, err = script.Run()
	return err
}

// wasiBuiltinAttrs builds the `wasi` module's attribute map.
//
//	wasi.load(path: string) -> wasi-component | error
func wasiBuiltinAttrs() map[string]tengo.Object {
	return map[string]tengo.Object{
		"load": &tengo.UserFunction{
			Name:  "load",
			Value: tengoLoadComponent,
		},
	}
}

func tengoLoadComponent(args ...tengo.Object) (tengo.Object, error) {
	if len(args) != 1 {
		return nil, tengo.ErrWrongNumArguments
	}
	pathObj, ok := args[0].(*tengo.String)
	if !ok {
		return nil, tengo.ErrInvalidArgumentType{
			Name:     "path",
			Expected: "string",
			Found:    args[0].TypeName(),
		}
	}
	c, err := LoadComponent(pathObj.Value)
	if err != nil {
		return tengoErr(err), nil
	}
	return &tengoComponent{c: c}, nil
}

// tengoComponent wraps *Component as a Tengo Object.
//
// Exposed methods:
//
//	component.call(iface: string, name: string, args...) -> result | error
//	component.close()
type tengoComponent struct {
	tengo.ObjectImpl
	c       *Component
	exports *tengo.Map // lazily built from c.Schema()
}

// buildExportsMap turns a ComponentSchema into a nested Tengo map:
//
//	{ "<iface>": { "<resource>": { "<method>": <callable> } } }
//
// Each leaf callable forwards its (string | wasi-resource) args through
// Component.Call(iface, <full export name>, args).
//
// When a callable returns a resource, the result is wrapped as a
// tengoResource bound to the parent resource type's instance methods,
// so scripts can write:
//
//	frame := api.frame.from_json(spec)   // static -> wrapped resource
//	cols  := frame.find_columns(query)   // method on the wrapped resource
//
// The Go host stays component-agnostic; the structure mirrors whatever
// WIT the loaded component declares.
func buildExportsMap(c *Component) *tengo.Map {
	schema := c.Schema()
	root := &tengo.Map{Value: map[string]tengo.Object{}}

	for ifaceName, iface := range schema.Interfaces {
		ifaceMap := &tengo.Map{Value: map[string]tengo.Object{}}

		for resName, res := range iface.Resources {
			// Split funcs by canonical-ABI prefix. Methods take the resource
			// as an implicit first arg when called on a wrapped resource;
			// statics + constructors don't.
			instanceMethods := map[string]string{}
			statics := map[string]string{}
			for friendly, exportName := range res.Funcs {
				if strings.HasPrefix(exportName, "[method]") {
					instanceMethods[friendly] = exportName
				} else {
					statics[friendly] = exportName
				}
			}

			resMap := &tengo.Map{Value: map[string]tengo.Object{}}
			// Statics on api.X — when the result is a resource, wrap it with
			// instance methods (constructor convention).
			for friendly, exportName := range statics {
				resMap.Value[friendly] = makeCallable(c, ifaceName, exportName, instanceMethods)
			}
			// Instance methods on api.X — explicit-receiver style stays
			// available for chaining via api: `api.frame.find_columns(frame, q)`.
			// Returned resources also get wrapped with the same resource's
			// methods (assumes instance methods on X return X-typed resources;
			// common pattern, refined later via runtime resource-type query).
			for friendly, exportName := range instanceMethods {
				resMap.Value[friendly] = makeCallable(c, ifaceName, exportName, instanceMethods)
			}
			ifaceMap.Value[resName] = resMap
		}
		for friendly, exportName := range iface.Funcs {
			ifaceMap.Value[friendly] = makeCallable(c, ifaceName, exportName, nil)
		}

		root.Value[ifaceName] = ifaceMap
	}
	for friendly, exportName := range schema.Funcs {
		root.Value[friendly] = makeCallable(c, "", exportName, nil)
	}

	return root
}

// makeCallable builds the Tengo UserFunction for a single export.
// `wrapMethods`, if non-nil, supplies the instance-method map to attach
// to a returned resource — the wrapped resource's IndexGet then exposes
// each method with the receiver pre-bound.
func makeCallable(c *Component, iface, exportName string, wrapMethods map[string]string) tengo.Object {
	return &tengo.UserFunction{
		Name: exportName,
		Value: func(args ...tengo.Object) (tengo.Object, error) {
			callArgs := make([]Value, 0, len(args))
			for i, a := range args {
				v, err := tengoToValue(a)
				if err != nil {
					return nil, fmt.Errorf("%s arg %d: %w", exportName, i, err)
				}
				callArgs = append(callArgs, v)
			}
			result, err := c.Call(iface, exportName, callArgs)
			if err != nil {
				return tengoErr(err), nil
			}
			if result.IsResource() && wrapMethods != nil {
				return &tengoResource{
					r:         result.Resource(),
					component: c,
					iface:     iface,
					methods:   wrapMethods,
				}, nil
			}
			return valueToTengo(result), nil
		},
	}
}

func (t *tengoComponent) TypeName() string { return "wasi-component" }
func (t *tengoComponent) String() string   { return "<wasi-component>" }

func (t *tengoComponent) IndexGet(index tengo.Object) (tengo.Object, error) {
	name, ok := index.(*tengo.String)
	if !ok {
		return nil, tengo.ErrInvalidIndexType
	}
	switch name.Value {
	case "exports":
		if t.exports == nil {
			t.exports = buildExportsMap(t.c)
		}
		return t.exports, nil
	case "call":
		// Escape hatch for scripts that want to bypass the schema.
		return &tengo.UserFunction{Name: "call", Value: t.callBuiltin}, nil
	case "close":
		return &tengo.UserFunction{Name: "close", Value: t.closeBuiltin}, nil
	}
	return tengo.UndefinedValue, nil
}

func (t *tengoComponent) callBuiltin(args ...tengo.Object) (tengo.Object, error) {
	if len(args) < 2 {
		return nil, tengo.ErrWrongNumArguments
	}
	iface, ok := args[0].(*tengo.String)
	if !ok {
		return nil, tengo.ErrInvalidArgumentType{
			Name: "iface", Expected: "string", Found: args[0].TypeName(),
		}
	}
	name, ok := args[1].(*tengo.String)
	if !ok {
		return nil, tengo.ErrInvalidArgumentType{
			Name: "name", Expected: "string", Found: args[1].TypeName(),
		}
	}

	callArgs := make([]Value, 0, len(args)-2)
	for i, a := range args[2:] {
		v, err := tengoToValue(a)
		if err != nil {
			return nil, fmt.Errorf("arg %d: %w", i, err)
		}
		callArgs = append(callArgs, v)
	}

	result, err := t.c.Call(iface.Value, name.Value, callArgs)
	if err != nil {
		return tengoErr(err), nil
	}
	return valueToTengo(result), nil
}

func (t *tengoComponent) closeBuiltin(_ ...tengo.Object) (tengo.Object, error) {
	t.c.Close()
	return tengo.UndefinedValue, nil
}

// tengoResource wraps a *Resource as a Tengo value that can also be
// indexed by method name. When `methods` is non-nil, indexing returns a
// pre-bound callable that dispatches to Component.Call with the resource
// pre-pended as the first arg — letting scripts write
// `frame.find_columns(query)` instead of
// `api.frame.find_columns(frame, query)`.
type tengoResource struct {
	tengo.ObjectImpl
	r         *Resource
	component *Component        // nil for resources without method binding
	iface     string            // interface name the methods live in
	methods   map[string]string // friendly name -> full export name; nil = opaque
}

func (t *tengoResource) TypeName() string { return "wasi-resource" }
func (t *tengoResource) String() string   { return "<wasi-resource>" }

func (t *tengoResource) IndexGet(index tengo.Object) (tengo.Object, error) {
	name, ok := index.(*tengo.String)
	if !ok {
		return nil, tengo.ErrInvalidIndexType
	}
	if t.methods == nil {
		return tengo.UndefinedValue, nil
	}
	exportName, found := t.methods[name.Value]
	if !found {
		return tengo.UndefinedValue, nil
	}
	component := t.component
	iface := t.iface
	methodMap := t.methods
	receiver := t.r
	return &tengo.UserFunction{
		Name: exportName,
		Value: func(args ...tengo.Object) (tengo.Object, error) {
			callArgs := make([]Value, 0, len(args)+1)
			callArgs = append(callArgs, ResourceValue(receiver))
			for i, a := range args {
				v, err := tengoToValue(a)
				if err != nil {
					return nil, fmt.Errorf("%s arg %d: %w", exportName, i+1, err)
				}
				callArgs = append(callArgs, v)
			}
			result, err := component.Call(iface, exportName, callArgs)
			if err != nil {
				return tengoErr(err), nil
			}
			if result.IsResource() {
				return &tengoResource{
					r:         result.Resource(),
					component: component,
					iface:     iface,
					methods:   methodMap,
				}, nil
			}
			return valueToTengo(result), nil
		},
	}, nil
}

func tengoToValue(o tengo.Object) (Value, error) {
	switch v := o.(type) {
	case *tengo.String:
		return StringValue(v.Value), nil
	case *tengoResource:
		return ResourceValue(v.r), nil
	default:
		return Value{}, fmt.Errorf("unsupported tengo type %s (need string or wasi-resource)", o.TypeName())
	}
}

func valueToTengo(v Value) tengo.Object {
	switch {
	case v.IsString():
		return &tengo.String{Value: v.String()}
	case v.IsResource():
		return &tengoResource{r: v.Resource()}
	default:
		return tengo.UndefinedValue
	}
}

func tengoErr(err error) tengo.Object {
	return &tengo.Error{Value: &tengo.String{Value: err.Error()}}
}
