package fetcher_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goodkind.io/apt/internal/fetcher"
)

type fakeAsset struct {
	name    string
	content []byte
	digest  string
}

type fakeRelease struct {
	tag    string
	assets []fakeAsset
}

func sha256Digest(data []byte) string {
	sum := sha256.Sum256(data)

	return "sha256:" + hex.EncodeToString(sum[:])
}

func newFakeGitHub(t *testing.T, releases map[string]fakeRelease) *httptest.Server {
	t.Helper()

	var server *httptest.Server
	server = httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/download/") {
				key := strings.TrimPrefix(r.URL.Path, "/download/")
				parts := strings.SplitN(key, "/", 3)
				if len(parts) != 3 {
					http.NotFound(w, r)

					return
				}

				repo := parts[0] + "/" + parts[1]
				assetName := parts[2]
				rel, ok := releases[repo]
				if !ok {
					http.NotFound(w, r)

					return
				}

				for _, asset := range rel.assets {
					if asset.name == assetName {
						_, _ = w.Write(asset.content)

						return
					}
				}

				http.NotFound(w, r)

				return
			}

			if strings.HasPrefix(r.URL.Path, "/repos/") &&
				strings.HasSuffix(r.URL.Path, "/releases/latest") {
				repo := strings.TrimSuffix(
					strings.TrimPrefix(r.URL.Path, "/repos/"),
					"/releases/latest",
				)
				rel, ok := releases[repo]
				if !ok {
					http.NotFound(w, r)

					return
				}

				type payloadAsset struct {
					Name   string `json:"name"`
					URL    string `json:"url"`
					Digest string `json:"digest"`
				}

				type payloadRelease struct {
					TagName string         `json:"tag_name"`
					Assets  []payloadAsset `json:"assets"`
				}

				assets := make([]payloadAsset, 0, len(rel.assets))
				for _, asset := range rel.assets {
					assets = append(
						assets,
						payloadAsset{
							Name:   asset.name,
							URL:    server.URL + "/download/" + repo + "/" + asset.name,
							Digest: asset.digest,
						},
					)
				}

				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(payloadRelease{
					TagName: rel.tag,
					Assets:  assets,
				})

				return
			}

			http.NotFound(w, r)
		}),
	)
	t.Cleanup(server.Close)

	return server
}

func writeReposFile(t *testing.T, repos []string) string {
	t.Helper()

	data, err := json.Marshal(repos)
	if err != nil {
		t.Fatalf("marshal repos: %v", err)
	}

	path := filepath.Join(t.TempDir(), "repositories.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write repos file: %v", err)
	}

	return path
}

func TestFetchAllDownloadsVerifiedDebs(t *testing.T) {
	t.Parallel()

	sendEmailDeb := []byte("send-email-deb-bytes")
	mwanCliDeb := []byte("mwan-cli-deb-bytes")
	server := newFakeGitHub(
		t,
		map[string]fakeRelease{
			"agoodkind/send-email": {
				tag: "20261227-1-abc",
				assets: []fakeAsset{
					{
						name:    "send-email_linux_amd64.tar.gz",
						content: []byte("tar"),
						digest:  sha256Digest([]byte("tar")),
					},
					{
						name:    "send-email_20261227_amd64.deb",
						content: sendEmailDeb,
						digest:  sha256Digest(sendEmailDeb),
					},
				},
			},
			"agoodkind/mwan": {
				tag: "20261227-2-def",
				assets: []fakeAsset{
					{
						name:    "mwan-cli_20261227_arm64.deb",
						content: mwanCliDeb,
						digest:  sha256Digest(mwanCliDeb),
					},
				},
			},
		},
	)

	reposPath := writeReposFile(t, []string{"agoodkind/send-email", "agoodkind/mwan"})
	outDir := t.TempDir()

	debFetcher := &fetcher.Fetcher{
		APIBase: server.URL,
		Client:  server.Client(),
		Identity: func(_ context.Context, path string) (string, error) {
			return filepath.Base(path), nil
		},
	}

	count, err := debFetcher.FetchAll(context.Background(), reposPath, outDir)
	if err != nil {
		t.Fatalf("FetchAll returned error: %v", err)
	}

	if count != 2 {
		t.Fatalf("FetchAll count = %d, want 2", count)
	}

	got, err := os.ReadFile(filepath.Join(outDir, "send-email_20261227_amd64.deb"))
	if err != nil {
		t.Fatalf("read downloaded send-email deb: %v", err)
	}

	if string(got) != string(sendEmailDeb) {
		t.Fatalf("send-email deb content = %q, want %q", got, sendEmailDeb)
	}
}

func TestFetchAllRejectsDigestMismatch(t *testing.T) {
	t.Parallel()

	server := newFakeGitHub(
		t,
		map[string]fakeRelease{
			"agoodkind/send-email": {
				tag: "20261227-1-abc",
				assets: []fakeAsset{
					{
						name:    "send-email_amd64.deb",
						content: []byte("corrupted"),
						digest:  sha256Digest([]byte("expected")),
					},
				},
			},
		},
	)

	reposPath := writeReposFile(t, []string{"agoodkind/send-email"})
	outDir := t.TempDir()

	debFetcher := &fetcher.Fetcher{
		APIBase: server.URL,
		Client:  server.Client(),
		Identity: func(_ context.Context, path string) (string, error) {
			return filepath.Base(path), nil
		},
	}

	if _, err := debFetcher.FetchAll(context.Background(), reposPath, outDir); err == nil {
		t.Fatal("FetchAll succeeded despite SHA-256 mismatch")
	}

	if _, err := os.Stat(filepath.Join(outDir, "send-email_amd64.deb")); !os.IsNotExist(err) {
		t.Fatalf("expected corrupted file to stay absent from output dir, stat err = %v", err)
	}
}

func TestFetchAllRejectsMissingDebs(t *testing.T) {
	t.Parallel()

	server := newFakeGitHub(
		t,
		map[string]fakeRelease{
			"agoodkind/send-email": {
				tag: "20261227-1-abc",
				assets: []fakeAsset{
					{
						name:    "send-email_linux_amd64.tar.gz",
						content: []byte("tar"),
						digest:  sha256Digest([]byte("tar")),
					},
				},
			},
		},
	)

	reposPath := writeReposFile(t, []string{"agoodkind/send-email"})
	debFetcher := &fetcher.Fetcher{APIBase: server.URL, Client: server.Client()}

	if _, err := debFetcher.FetchAll(context.Background(), reposPath, t.TempDir()); err == nil {
		t.Fatal("FetchAll succeeded when release lacked .deb assets")
	}
}

func TestFetchAllRejectsDuplicatePackageIdentity(t *testing.T) {
	t.Parallel()

	contentA := []byte("pkg-a")
	contentB := []byte("pkg-b")
	server := newFakeGitHub(
		t,
		map[string]fakeRelease{
			"agoodkind/repo-a": {
				tag: "v1",
				assets: []fakeAsset{
					{
						name:    "pkg-a_1.0_amd64.deb",
						content: contentA,
						digest:  sha256Digest(contentA),
					},
				},
			},
			"agoodkind/repo-b": {
				tag: "v1",
				assets: []fakeAsset{
					{
						name:    "pkg-b_1.0_amd64.deb",
						content: contentB,
						digest:  sha256Digest(contentB),
					},
				},
			},
		},
	)

	reposPath := writeReposFile(t, []string{"agoodkind/repo-a", "agoodkind/repo-b"})
	debFetcher := &fetcher.Fetcher{
		APIBase: server.URL,
		Client:  server.Client(),
		Identity: func(_ context.Context, _ string) (string, error) {
			return "same-pkg|1.0|amd64", nil
		},
	}

	if _, err := debFetcher.FetchAll(context.Background(), reposPath, t.TempDir()); err == nil {
		t.Fatal("FetchAll succeeded despite duplicate Debian package identity")
	}
}
