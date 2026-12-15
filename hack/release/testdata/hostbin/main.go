// Command hostbin stands in for Agent Kourier in hack/release/test.sh: like `agent-kourier --version`, it prints the
// version the linker set, so the tests of binaries.sh build this in seconds rather than the broker four times.
package main

import (
	"flag"
	"fmt"
)

// version is set at build time: -ldflags "-X main.version=<value>".
var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
	}
}
