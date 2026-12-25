package main

import (
	"fmt"
	"os"

	"github.com/opengent7/opengent/server/internal/modelgateway/modelmeta/codec"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: modelmetagen <api.json.gz> <catalog.bin.gz>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "modelmetagen:", err)
		os.Exit(1)
	}
}

func run(inPath, outPath string) error {
	src, err := os.ReadFile(inPath) //nolint:gosec // build-time codegen CLI reads repo fixture path
	if err != nil {
		return err
	}
	compiled, err := codec.CompileJSONGzip(src)
	if err != nil {
		return err
	}
	return os.WriteFile(outPath, compiled, 0o644) //nolint:gosec // generated embedded catalog asset
}
