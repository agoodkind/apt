// Command fetch-debs downloads verified Debian packages from GitHub Releases.
package main

import (
	"log/slog"
	"os"

	"goodkind.io/apt/internal/cli"
)

func main() {
	slog.Debug("fetch-debs process boundary")
	exitCode := cli.RunProcess(os.Args, os.Stderr)
	os.Exit(exitCode)
}
