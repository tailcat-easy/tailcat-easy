# Contributing to Easy Tailcat

Thanks for your interest in contributing to Easy Tailcat!

## Development Prerequisites

- **Go**: version matching [`go.mod`](go.mod)
- **Node.js** (optional): for syntax-checking embedded UI scripts
- **Android SDK & NDK** (optional, Android changes only): Platform 35, Build Tools 35.0.0, JDK 21, and NDK 28.2.13676358 (for `x86_64` Android builds)

## Building & Testing Locally

```bash
# Build CLI and GUI binaries into ./bin/
make build
make build-gui

# Run static analysis across target platforms
go vet ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go vet ./...
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go vet ./...

# Run the full test suite with the race detector
go test -count=1 -race ./...

# Run race tests with coverage and inspect coverage.html locally
make coverage

# Compare port parsing and snapshots of 1, 100 and 1000 peers
make bench

# Verify the classic translation script, embedded UI modules, and browser test
node --check desktop/app/ui/i18n.js
for file in desktop/app/ui/*.js; do
  [ "$file" = "desktop/app/ui/i18n.js" ] && continue
  echo "Checking $file"
  node --input-type=module --check < "$file" || exit 1
done
node --check tests/services.cjs
```

Linux CI prints per-function coverage and the total in the test log. The
`coverage-linux` artifact includes the raw Go profile, text summary and HTML
report for seven days. Compare benchmark time, bytes and allocations per
operation on the same machine with the same Go version and no other heavy jobs.

The UI uses native ES modules without a bundler. Register new modules as
authenticated assets in `desktop/app/http.go` and run `tests/services.cjs`
to check their behavior in Chromium.

For Android changes:

```bash
./android/gradlew -p android --no-daemon compileDebugKotlin testDebugUnitTest
```

If you modify `docs/hero/hero.html`, regenerate the localized banners with:

```bash
python3 docs/hero/render.py
```

## Guidelines

- Keep changes focused, minimal, and covered by tests (especially for policy, tunnel, store, and auth paths).
- Security-sensitive features (Remote Control, Exit Node, App Lock, loopback listeners) must remain **fail-closed** by default.
- Preserve existing comments and cross-platform build tags (`unix`, `windows`, `android`, `darwin`).
- For UI changes, keep all three locales in `desktop/app/ui/i18n.js` (`zh-TW`, `zh-CN`, `en`) in sync and avoid introducing external runtime dependencies or inline scripts (blocked by CSP).
- Never commit private keys, keystores (`*.p12`, `*.keystore`, `*.jks`), credentials, or build artifacts.

## Reporting Security Vulnerabilities

Please **do not** open public issues for security vulnerabilities. Follow [SECURITY.md](SECURITY.md) instead.

## Releasing (Maintainers)

1. Update [`CHANGELOG.md`](CHANGELOG.md) and optionally add user-facing release notes in `docs/releases/vX.Y.Z.md` (used automatically by `.github/workflows/release.yml`).
2. Tag and push a semver tag matching `v*`:

```bash
git tag v0.3.1
git push origin v0.3.1
```

The release workflow runs tests, cross-compiles Windows/Linux/macOS binaries,
builds the Android APK, checks its signing certificate fingerprint, and publishes
the archives with `SHA256SUMS.txt`. GitHub also publishes the multi-arch image
to GHCR and generates provenance attestations.

### Package manager files

The stable release workflow generates and checks a Homebrew formula (`tailcat-easy.rb`), a Scoop
manifest (`tailcat-easy.json`) and the WinGet manifests (`winget.zip`).
The generator checks the archive layout and hashes the actual build outputs.
To reproduce the metadata, place the six desktop archives in `dist/` and run

```bash
python3 scripts/package_manifests.py dist https://github.com/tailcat-easy/tailcat-easy v0.3.1
```

Use the URL of the repository hosting your release. Package managers need
access to those download URLs. A private release can require authentication.
Keep access tokens out of the manifests.

Before publishing to a package registry, test the formula in a Homebrew tap,
test the JSON file in a Scoop bucket and run `winget validate --manifest`
with the unpacked WinGet directory. These files stay out of Release assets and the public checksum list.
Submitting them to public catalogs is a separate step.

## Regression checks

Run these commands from the repository root.

- `go test -race -count=1 ./...` checks the Go packages, including state schema validation, rollback and restart recovery.
- `TAILCAT_TEST_SOAK=30m go test -v -timeout=45m -count=1 -run '^TestForwardAutoRecoversAfterServerRestartE2E$' ./core/node` repeats restarts against local rendezvous and relay servers, keeping the client and forward alive. The default test performs one restart.
- `python3 tests/install.py` on Linux or macOS runs the installer against temporary local release fixtures, verifies that a damaged upgrade leaves the previous version usable, then checks user-local removal. Windows installer tests run only on disposable GitHub-hosted runners because the installer changes User PATH and creates a shortcut.
- `python3 tests/package_manifests.py` checks package metadata against local archives.
- `node tests/services.cjs` exercises the desktop settings UI with a mock HTTP API. Install `playwright-core@1.62.1` and Chrome, or set `CHROME_BIN` to a Chromium executable.

Manual GitHub Actions CI runs also build the debug APK and check launch and removal on an API 35 emulator. The emulator job requires a disposable Linux runner with KVM. It does not test VPN connectivity on a physical Android device.
