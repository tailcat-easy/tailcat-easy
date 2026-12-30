<p align="center">
  <img src="docs/hero-zh-cn.png" width="100%" alt="Easy Tailcat — 短码配对设备，自己连或交给 AI" />
</p>

<p align="center">
  <a href="README.md">English</a> | <a href="README.zh-TW.md">繁體中文</a> | <strong>简体中文</strong>
</p>

<p align="center">
  <a href="https://github.com/tailcat-easy/tailcat-easy/actions/workflows/ci.yml"><img src="https://github.com/tailcat-easy/tailcat-easy/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://github.com/tailcat-easy/tailcat-easy/releases/latest"><img src="https://img.shields.io/github/v/release/tailcat-easy/tailcat-easy?sort=semver" alt="Latest Release" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-BSD_3--Clause-blue.svg" alt="License: BSD 3-Clause" /></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/tailcat-easy/tailcat-easy" alt="Go Version" /></a>
</p>

<h3 align="center">一组短码，随时随地连回你自己的设备。</h3>
<p align="center">免账号 · 免登录服务器 · 免设置路由器</p>

远程桌面连回家里电脑、打开 NAS、SSH 进 VPS、通过家里网络上网。或者，**直接让 AI 帮你做**。

<table align="center">
  <tr>
    <td align="center"><img src="docs/screenshots/server-zh-cn.png" width="280" alt="被控端模式" /></td>
    <td align="center"><img src="docs/screenshots/client-zh-cn.png" width="280" alt="控制端模式" /></td>
  </tr>
  <tr>
    <td align="center"><b>被控端</b>：要被连的设备</td>
    <td align="center"><b>控制端</b>：你手上的设备</td>
  </tr>
</table>

## 三步开始

**1. 两台设备都安装**

```bash
# Linux / macOS
curl -fsSL https://raw.githubusercontent.com/tailcat-easy/tailcat-easy/main/scripts/install.sh | sh
```

```powershell
# Windows
irm https://raw.githubusercontent.com/tailcat-easy/tailcat-easy/main/scripts/install.ps1 | iex
```

<details>
<summary>也可以使用软件包管理器安装</summary>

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

Android：到 [Releases](https://github.com/tailcat-easy/tailcat-easy/releases) 下载 APK，或添加到 [Obtainium](https://apps.obtainium.imranr.dev/redirect?r=obtainium://add/https://github.com/tailcat-easy/tailcat-easy) 自动更新。NAS / VPS：用 Docker（见下方）。

**2. 配对（只需一次）**

- 要被连的设备：**被控端模式 → 生成配对短码**，会得到像 `12-483920` 的短码。
- 你手上的设备：**控制端模式 → 输入短码配对设备**，输入那组短码。

**3. 连接**

- **远程桌面**：在设备卡片点 **+ 转发端口**，填 `3389`，把本地地址粘贴到「远程桌面连接」。
- **NAS / 网页后台**：转发 `5000`，用浏览器打开本地地址。
- **通过家里上网**：打开**通过此设备上网**。

就这么简单。

## 或者，交给 AI

跟你的 AI agent 说：

> 用 tailcat-easy（https://github.com/tailcat-easy/tailcat-easy）配对 `12-483920`，命名为 `home-pc`。

之后直接交代：

> `home-pc` 硬盘快满了，找出是什么占用了空间。

> `my-vps` 上的网站挂了，看一下日志，修好后重启。

> 把 `app-release.apk` 装到我的手机 `pixel-8`。

要让 AI 执行命令或读写文件，请先在被控端打开**允许远程操控**。

## 默认就安全

- 只有你配对过的设备能连，而且随时可以立即撤销。
- 远程操控（执行命令、读写文件）**默认关闭**，你打开才会生效。
- 配对设备可以访问被控端的 localhost 端口，可用 `pair --ports 22,8080` 限制范围。
- **默认中继与隐私**：初次短码配对默认通过公开 Magic Wormhole 信箱（`ws://relay.magic-wormhole.io:4000/v1`），穿透／中继默认使用 Tailscale 公开 DERP 节点表。所有连接均经 WireGuard 端到端加密，且两个中继均可自建覆盖。完整安全说明与漏洞报告见 [SECURITY.md](SECURITY.md)。

## 平台支持对照

| 平台 | 界面 | 常驻方式 | 开机自启 | 上网出口（控制端） | 被控端与远程操控 |
| --- | --- | --- | --- | --- | --- |
| **Windows**（amd64 / arm64） | 原生 WebView2 | 系统托盘 | 登录自启 | 本地 SOCKS5 | 支持 |
| **macOS**（amd64 / arm64） | 本地浏览器 UI | — | 手动 / CLI | 本地 SOCKS5 | 支持 |
| **Linux**（amd64 / arm64） | 本地浏览器 UI + CLI | `systemd` 服务 | `--systemd` / Docker | 本地 SOCKS5 | 支持 |
| **Android**（arm64 / x86_64） | 原生 WebView APK | 前台服务 | 开机自启 | 全局 VPN | 支持 |

<details>
<summary><b>命令速查与 MCP</b></summary>

```bash
# 被控端
tailcat-easy pair [--allow-remote-control] [--allow-exit-node] [--ports 22,8080]
tailcat-easy serve [--exit-node] [--restrict-ports]

# 控制端
tailcat-easy join 12-483920 --alias home-pc
tailcat-easy forward home-pc 3389                  # 也可写 2222:22 或 15000:192.168.1.10:80
tailcat-easy forward my-vps 2222:22                # 然后 ssh -p 2222 user@127.0.0.1
tailcat-easy exec home-pc -- df -h                 # 需开启远程操控
tailcat-easy exit-node use home-pc --listen 127.0.0.1:1080
tailcat-easy peer list
tailcat-easy peer revoke home-pc
```

- Linux 开机自动运行：`curl -fsSL .../install.sh | sh -s -- --systemd`
- 中继：`--force-derp` 让流量只走中继，`--derp host:port` 改用自建中继。
- **MCP 配置示例**（适用于 Claude Desktop、Cursor 等支持 MCP 的客户端）：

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
# 配对一次（会显示短码）
docker run --rm -it --network host -v tailcat-easy:/data ghcr.io/tailcat-easy/tailcat-easy pair

# 在后台持续运行
docker run -d --name tailcat-easy --restart unless-stopped --network host -v tailcat-easy:/data ghcr.io/tailcat-easy/tailcat-easy serve
```

`--network host` 让配对设备能访问主机上的服务（NAS 后台、SSH…）。远程操控的命令会在容器内执行。

</details>

<details>
<summary><b>更多技巧</b></summary>

- **常用快捷项**：被控端在**设置 → 端口权限**添加一项（如 `rdp`、`3389`），控制端卡片就会出现一键开关。
- **通过此设备上网**：电脑上是 SOCKS5 代理，Android 是全局 VPN。被控端需开启**作为上网出口**，并给你**上网**权限。
- **通过通道装 APK**：手机先开启 ADB over TCP（5555 端口），再 `tailcat-easy forward pixel-8 5555`、`adb connect 127.0.0.1:5555`。
- **启动密码锁**：可在设置中开启纯数字密码保护 App 界面，后台服务照常运行。
- **撤销**会立即生效，连进行中的连接也会断开。
- **验证 APK**：`apksigner verify --print-certs`，证书 SHA-256：
  `F9:17:4D:22:D4:12:94:94:10:A8:D7:C1:21:D2:50:B3:F1:07:3A:A1:6C:3F:C0:95:93:70:94:4B:51:2D:AA:62`

</details>

<details>
<summary><b>从源码编译与卸载</b></summary>

```bash
# 从源码编译 CLI 与 GUI（Go 版本见 go.mod）
git clone https://github.com/tailcat-easy/tailcat-easy.git
cd tailcat-easy
make build build-gui

# 或直接用 Go 安装 CLI
go install github.com/tailcat-easy/tailcat-easy/cmd/tailcat-easy@latest
```

**完整卸载**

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
# 可选：连同密钥与已配对数据一并删除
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
# 可选：连同密钥与已配对数据一并删除
# Remove-Item "$env:APPDATA\tailcat-easy" -Recurse -Force
```

</details>

## 参与贡献与许可

欢迎提交 PR 与建议，详见 [CONTRIBUTING.md](CONTRIBUTING.md)（含发布流程）、[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) 与 [CHANGELOG.md](CHANGELOG.md)。

BSD 3-Clause，详见 [LICENSE](LICENSE) 与 [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md)。本项目与 Tailscale Inc. 没有任何关系。
