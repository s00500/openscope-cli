// Command openscope controls an FNIRSI 2C53T running OpenScope firmware.
package main

import (
	"os"

	"github.com/s00500/openscope-cli/cmd"
)

func main() {
	os.Exit(cmd.Execute())
}
