# Changelog

All notable changes to Easy Tailcat are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.3.1] - 2026-12-30

### Changed
- GitHub Releases now include six desktop archives, the signed Android APK and checksums for those seven downloads. CI still generates and checks Homebrew, Scoop and WinGet metadata.

## [0.3.0] - 2026-12-29

### Added
- **Zero-account short-code pairing**: SPAKE2 password-authenticated key exchange over Magic Wormhole to exchange WireGuard keys and a per-peer 256-bit pre-shared key without accounts, login servers, or router configuration.
- **Encrypted peer-to-peer tunnels**: multi-peer WireGuard tunnels with automatic NAT traversal, DERP relay fallback, self-hosted relay support (`--derp`, `--derp-map`, `--rendezvous`), and automatic reconnect recovery.
- **Port forwarding & service shortcuts**: TCP/UDP port forwarding (`forward`) with one-click Server-configured shortcuts and per-peer port restrictions.
- **Exit Node (Route Internet)**: local SOCKS5 proxy on desktop and full-device dual-stack (IPv4 + IPv6) VPN on Android, with explicit per-peer authorization.
- **Opt-in Remote Control & MCP server**: disabled by default with explicit consent controls; exposes remote shell execution and file operations via CLI (`exec`) and MCP (`tailcat-easy mcp`) for AI agents.
- **Cross-platform clients & packaging**:
  - Windows native WebView2 desktop GUI with adaptive system tray icon and embedded icon/version metadata.
  - macOS and Linux desktop browser UI, CLI, Linux `systemd` background service installer, and multi-arch Docker image (`ghcr.io`).
  - Signed Android APK with foreground service, adaptive/themed launcher icon, shared storage access option, and Obtainium update support.
  - Optional numeric App Passcode Lock with `FLAG_SECURE` on Android and locked tray guards on Windows.
  - One-line installers with fail-closed `SHA256SUMS.txt` verification, GitHub Artifact Attestations, and Homebrew, Scoop, and WinGet release manifests.
