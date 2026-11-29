// Command bubblepprof is the external analyser for bubblepprof capture
// bundles: it fetches a bundle from a target process serving
// GET /debug/memusage/bundle (or reads a saved bundle file) and runs the
// same label-selected heap reachability analysis as the in-process
// POST /debug/memusage endpoint, out of process.
package main

import (
	"os"
	"runtime/debug"

	"github.com/NuperSu/bubblepprof/internal/cli"
)

// The portable release build sets version through the linker.
var version string

func main() {
	if version != "" {
		cli.Version = version
	} else if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		cli.Version = info.Main.Version
	}
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
