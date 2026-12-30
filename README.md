<p align="center">
  <img src="docs/hero-en.png" width="100%" alt="Easy Tailcat — Pair once. Connect yourself, or let AI do it." />
</p>

<p align="center">
  <strong>English</strong> | <a href="README.zh-TW.md">繁體中文</a> | <a href="README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <a href="https://github.com/tailcat-easy/tailcat-easy/actions/workflows/ci.yml"><img src="https://github.com/tailcat-easy/tailcat-easy/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://github.com/tailcat-easy/tailcat-easy/releases/latest"><img src="https://img.shields.io/github/v/release/tailcat-easy/tailcat-easy?sort=semver" alt="Latest Release" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-BSD_3--Clause-blue.svg" alt="License: BSD 3-Clause" /></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/tailcat-easy/tailcat-easy" alt="Go Version" /></a>
</p>

<h3 align="center">Reach your own devices from anywhere, with one short code.</h3>
<p align="center">No account · No login server · No router setup</p>

Remote Desktop into your home PC, open your NAS, SSH into your VPS, browse through your home internet. Or just **tell your AI to do the work for you**.

<table align="center">
  <tr>
    <td align="center"><img src="docs/screenshots/server-en.png" width="280" alt="Server Mode" /></td>
    <td align="center"><img src="docs/screenshots/client-en.png" width="280" alt="Client Mode" /></td>
  </tr>
  <tr>
    <td align="center"><b>Server</b>: the device you want to reach</td>
    <td align="center"><b>Client</b>: the device in your hands</td>
  </tr>
</table>

## Get started in 3 steps

**1. Install on both devices**

```bash
# Linux / macOS
curl -fsSL https://raw.githubusercontent.com/tailcat-easy/tailcat-easy/main/scripts/install.sh | sh
```

```powershell
# Windows
irm https://raw.githubusercontent.com/tailcat-easy/tailcat-easy/main/scripts/install.ps1 | iex
```

<details>
<summary>Alternatively, use a package manager</summary>

[Homebrew](https://github.com/tailcat-easy/homebrew-tap) · macOS / Linux

```sh
brew tap tailcat-easy/tap
brew install tailcat-easy/tap/tailcat-easy
```

[Scoop](https://github.com/tailcat-easy/scoop-bucket) · Windows

```powershell
scoop bucket add tailcat-easy https://github.com/tailcat-easy/scoop-bucket
scoop install tailcat-easy/tailcat-easy
```

</details>

Android: download the APK from [Releases](https://github.com/tailcat-easy/tailcat-easy/releases), or add it to [Obtainium](https://apps.obtainium.imranr.dev/redirect?r=obtainium://add/https://github.com/tailcat-easy/tailcat-easy) for automatic updates. NAS / VPS: use Docker (see below).

**2. Pair (only once)**

- On the device you want to reach: **Server Mode → Generate Pairing Code**. You get a code like `12-483920`.
- On the device in your hands: **Client Mode → Pair with Short Code**, then enter that code.

**3. Connect**

- **Remote Desktop**: on the device card, click **+ Forward Port**, enter `3389`, then paste the local address into Remote Desktop.
- **NAS / web admin**: forward `5000` and open the local address in your browser.
- **Browse through home**: turn on **Route Internet**.

That's it.

## Or let your AI do it

Tell your AI agent:

> Use tailcat-easy (https://github.com/tailcat-easy/tailcat-easy) to pair with `12-483920` and name it `home-pc`.

Then just ask:

> `home-pc` is almost out of disk space. Find what's using it.

> The site on `my-vps` is down. Check the logs, fix it, and restart it.

> Install `app-release.apk` on my phone `pixel-8`.

For the AI to run commands or access files, turn on **Remote Control** on the server first.

## Safe by default

- Only devices you paired can connect, and you can revoke any of them instantly.
- Remote Control (running commands, accessing files) is **off** until you turn it on.
- A paired device can reach the server's localhost ports. Limit this with `pair --ports 22,8080`.
- **Relays & privacy**: pairing uses the public Magic Wormhole mailbox (`ws://relay.magic-wormhole.io:4000/v1`) and NAT traversal uses Tailscale's public DERP map by default. All tunnel traffic is end-to-end encrypted with WireGuard, and both relays can be self-hosted. See [SECURITY.md](SECURITY.md) for the full threat model and vulnerability reporting.

## Platform support

| Platform | UI | Tray / Foreground | Launch at startup | Exit Node (client) | Server & Remote Control |
| --- | --- | --- | --- | --- | --- |
| **Windows** (amd64 / arm64) | Native WebView2 | System tray | Registry Run key | Local SOCKS5 | Yes |
| **macOS** (amd64 / arm64) | Local browser UI | — | Manual / CLI | Local SOCKS5 | Yes |
| **Linux** (amd64 / arm64) | Local browser UI + CLI | `systemd` service | `--systemd` / Docker | Local SOCKS5 | Yes |
| **Android** (arm64 / x86_64) | Native WebView APK | Foreground service | Boot auto-start | Full-device VPN | Yes |

<details>
<summary><b>Command line & MCP</b></summary>

```bash
# Server
tailcat-easy pair [--allow-remote-control] [--allow-exit-node] [--ports 22,8080]
tailcat-easy serve [--exit-node] [--restrict-ports]

# Client
tailcat-easy join 12-483920 --alias home-pc
tailcat-easy forward home-pc 3389                  # also 2222:22 or 15000:192.168.1.10:80
tailcat-easy forward my-vps 2222:22                # then: ssh -p 2222 user@127.0.0.1
tailcat-easy exec home-pc -- df -h                 # needs Remote Control
tailcat-easy exit-node use home-pc --listen 127.0.0.1:1080
tailcat-easy peer list
tailcat-easy peer revoke home-pc
```

- Run at boot on Linux: `curl -fsSL .../install.sh | sh -s -- --systemd`
- Relays: `--force-derp` sends traffic through relays only; `--derp host:port` uses your own relay.
- **MCP config** (for Claude Desktop, Cursor, or any MCP client):

```json
{
  "mcpServers": {
    "tailcat-easy": {
      "command": "tailcat-easy",
      "args": ["mcp"]
    }
  }
}
```

</details>

<details>
<summary><b>Docker (NAS / VPS)</b></summary>

```bash
# Pair once (prints a short code)
docker run --rm -it --network host -v tailcat-easy:/data ghcr.io/tailcat-easy/tailcat-easy pair

# Keep it running in the background
docker run -d --name tailcat-easy --restart unless-stopped --network host -v tailcat-easy:/data ghcr.io/tailcat-easy/tailcat-easy serve
```

`--network host` lets paired devices reach services on the host (NAS web UI, SSH, …). Remote Control commands run inside the container.

</details>

<details>
<summary><b>More tips</b></summary>

- **Shortcuts**: add an entry under **Settings → Port Access** on the server (e.g. `rdp`, `3389`) and it appears as a one-click toggle on the client.
- **Route Internet**: a SOCKS5 proxy on desktop, a full-device VPN on Android. The server needs **Exit Node** on and must grant you the **EXIT** permission.
- **Install APKs over the tunnel**: turn on ADB over TCP (port 5555) on the phone, then `tailcat-easy forward pixel-8 5555` and `adb connect 127.0.0.1:5555`.
- **App Passcode Lock**: an optional numeric lock in Settings protects the app UI; background services keep running.
- **Revoking** cuts access right away, including sessions already in progress.
- **Verify the APK** with `apksigner verify --print-certs`. Certificate SHA-256:
  `F9:17:4D:22:D4:12:94:94:10:A8:D7:C1:21:D2:50:B3:F1:07:3A:A1:6C:3F:C0:95:93:70:94:4B:51:2D:AA:62`

</details>

<details>
<summary><b>Build from source & uninstall</b></summary>

```bash
# Build CLI & GUI from source (Go version per go.mod)
git clone https://github.com/tailcat-easy/tailcat-easy.git
cd tailcat-easy
make build build-gui

# Or install the CLI directly with Go
go install github.com/tailcat-easy/tailcat-easy/cmd/tailcat-easy@latest
```

**Uninstall**

```bash
# Linux / macOS
if command -v systemctl >/dev/null; then
  systemctl --user disable --now tailcat-easy 2>/dev/null || true
  rm -f "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/tailcat-easy.service"
  systemctl --user daemon-reload 2>/dev/null || true
  if [ -f /etc/systemd/system/tailcat-easy.service ]; then
    sudo systemctl disable --now tailcat-easy 2>/dev/null || true
    sudo rm -f /etc/systemd/system/tailcat-easy.service
    sudo systemctl daemon-reload 2>/dev/null || true
  fi
fi
rm -f "${XDG_CONFIG_HOME:-$HOME/.config}/autostart/tailcat-easy.desktop"
rm -f ~/.local/bin/tailcat-easy ~/.local/bin/tailcat-easy-gui
# /usr/local/bin
# sudo rm -f /usr/local/bin/tailcat-easy /usr/local/bin/tailcat-easy-gui
# Optional: remove saved keys & paired peers
# rm -rf ~/.config/tailcat-easy ~/Library/Application\ Support/tailcat-easy
```

```powershell
# Windows (PowerShell)
Get-Process EasyTailcat, tailcat-easy -ErrorAction SilentlyContinue | Stop-Process -Force
$dir = "$env:LOCALAPPDATA\EasyTailcat"
Remove-Item "$dir\tailcat-easy.exe", "$dir\EasyTailcat.exe" -Force -ErrorAction Stop
$entries = [Environment]::GetEnvironmentVariable("Path", "User") -split ";"
[Environment]::SetEnvironmentVariable("Path", (($entries | Where-Object { $_ -ne $dir }) -join ";"), "User")
$shortcut = "$env:APPDATA\Microsoft\Windows\Start Menu\Programs\Easy Tailcat.lnk"
if (Test-Path -LiteralPath $shortcut) {
    Remove-Item -LiteralPath $shortcut -ErrorAction Stop
}
$runKey = "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run"
if ((Test-Path -LiteralPath $runKey) -and ((Get-Item -LiteralPath $runKey -ErrorAction Stop).Property -contains "EasyTailcat")) {
    Remove-ItemProperty -LiteralPath $runKey -Name "EasyTailcat" -ErrorAction Stop
}
# Optional: remove saved keys & paired peers
# Remove-Item "$env:APPDATA\tailcat-easy" -Recurse -Force
```

</details>

## Contributing & License

Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) (including maintainer release steps), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md), and [CHANGELOG.md](CHANGELOG.md).

BSD 3-Clause. See [LICENSE](LICENSE) and [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md). This project is not affiliated with Tailscale Inc.
