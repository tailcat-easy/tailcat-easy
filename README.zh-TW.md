<p align="center">
  <img src="docs/hero-zh-tw.png" width="100%" alt="Easy Tailcat — 短碼配對裝置，自己連或交給 AI" />
</p>

<p align="center">
  <a href="README.md">English</a> | <strong>繁體中文</strong> | <a href="README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <a href="https://github.com/tailcat-easy/tailcat-easy/actions/workflows/ci.yml"><img src="https://github.com/tailcat-easy/tailcat-easy/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://github.com/tailcat-easy/tailcat-easy/releases/latest"><img src="https://img.shields.io/github/v/release/tailcat-easy/tailcat-easy?sort=semver" alt="Latest Release" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-BSD_3--Clause-blue.svg" alt="License: BSD 3-Clause" /></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/tailcat-easy/tailcat-easy" alt="Go Version" /></a>
</p>

<h3 align="center">一組短碼，隨時隨地連回你自己的裝置。</h3>
<p align="center">免帳號 · 免登入伺服器 · 免設定路由器</p>

遠端桌面連回家裡電腦、打開 NAS、SSH 進 VPS、透過家裡網路上網。或者，**直接叫 AI 幫你做**。

<table align="center">
  <tr>
    <td align="center"><img src="docs/screenshots/server-zh-tw.png" width="280" alt="被控端模式" /></td>
    <td align="center"><img src="docs/screenshots/client-zh-tw.png" width="280" alt="控制端模式" /></td>
  </tr>
  <tr>
    <td align="center"><b>被控端</b>：要被連的裝置</td>
    <td align="center"><b>控制端</b>：你手上的裝置</td>
  </tr>
</table>

## 三步驟開始

**1. 兩台裝置都安裝**

```bash
# Linux / macOS
curl -fsSL https://raw.githubusercontent.com/tailcat-easy/tailcat-easy/main/scripts/install.sh | sh
```

```powershell
# Windows
irm https://raw.githubusercontent.com/tailcat-easy/tailcat-easy/main/scripts/install.ps1 | iex
```

<details>
<summary>也可以使用套件管理器安裝</summary>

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

Android：到 [Releases](https://github.com/tailcat-easy/tailcat-easy/releases) 下載 APK，或加入 [Obtainium](https://apps.obtainium.imranr.dev/redirect?r=obtainium://add/https://github.com/tailcat-easy/tailcat-easy) 自動更新。NAS / VPS：用 Docker（見下方）。

**2. 配對（只要一次）**

- 要被連的裝置：**被控端模式 → 產生配對短碼**，會得到像 `12-483920` 的短碼。
- 你手上的裝置：**控制端模式 → 輸入短碼配對裝置**，輸入那組短碼。

**3. 連線**

- **遠端桌面**：在裝置卡片按 **+ 轉發連接埠**，填 `3389`，把本地位址貼到「遠端桌面連線」。
- **NAS / 網頁後台**：轉發 `5000`，用瀏覽器開啟本地位址。
- **透過家裡上網**：打開**透過此裝置上網**。

就這樣。

## 或者，交給 AI

跟你的 AI agent 說：

> 用 tailcat-easy（https://github.com/tailcat-easy/tailcat-easy）配對 `12-483920`，取名 `home-pc`。

之後直接交代：

> `home-pc` 硬碟快滿了，找出是什麼佔掉空間。

> `my-vps` 上的網站掛了，看一下 log，修好後重啟。

> 把 `app-release.apk` 裝到我的手機 `pixel-8`。

要讓 AI 執行指令或讀寫檔案，請先在被控端打開**允許遠端操控**。

## 預設就安全

- 只有你配對過的裝置能連，而且隨時可以立即撤銷。
- 遠端操控（執行指令、讀寫檔案）**預設關閉**，你打開才會生效。
- 配對裝置可以連到被控端的 localhost 連接埠，可用 `pair --ports 22,8080` 限制範圍。
- **預設中繼與隱私**：初次短碼配對預設透過公開 Magic Wormhole 信箱（`ws://relay.magic-wormhole.io:4000/v1`），穿透／中繼預設使用 Tailscale 公開 DERP 節點表。所有連線皆經 WireGuard 端對端加密，且兩個中繼皆可自架覆寫。完整資安說明與漏洞回報見 [SECURITY.md](SECURITY.md)。

## 平台支援對照

| 平台 | 介面 | 常駐方式 | 開機自動啟動 | 上網出口（控制端） | 被控端與遠端操控 |
| --- | --- | --- | --- | --- | --- |
| **Windows**（amd64 / arm64） | 原生 WebView2 | 系統匣常駐 | 登入自啟 | 本機 SOCKS5 | 支援 |
| **macOS**（amd64 / arm64） | 本機瀏覽器 UI | — | 手動 / CLI | 本機 SOCKS5 | 支援 |
| **Linux**（amd64 / arm64） | 本機瀏覽器 UI + CLI | `systemd` 服務 | `--systemd` / Docker | 本機 SOCKS5 | 支援 |
| **Android**（arm64 / x86_64） | 原生 WebView APK | 前景服務 | 開機自啟 | 全機 VPN | 支援 |

<details>
<summary><b>指令速查與 MCP</b></summary>

```bash
# 被控端
tailcat-easy pair [--allow-remote-control] [--allow-exit-node] [--ports 22,8080]
tailcat-easy serve [--exit-node] [--restrict-ports]

# 控制端
tailcat-easy join 12-483920 --alias home-pc
tailcat-easy forward home-pc 3389                  # 也可寫 2222:22 或 15000:192.168.1.10:80
tailcat-easy forward my-vps 2222:22                # 然後 ssh -p 2222 user@127.0.0.1
tailcat-easy exec home-pc -- df -h                 # 需開啟遠端操控
tailcat-easy exit-node use home-pc --listen 127.0.0.1:1080
tailcat-easy peer list
tailcat-easy peer revoke home-pc
```

- Linux 開機自動執行：`curl -fsSL .../install.sh | sh -s -- --systemd`
- 中繼：`--force-derp` 讓流量只走中繼，`--derp host:port` 改用自架中繼。
- **MCP 設定範例**（適用於 Claude Desktop、Cursor 等支援 MCP 的工具）：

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
<summary><b>Docker（NAS / VPS）</b></summary>

```bash
# 配對一次（會顯示短碼）
docker run --rm -it --network host -v tailcat-easy:/data ghcr.io/tailcat-easy/tailcat-easy pair

# 在背景持續執行
docker run -d --name tailcat-easy --restart unless-stopped --network host -v tailcat-easy:/data ghcr.io/tailcat-easy/tailcat-easy serve
```

`--network host` 讓配對裝置能連到主機上的服務（NAS 後台、SSH…）。遠端操控的指令會在容器內執行。

</details>

<details>
<summary><b>更多技巧</b></summary>

- **常用捷徑**：被控端在**設定 → 連接埠權限**新增一筆（如 `rdp`、`3389`），控制端卡片就會出現一鍵開關。
- **透過此裝置上網**：電腦上是 SOCKS5 代理，Android 是整機 VPN。被控端需開啟**當作上網出口**，並給你**上網**權限。
- **透過通道裝 APK**：手機先開啟 ADB over TCP（5555 埠），再 `tailcat-easy forward pixel-8 5555`、`adb connect 127.0.0.1:5555`。
- **啟動密碼鎖**：可在設定中開啟純數字密碼保護 App 介面，背景服務照常執行。
- **撤銷**會立即生效，連進行中的連線也會斷開。
- **驗證 APK**：`apksigner verify --print-certs`，憑證 SHA-256：
  `F9:17:4D:22:D4:12:94:94:10:A8:D7:C1:21:D2:50:B3:F1:07:3A:A1:6C:3F:C0:95:93:70:94:4B:51:2D:AA:62`

</details>

<details>
<summary><b>從原始碼編譯與移除</b></summary>

```bash
# 從原始碼編譯 CLI 與 GUI（Go 版本見 go.mod）
git clone https://github.com/tailcat-easy/tailcat-easy.git
cd tailcat-easy
make build build-gui

# 或直接用 Go 安裝 CLI
go install github.com/tailcat-easy/tailcat-easy/cmd/tailcat-easy@latest
```

**完整移除**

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
# 選填：連同金鑰與已配對資料一併刪除
# rm -rf ~/.config/tailcat-easy ~/Library/Application\ Support/tailcat-easy
```

```powershell
# Windows（PowerShell）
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
# 選填：連同金鑰與已配對資料一併刪除
# Remove-Item "$env:APPDATA\tailcat-easy" -Recurse -Force
```

</details>

## 參與貢獻與授權

歡迎提交 PR 與建議，詳見 [CONTRIBUTING.md](CONTRIBUTING.md)（含發佈流程）、[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) 與 [CHANGELOG.md](CHANGELOG.md)。

BSD 3-Clause，詳見 [LICENSE](LICENSE) 與 [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md)。本專案與 Tailscale Inc. 沒有任何關係。
