// Command hobkeep is the single entry point for the Hobkeep local AI stack.
package main

import (
	"os"

	"github.com/hobkeep/hobkeep/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
