// Command hola is the hola.cloud CLI: projects as code, made for humans and
// AI agents (deterministic, idempotent, --json everywhere).
package main

import (
	"os"

	"github.com/holacloud/hola/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
