# Security Policy

## Supported Versions

Security fixes are released on the latest `v0.3.x` version. Please upgrade to the most recent release before reporting an issue.

| Version | Supported |
| ------- | --------- |
| `v0.3.x` (latest) | Yes |

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues.**

Instead, report them privately via [GitHub Security Advisories](https://github.com/tailcat-easy/tailcat-easy/security/advisories/new).

Please include as much of the following as you can:

- Affected component (CLI, Desktop GUI, Android app, pairing, tunnel, or Remote Control) and version (`tailcat-easy version`)
- Step-by-step reproduction instructions or a minimal proof of concept
- Potential impact and any suggested mitigation

We aim to acknowledge reports within 72 hours and coordinate a fix and disclosure timeline with you.

---

## Security Architecture & Trust Boundaries

### 1. Zero-Account Cryptographic Pairing
- Pairing uses [Magic Wormhole](https://magic-wormhole.readthedocs.io/) SPAKE2 password-authenticated key exchange over a short numeric code (`12-483920`), followed by HKDF-SHA256 + NaCl secretbox to exchange each peer's WireGuard public key and a fresh 256-bit pre-shared key (`preshared_key`).
- Once paired, all peer-to-peer traffic runs inside WireGuard tunnels (via [Tailscale Tailcat](https://github.com/tailscale/tailcat)). Only explicitly paired peers are accepted by the server; revoking a peer terminates active sessions immediately.

### 2. Default Public Relays (Transparency & Self-Hosting)
Easy Tailcat requires no user account or login server, but by default it connects to two public third-party infrastructure services:

1. **Magic Wormhole Rendezvous Mailbox** (`ws://relay.magic-wormhole.io:4000/v1`) — used **only** during initial short-code pairing. Payloads are SPAKE2-encrypted end-to-end so the mailbox cannot read exchanged keys, though the relay can observe connection metadata (IP addresses and timing). Override with `--rendezvous` or **Settings → Relay Node & AI (MCP)**.
2. **Tailscale Public DERP Relay Map** — used for NAT traversal and encrypted fallback relaying when direct UDP P2P is blocked. All traffic carried through DERP is WireGuard-encrypted end-to-end; relays cannot inspect tunnel contents. Override with `--derp host:port` (self-hosted single DERP) or `--derp-map <url>` / GUI Settings.

### 3. Remote Control & Local Listeners
- **Remote Control** (`exec`, `ls`, `cat`, file write/mkdir) is **disabled by default**. It grants shell and file access with the OS privileges of the Easy Tailcat user.
- To enable it, the Server owner must turn on the **Remote Control** master switch (with an explicit risk confirmation dialog) and authorize peers. When **Remote Control** is on, the Host Pairing modal displays an explicit warning and per-pairing toggle indicating whether the newly generated code will auto-grant Remote Control.
- Local listeners (GUI HTTP API, SOCKS5 proxy, and TCP port forwards) bind strictly to loopback (`127.0.0.1` / `[::1]`) by default so unauthenticated local proxies are never exposed to the LAN.
- On Android, enabling **App Passcode Lock** applies `FLAG_SECURE` to prevent Recents screenshots and locks the local session natively when the app moves to the background.

### 4. Verifying Releases
- **Desktop archives**: every release includes `SHA256SUMS.txt`. Both `scripts/install.sh` and `scripts/install.ps1` verify SHA-256 checksums by default and fail closed if verification fails.
- **Android APK**: verify with `apksigner verify --print-certs EasyTailcat-<version>-android.apk` against the pinned release signing certificate SHA-256:

  ```text
  F9:17:4D:22:D4:12:94:94:10:A8:D7:C1:21:D2:50:B3:F1:07:3A:A1:6C:3F:C0:95:93:70:94:4B:51:2D:AA:62
  ```
