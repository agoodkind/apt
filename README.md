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
| `APT_MLDSA_SIGNING_KEY` | Armored RFC 9980 `ML-DSA-87+Ed448` private key that signs `InRelease` and `Release.gpg` with `sequoia-sq` |
| `APT_SIGNING_KEY` | Armored GPG private key used by `apt-repo-action` while generating the repository tree before ML-DSA re-signing |
| `CLOUDFLARE_API_TOKEN` | Cloudflare API token with Pages Edit permission for project `goodkind-apt` |

## Onboard a producer repository

1. Attach `.deb` assets for `amd64` and `arm64` to each GitHub Release in the producer repository.
2. Add repository variable `APT_DISPATCH_APP_ID` and repository secret `APT_DISPATCH_PRIVATE_KEY` for the `goodkind-apt-dispatcher` GitHub App (installed on `agoodkind/apt` with `Contents: Read and write`).
3. Mint a token with `actions/create-github-app-token@v3` scoped to `agoodkind/apt` (`permission-contents: write`) and send `POST /repos/agoodkind/apt/dispatches` with `event_type: "release-published"`.
4. Add `"agoodkind/<repo>"` to [repositories.json](repositories.json).

## Configure a Debian client

Debian 13 (Trixie) ships `sqv` 1.3.0 without RFC 9980 post-quantum OpenPGP support, and Debian APT 3.0 executes `/usr/bin/sqv` directly without an `apt.conf` binary override. Once `apt.goodkind.io` signs repository metadata exclusively with an ML-DSA key, stock Debian 13 machines cannot verify `goodkind.sources` until they upgrade `sqv` to `1.6.0-1+goodkind1` (compiled with `crypto-openssl` against Debian 13 OpenSSL 3.5).

### Upgrade an existing Debian 13 host or guest

Existing machines that already trust a classical `apt.goodkind.io` signing key upgrade `sqv` directly from `apt.goodkind.io` before the ML-DSA cutover.

1. Run `apt-get update` and install `sqv` (or include `sqv` in OpenTofu `pveguest_apt_packages` and `linux_package`).
2. Verify `sqv --version` reports `sqv 1.6.0` before removing classical keys from `/usr/share/keyrings/goodkind-archive-keyring.asc`.

### Bootstrap a new Debian 13 host or guest

A brand-new Debian 13 image starts with stock `sqv` 1.3.0 and must install `sqv` `1.6.0-1+goodkind1` out-of-band before `apt-get update` reads `/etc/apt/sources.list.d/goodkind.sources`.

1. Download the `sqv` `.deb` for the host architecture (`amd64` or `arm64`) over HTTPS from `https://github.com/agoodkind/apt/releases/latest` before configuring `goodkind.sources`.
2. Install the package with `dpkg -i sqv_*.deb` (or automate this step through `.deb` package installation in the `goodkind/pveguest` and `goodkind/linux` OpenTofu providers, or through VM cloud-init and LXC initial bootstrap).
3. Install the repository public key at `/usr/share/keyrings/goodkind-archive-keyring.asc` and write `/etc/apt/sources.list.d/goodkind.sources`:

```text
Types: deb
URIs: https://apt.goodkind.io
Suites: stable
Components: main
Signed-By: /usr/share/keyrings/goodkind-archive-keyring.asc
```

4. Run `apt-get update`. Once `sqv` `1.6.0-1+goodkind1` is installed, `dpkg` tracks ownership of `/usr/bin/sqv` and `apt.goodkind.io` delivers all subsequent `sqv` upgrades.
