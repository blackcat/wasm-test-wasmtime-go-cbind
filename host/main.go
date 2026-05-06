// CLI entrypoint. Two modes:
//
//	host <component.wasm>                    # direct Go-driven demo
//	host -script <file.tengo> <component.wasm>  # run a Tengo script
//	                                             # against the component
//
// In Tengo mode, the host exposes a generic `wasi` builtin module
// (load + call). The host stays component-agnostic; per-component bindings
// (e.g. `tables.tengo`) live with the component's release.

package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	scriptPath := flag.String("script", "", "Tengo script to run (Tengo mode)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage:\n")
		fmt.Fprintf(os.Stderr, "  %s <component.wasm>                       # direct demo\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -script <file.tengo> <component.wasm>  # Tengo mode\n", os.Args[0])
	}
	flag.Parse()

	args := flag.Args()
	if len(args) < 1 {
		flag.Usage()
		os.Exit(2)
	}
	componentPath := args[0]

	if *scriptPath != "" {
		if err := runTengo(*scriptPath, componentPath); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}

	runDirect(componentPath)
}
