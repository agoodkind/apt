# apt.goodkind.io

This repository builds and deploys the signed Debian APT repository served at `https://apt.goodkind.io`.

## How publishing works

The `Publish APT repository` workflow reads [repositories.json](repositories.json), downloads every `.deb` asset from each repository's latest GitHub Release, verifies every file's SHA-256 digest against the GitHub Release asset metadata, builds one combined repository (`Origin: goodkind`, `Label: goodkind`, `Suite: stable`, `Codename: stable`, `Components: main`, `Architectures: amd64 arm64`), and deploys the generated site to Cloudflare Pages project `goodkind-apt`.

Rebuilds run on four triggers:

- `repository_dispatch` with event type `release-published` from producer release workflows
- `push` to `main`
- Daily schedule at `11:00 UTC`
- Manual `workflow_dispatch`

## Required repository secrets

| Secret | Purpose |
| --- | --- |
| `APT_SIGNING_KEY` | Armored GPG private key that signs `Release`, `InRelease`, and `Release.gpg` |
| `CLOUDFLARE_API_TOKEN` | Cloudflare API token with Pages Edit permission for project `goodkind-apt` |

## Onboard a producer repository

1. Attach `.deb` assets for `amd64` and `arm64` to each GitHub Release in the producer repository.
2. Add repository variable `APT_DISPATCH_APP_ID` and repository secret `APT_DISPATCH_PRIVATE_KEY` for the `goodkind-apt-dispatcher` GitHub App (installed on `agoodkind/apt` with `Contents: Read and write`).
3. Mint a token with `actions/create-github-app-token@v3` scoped to `agoodkind/apt` (`permission-contents: write`) and send `POST /repos/agoodkind/apt/dispatches` with `event_type: "release-published"`.
4. Add `"agoodkind/<repo>"` to [repositories.json](repositories.json).

## Configure a Debian client

Install the repository public key at `/usr/share/keyrings/goodkind-archive-keyring.asc` and write `/etc/apt/sources.list.d/goodkind.sources`:

```text
Types: deb
URIs: https://apt.goodkind.io
Suites: stable
Components: main
Signed-By: /usr/share/keyrings/goodkind-archive-keyring.asc
```
