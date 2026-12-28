// Package fetcher downloads verified Debian packages from GitHub Releases.
package fetcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	sha256Prefix    = "sha256:"
	sha256HexLength = 64
	dirMode         = 0o750
	fileMode        = 0o644
	debSuffix       = ".deb"
)

var (
	errEmptyRepositories = errors.New("repositories list is empty")
	errInvalidRepoName   = errors.New("repository must use owner/repo format")
	errUnexpectedStatus  = errors.New("unexpected GitHub API HTTP status")
	errMissingTagName    = errors.New("latest release does not include tag_name")
	errMissingDebAssets  = errors.New("latest release does not attach any .deb assets")
	errInvalidDigest     = errors.New("release asset does not include a valid sha256 digest")
	errInvalidAssetName  = errors.New("release asset name contains path separators")
	errDuplicateFile     = errors.New("duplicate .deb filename across repositories")
	errDigestMismatch    = errors.New("downloaded file SHA-256 does not match release asset digest")
	errDuplicateIdentity = errors.New("duplicate Debian package identity across repositories")
)

// IdentityFunc returns a canonical Package|Version|Architecture string for a
// downloaded .deb file.
type IdentityFunc func(ctx context.Context, path string) (string, error)

// Fetcher downloads verified .deb assets from GitHub Releases into outDir.
type Fetcher struct {
	APIBase  string
	Token    string
	Client   *http.Client
	Logger   *slog.Logger
	Identity IdentityFunc
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Digest string `json:"digest"`
}

// FetchAll downloads and verifies every .deb asset from configured releases.
//
// It reads owner/repo entries from reposPath, fetches each repository's
// latest GitHub Release, verifies every .deb file's SHA-256 digest and
// Debian package identity, and moves verified packages into outDir.
//
// Example:
//
//	Input:  reposPath="repositories.json" containing ["agoodkind/send-email", "agoodkind/mwan"], outDir="debs"
//	Output: 2, nil (with verified .deb files moved into debs/)
func (f *Fetcher) FetchAll(ctx context.Context, reposPath string, outDir string) (int, error) {
	log := f.logger()

	repos, err := ReadRepositories(reposPath)
	if err != nil {
		log.ErrorContext(ctx, "read repositories failed", "path", reposPath, "err", err)

		return 0, err
	}

	if err := os.MkdirAll(outDir, dirMode); err != nil {
		log.ErrorContext(ctx, "create output directory failed", "dir", outDir, "err", err)

		return 0, fmt.Errorf("create output directory %s: %w", outDir, err)
	}

	stageDir, err := os.MkdirTemp(outDir, ".fetch-stage-*")
	if err != nil {
		log.ErrorContext(ctx, "create staging directory failed", "dir", outDir, "err", err)

		return 0, fmt.Errorf("create staging directory: %w", err)
	}

	defer func() {
		_ = os.RemoveAll(stageDir)
	}()

	seenFiles := map[string]string{}
	seenIdentities := map[string]string{}
	total := 0

	for _, repo := range repos {
		count, err := f.fetchRepo(ctx, repo, stageDir, outDir, seenFiles, seenIdentities)
		if err != nil {
			return total, err
		}

		total += count
	}

	return total, nil
}

// ReadRepositories reads and validates owner/repo entries from reposPath.
//
// It parses a JSON array of GitHub repository names and rejects empty lists
// or malformed repository slugs.
//
// Example:
//
//	Input:  ["agoodkind/send-email", "agoodkind/mwan"]
//	Output: []string{"agoodkind/send-email", "agoodkind/mwan"}, nil
func ReadRepositories(reposPath string) ([]string, error) {
	raw, err := os.ReadFile(reposPath)
	if err != nil {
		slog.Error("read repositories file failed", "path", reposPath, "err", err)

		return nil, fmt.Errorf("read repositories file %s: %w", reposPath, err)
	}

	var repos []string
	if err := json.Unmarshal(raw, &repos); err != nil {
		slog.Error("decode repositories file failed", "path", reposPath, "err", err)

		return nil, fmt.Errorf("decode repositories file %s: %w", reposPath, err)
	}

	if len(repos) == 0 {
		err = fmt.Errorf("%w: %s", errEmptyRepositories, reposPath)
		slog.Error("repositories file is empty", "path", reposPath, "err", err)

		return nil, err
	}

	for _, repo := range repos {
		owner, name, ok := strings.Cut(repo, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			err = fmt.Errorf("%w: %q", errInvalidRepoName, repo)
			slog.Error("invalid repository name", "repo", repo, "err", err)

			return nil, err
		}
	}

	return repos, nil
}

// UnmarshalSHA256Digest parses a GitHub release asset sha256 digest string.
//
// It strips the sha256: prefix, validates 64 hexadecimal characters, and
// returns the lowercase hexadecimal digest.
//
// Example:
//
//	Input:  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
//	Output: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", nil
func UnmarshalSHA256Digest(digest string) (string, error) {
	hexValue, ok := strings.CutPrefix(digest, sha256Prefix)
	if !ok || len(hexValue) != sha256HexLength {
		err := fmt.Errorf("%w: %q", errInvalidDigest, digest)
		slog.Error("invalid sha256 digest length or prefix", "digest", digest, "err", err)

		return "", err
	}

	if _, err := hex.DecodeString(hexValue); err != nil {
		err = fmt.Errorf("%w: %q", errInvalidDigest, digest)
		slog.Error("invalid sha256 digest hex", "digest", digest, "err", err)

		return "", err
	}

	return strings.ToLower(hexValue), nil
}

func (f *Fetcher) fetchRepo(
	ctx context.Context,
	repo string,
	stageDir string,
	outDir string,
	seenFiles map[string]string,
	seenIdentities map[string]string,
) (int, error) {
	log := f.logger()

	release, err := f.latestRelease(ctx, repo)
	if err != nil {
		return 0, err
	}

	debAssets := make([]githubAsset, 0, len(release.Assets))
	for _, asset := range release.Assets {
		if strings.HasSuffix(asset.Name, debSuffix) {
			debAssets = append(debAssets, asset)
		}
	}

	if len(debAssets) == 0 {
		err = fmt.Errorf("%w: %s (%s)", errMissingDebAssets, repo, release.TagName)
		log.ErrorContext(
			ctx,
			"release missing .deb assets",
			"repo",
			repo,
			"tag",
			release.TagName,
			"err",
			err,
		)

		return 0, err
	}

	for _, asset := range debAssets {
		if err := f.fetchAsset(
			ctx,
			repo,
			release.TagName,
			asset,
			stageDir,
			outDir,
			seenFiles,
			seenIdentities,
		); err != nil {
			return 0, err
		}
	}

	log.InfoContext(
		ctx,
		"fetched release packages",
		"repo",
		repo,
		"tag",
		release.TagName,
		"count",
		len(debAssets),
	)

	return len(debAssets), nil
}

func (f *Fetcher) latestRelease(ctx context.Context, repo string) (githubRelease, error) {
	log := f.logger()
	endpoint := strings.TrimRight(f.APIBase, "/") + "/repos/" + repo + "/releases/latest"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		log.ErrorContext(ctx, "create release request failed", "repo", repo, "err", err)

		return githubRelease{}, fmt.Errorf("create release request for %s: %w", repo, err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	if f.Token != "" {
		req.Header.Set("Authorization", "Bearer "+f.Token)
	}

	resp, err := f.httpClient().Do(req)
	if err != nil {
		log.ErrorContext(ctx, "request latest release failed", "repo", repo, "err", err)

		return githubRelease{}, fmt.Errorf("request latest release for %s: %w", repo, err)
	}

	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("%w: GET %s returned %d", errUnexpectedStatus, endpoint, resp.StatusCode)
		log.ErrorContext(
			ctx,
			"unexpected release status",
			"repo",
			repo,
			"status",
			resp.StatusCode,
			"err",
			err,
		)

		return githubRelease{}, err
	}

	var release githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		log.ErrorContext(ctx, "decode latest release failed", "repo", repo, "err", err)

		return githubRelease{}, fmt.Errorf("decode latest release for %s: %w", repo, err)
	}

	if release.TagName == "" {
		err = fmt.Errorf("%w: %s", errMissingTagName, repo)
		log.ErrorContext(ctx, "release missing tag_name", "repo", repo, "err", err)

		return githubRelease{}, err
	}

	return release, nil
}

func (f *Fetcher) fetchAsset(
	ctx context.Context,
	repo string,
	tag string,
	asset githubAsset,
	stageDir string,
	outDir string,
	seenFiles map[string]string,
	seenIdentities map[string]string,
) error {
	log := f.logger()

	expectedSHA256, err := f.validateAssetMetadata(ctx, repo, asset, seenFiles)
	if err != nil {
		return err
	}

	stagedPath := filepath.Join(stageDir, asset.Name)
	actualSHA256, err := f.downloadAsset(ctx, asset.URL, stagedPath)
	if err != nil {
		log.ErrorContext(
			ctx,
			"download asset failed",
			"repo",
			repo,
			"asset",
			asset.Name,
			"err",
			err,
		)

		return fmt.Errorf("download %s from %s (%s): %w", asset.Name, repo, tag, err)
	}

	if actualSHA256 != expectedSHA256 {
		err = fmt.Errorf(
			"%w: %s from %s expected %s got %s",
			errDigestMismatch,
			asset.Name,
			repo,
			expectedSHA256,
			actualSHA256,
		)
		log.ErrorContext(
			ctx,
			"asset digest mismatch",
			"repo",
			repo,
			"asset",
			asset.Name,
			"err",
			err,
		)

		return err
	}

	if err := f.recordIdentity(ctx, repo, tag, asset.Name, stagedPath, seenIdentities); err != nil {
		return err
	}

	return f.promoteStagedAsset(ctx, repo, asset.Name, stagedPath, outDir, seenFiles)
}

func (f *Fetcher) validateAssetMetadata(
	ctx context.Context,
	repo string,
	asset githubAsset,
	seenFiles map[string]string,
) (string, error) {
	log := f.logger()

	expectedSHA256, err := UnmarshalSHA256Digest(asset.Digest)
	if err != nil {
		log.ErrorContext(ctx, "invalid asset digest", "repo", repo, "asset", asset.Name, "err", err)

		return "", err
	}

	hasSlash := strings.Contains(asset.Name, "/") || strings.Contains(asset.Name, "\\")
	if filepath.Base(asset.Name) != asset.Name || hasSlash {
		err = fmt.Errorf("%w: %q from %s", errInvalidAssetName, asset.Name, repo)
		log.ErrorContext(ctx, "invalid asset name", "repo", repo, "asset", asset.Name, "err", err)

		return "", err
	}

	if firstRepo, exists := seenFiles[asset.Name]; exists {
		err = fmt.Errorf("%w: %s (from %s and %s)", errDuplicateFile, asset.Name, firstRepo, repo)
		log.ErrorContext(
			ctx,
			"duplicate asset filename",
			"repo",
			repo,
			"asset",
			asset.Name,
			"err",
			err,
		)

		return "", err
	}

	return expectedSHA256, nil
}

func (f *Fetcher) recordIdentity(
	ctx context.Context,
	repo string,
	tag string,
	assetName string,
	stagedPath string,
	seenIdentities map[string]string,
) error {
	log := f.logger()

	identity, err := f.debIdentity(ctx, stagedPath)
	if err != nil {
		log.ErrorContext(
			ctx,
			"inspect package identity failed",
			"repo",
			repo,
			"asset",
			assetName,
			"err",
			err,
		)

		return fmt.Errorf("inspect %s from %s (%s): %w", assetName, repo, tag, err)
	}

	if identity == "" {
		return nil
	}

	if firstSource, exists := seenIdentities[identity]; exists {
		err = fmt.Errorf(
			"%w: %s (from %s and %s)",
			errDuplicateIdentity,
			identity,
			firstSource,
			repo,
		)
		log.ErrorContext(
			ctx,
			"duplicate package identity",
			"repo",
			repo,
			"identity",
			identity,
			"err",
			err,
		)

		return err
	}

	seenIdentities[identity] = repo + ":" + assetName

	return nil
}

func (f *Fetcher) promoteStagedAsset(
	ctx context.Context,
	repo string,
	assetName string,
	stagedPath string,
	outDir string,
	seenFiles map[string]string,
) error {
	log := f.logger()
	targetPath := filepath.Join(outDir, assetName)

	if err := os.Chmod(stagedPath, fileMode); err != nil {
		log.ErrorContext(ctx, "chmod staged package failed", "path", stagedPath, "err", err)

		return fmt.Errorf("chmod %s: %w", stagedPath, err)
	}

	if err := os.Rename(stagedPath, targetPath); err != nil {
		log.ErrorContext(ctx, "move staged package failed", "path", targetPath, "err", err)

		return fmt.Errorf("move %s to %s: %w", stagedPath, targetPath, err)
	}

	seenFiles[assetName] = repo

	return nil
}

func (f *Fetcher) downloadAsset(
	ctx context.Context,
	assetURL string,
	destPath string,
) (string, error) {
	log := f.logger()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		log.ErrorContext(ctx, "create download request failed", "url", assetURL, "err", err)

		return "", fmt.Errorf("create download request: %w", err)
	}

	req.Header.Set("Accept", "application/octet-stream")
	if f.Token != "" {
		req.Header.Set("Authorization", "Bearer "+f.Token)
	}

	resp, err := f.httpClient().Do(req)
	if err != nil {
		log.ErrorContext(ctx, "execute download request failed", "url", assetURL, "err", err)

		return "", fmt.Errorf("execute download request: %w", err)
	}

	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("%w: GET %s returned %d", errUnexpectedStatus, assetURL, resp.StatusCode)
		log.ErrorContext(
			ctx,
			"unexpected download status",
			"url",
			assetURL,
			"status",
			resp.StatusCode,
			"err",
			err,
		)

		return "", err
	}

	file, err := os.Create(destPath)
	if err != nil {
		log.ErrorContext(ctx, "create staging file failed", "path", destPath, "err", err)

		return "", fmt.Errorf("create staging file %s: %w", destPath, err)
	}

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(file, hasher), resp.Body); err != nil {
		_ = file.Close()
		log.ErrorContext(ctx, "write staging file failed", "path", destPath, "err", err)

		return "", fmt.Errorf("write staging file %s: %w", destPath, err)
	}

	if err := file.Close(); err != nil {
		log.ErrorContext(ctx, "close staging file failed", "path", destPath, "err", err)

		return "", fmt.Errorf("close staging file %s: %w", destPath, err)
	}

	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func findDpkgDeb() (string, bool) {
	path, err := exec.LookPath("dpkg-deb")
	if err != nil {
		return "", false
	}

	return path, true
}

func (f *Fetcher) debIdentity(ctx context.Context, path string) (string, error) {
	if f.Identity != nil {
		return f.Identity(ctx, path)
	}

	log := f.logger()

	dpkgDeb, ok := findDpkgDeb()
	if !ok {
		return "", nil
	}

	fieldNames := []string{"Package", "Version", "Architecture"}
	fields := make([]string, 0, len(fieldNames))

	for _, field := range fieldNames {
		out, err := exec.CommandContext(ctx, dpkgDeb, "--field", path, field).Output()
		if err != nil {
			log.ErrorContext(
				ctx,
				"dpkg-deb field inspection failed",
				"field",
				field,
				"path",
				path,
				"err",
				err,
			)

			return "", fmt.Errorf("dpkg-deb --field %s: %w", field, err)
		}

		fields = append(fields, strings.TrimSpace(string(out)))
	}

	return strings.Join(fields, "|"), nil
}

func (f *Fetcher) httpClient() *http.Client {
	if f.Client != nil {
		return f.Client
	}

	return http.DefaultClient
}

func (f *Fetcher) logger() *slog.Logger {
	if f.Logger != nil {
		return f.Logger
	}

	return slog.New(slog.DiscardHandler)
}
