// Direct Go-driven demo: hardcodes the table API names and walks through
// the same scenario as before — build a table, look up some columns, trigger
// a guest panic, observe the post-trap "instance poisoned" behaviour.
//
// Drives everything through Component.Call so the cgo/wasmtime details stay
// in wasmtime.go.

package main

import (
	"fmt"
	"os"
)

const (
	tableInterfaceName = "demo:tables/api"
	fromJSONName       = "[static]table.from-json"
	findColumnName     = "[method]table.find-column"
	alwaysPanicName    = "[static]table.always-panic"
)

func runDirect(componentPath string) {
	c, err := LoadComponent(componentPath)
	if err != nil {
		fatalf("%v", err)
	}
	defer c.Close()

	// 1. Build a table.
	spec := `{"columns":[` +
		`{"name":"sample_id","type":"i32"},` +
		`{"name":"barcode","type":"string"},` +
		`{"name":"counts","type":"f64"}` +
		`]}`
	fmt.Printf(">> from-json(%s)\n", spec)
	tableVal, err := c.Call(tableInterfaceName, fromJSONName, []Value{StringValue(spec)})
	if err != nil {
		fatalf("from-json: %v", err)
	}
	if !tableVal.IsResource() {
		fatalf("from-json: expected resource result")
	}
	table := tableVal.Resource()
	fmt.Println("   -> table resource handle acquired")
	defer func() {
		if err := table.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "drop: %v\n", err)
		}
	}()

	// 2. Look up some columns.
	for _, sel := range []string{
		`{"name":"sample_id"}`,
		`{"name":"counts"}`,
		`{"name":"missing"}`,
	} {
		fmt.Printf(">> find-column(%s)\n", sel)
		v, err := c.Call(tableInterfaceName, findColumnName,
			[]Value{ResourceValue(table), StringValue(sel)})
		switch {
		case err != nil:
			fmt.Printf("   err: %v\n", err)
		case v.IsString():
			fmt.Printf("   ok:  %s\n", v.String())
		default:
			fmt.Printf("   unexpected result kind\n")
		}
	}

	// 3. Trigger a guest panic and observe it as a host-side call error.
	msg := "everything is on fire"
	fmt.Printf(">> always-panic(%q)\n", msg)
	if _, err := c.Call(tableInterfaceName, alwaysPanicName, []Value{StringValue(msg)}); err != nil {
		fmt.Printf("   trap: %v\n", err)
	} else {
		fmt.Println("   wat — call returned normally?")
	}

	// 4. Try to use the same table after the trap — the instance is poisoned.
	postSel := `{"name":"sample_id"}`
	fmt.Printf(">> find-column(%s)  [post-trap]\n", postSel)
	v, err := c.Call(tableInterfaceName, findColumnName,
		[]Value{ResourceValue(table), StringValue(postSel)})
	switch {
	case err != nil:
		fmt.Printf("   call error: %v\n", err)
	case v.IsString():
		fmt.Printf("   ok:  %s\n", v.String())
	default:
		fmt.Printf("   unexpected result\n")
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", args...)
	os.Exit(1)
}
