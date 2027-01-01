// Package cli parses command-line flags and runs fetch-debs.
package cli

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"goodkind.io/apt/internal/fetcher"
)

const (
	defaultAPIBase = "https://api.github.com"
	httpTimeout    = 2 * time.Minute
	exitUsageError = 2
	envGHAuth      = "GH_TOKEN"
	envGitHubAuth  = "GITHUB_TOKEN"
)

var errMissingRequiredFlags = errors.New("-repos and -out flags are required")

func githubToken() string {
	if token := os.Getenv(envGHAuth); token != "" {
		return token
	}

	return os.Getenv(envGitHubAuth)
}

// RunProcess parses command-line flags and fetches verified Debian packages.
//
// It reads repository names from -repos, downloads every .deb asset from
// each latest GitHub Release into -out, verifies SHA-256 digests, and
// returns a process exit code.
//
// Example:
//
//	Input:  ["fetch-debs", "-repos", "repositories.json", "-out", "debs"]
//	Output: 0 (with verified .deb packages written into debs/)
func RunProcess(args []string, stderr io.Writer) int {
	log := slog.New(slog.NewTextHandler(stderr, nil))
	flags := flag.NewFlagSet("fetch-debs", flag.ContinueOnError)
	flags.SetOutput(stderr)

	var reposPath string
	var outDir string
	var apiBase string

	flags.StringVar(&reposPath, "repos", "", "path to repositories.json listing owner/repo entries")
	flags.StringVar(&outDir, "out", "", "output directory for verified .deb files")
	flags.StringVar(&apiBase, "api-base", defaultAPIBase, "GitHub API base URL")

	flagArgs := []string{}
	if len(args) > 1 {
		flagArgs = args[1:]
	}

	if err := flags.Parse(flagArgs); err != nil {
		log.Error("fetch-debs: invalid arguments", "err", err)

		return exitUsageError
	}

	if reposPath == "" || outDir == "" {
		log.Error("fetch-debs: missing required flags", "err", errMissingRequiredFlags)

		return exitUsageError
	}

	debFetcher := &fetcher.Fetcher{
		APIBase:  apiBase,
		Token:    githubToken(),
		Client:   &http.Client{Timeout: httpTimeout},
		Logger:   log,
		Identity: nil,
	}

	count, err := debFetcher.FetchAll(context.Background(), reposPath, outDir)
	if err != nil {
		log.Error("fetch-debs: fetch failed", "err", err)

		return 1
	}

	log.Info("fetch-debs: completed", "packages", count)

	return 0
}
