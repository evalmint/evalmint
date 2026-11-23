// Command evalmint turns production AI agent traces into a regression suite and gates
// CI on it. See README.md.
package main

import (
	"os"

	"github.com/smartywak/evalmint/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
