"""Exercise the native installer using only local, synthetic release archives."""
import hashlib
import os
import platform
import subprocess
import tarfile
import threading
import zipfile
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from tempfile import TemporaryDirectory

ROOT = Path(__file__).resolve().parents[1]
SYSTEM = {"Darwin": "macos", "Linux": "linux", "Windows": "windows"}[platform.system()]
WINDOWS = SYSTEM == "windows"
ARCH = {"x86_64": "amd64", "amd64": "amd64", "arm64": "arm64",
        "aarch64": "arm64"}[platform.machine().lower()]
NAMES = ("tailcat-easy.exe", "EasyTailcat.exe") if WINDOWS else ("tailcat-easy", "tailcat-easy-gui")


def release(root, tag, corrupt):
    folder = root / "org/project/releases/download" / tag
    folder.mkdir(parents=True)
    api = root / "api/v1/repos/org/project/releases/tags"
    api.mkdir(parents=True, exist_ok=True)
    (api / tag).write_text('{"tag_name":"' + tag + '"}')
    stage = root / f"tailcat-easy-{tag}-{SYSTEM}-{ARCH}"
    stage.mkdir()
    for name in NAMES:
        (stage / name).write_text(f"#!/bin/sh\necho {name}-{tag}\n")
    if WINDOWS:
        archive = folder / (stage.name + ".zip")
        with zipfile.ZipFile(archive, "w") as package:
            for name in NAMES:
                package.write(stage / name, stage.name + "/" + name)
    else:
        archive = folder / (stage.name + ".tar.gz")
        with tarfile.open(archive, "w:gz") as tar:
            tar.add(stage, arcname=stage.name)
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    (folder / "SHA256SUMS.txt").write_text(f"{digest}  {archive.name}\n")
    if corrupt:
        with archive.open("ab") as f:
            f.write(b"unexpected bytes")


def check(root, port):
    home = root / "home"
    url = f"http://127.0.0.1:{port}/org/project"
    if WINDOWS:
        # The installer writes User PATH and a shortcut. Only run on ephemeral CI.
        if os.environ.get("RUNNER_ENVIRONMENT") != "github-hosted":
            raise RuntimeError("Windows installer test requires a disposable hosted runner")
        dest = home / "EasyTailcat"
        (home / "Microsoft/Windows/Start Menu/Programs").mkdir(parents=True, exist_ok=True)
        command = ["pwsh", "-NoProfile", "-File", str(ROOT / "scripts/install.ps1")]
        env = dict(os.environ, LOCALAPPDATA=str(home), APPDATA=str(home),
                   EASY_TAILCAT_TOKEN="", EASY_TAILCAT_SKIP_VERIFY="0",
                   EASY_TAILCAT_REPO=url, EASY_TAILCAT_DIR="")
    else:
        dest = home / ".local/bin"
        command = ["sh", str(ROOT / "scripts/install.sh")]
        env = {"PATH": os.environ["PATH"], "HOME": str(home), "REPO_URL": url,
               "INSTALL_DIR": str(dest), "NO_PROXY": "127.0.0.1"}
    config = {"windows": home, "macos": home / "Library/Application Support",
              "linux": home / ".config"}[SYSTEM]
    state = config / "tailcat-easy/state.json"
    state.parent.mkdir(parents=True)
    state.write_text("preserve me")
    for tag, corrupt in [("v1.0.0", False), ("v1.0.1", False), ("v1.0.2", True)]:
        release(root, tag, corrupt)
        env["EASY_TAILCAT_VERSION" if WINDOWS else "VERSION"] = tag
        result = subprocess.run(command, timeout=60, capture_output=True, text=True, env=env)
        if corrupt:
            assert result.returncode and "mismatch" in result.stderr.lower(), result
        else:
            assert result.returncode == 0, result
        for name in NAMES:
            if WINDOWS:
                installed = (dest / name).read_text().split("echo ")[1].strip()
            else:
                installed = subprocess.check_output([dest / name], text=True).strip()
            assert installed == name + "-" + ("v1.0.1" if corrupt else tag)
    # The documented user-local uninstall removes binaries and autostart entries while keeping state.
    if WINDOWS:
        removal = r'''$dir = "$env:LOCALAPPDATA\EasyTailcat"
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
}'''
        for filename in ("README.md", "README.zh-CN.md", "README.zh-TW.md"):
            assert removal in (ROOT / filename).read_text(encoding="utf8")
        subprocess.run(["pwsh", "-NoProfile", "-Command", removal], env=env, check=True)
        assert not (home / "Microsoft/Windows/Start Menu/Programs/Easy Tailcat.lnk").exists()
    else:
        # Run only the exact, user-local removal commands with an isolated HOME.
        autostart = home / ".config/autostart/tailcat-easy.desktop"
        autostart.parent.mkdir(parents=True, exist_ok=True)
        autostart.write_text("[Desktop Entry]\nName=Easy Tailcat\n")
        removal = (
            'rm -f "${XDG_CONFIG_HOME:-$HOME/.config}/autostart/tailcat-easy.desktop"\n'
            'rm -f ~/.local/bin/tailcat-easy ~/.local/bin/tailcat-easy-gui'
        )
        for filename in ("README.md", "README.zh-CN.md", "README.zh-TW.md"):
            assert removal in (ROOT / filename).read_text(encoding="utf8")
        subprocess.run(["sh", "-c", removal], env=env, check=True)
        assert not autostart.exists()
    assert not list(dest.iterdir())
    assert state.read_text() == "preserve me"


def check_linux_system_unit_user():
    """Verify install.sh checks root's real home (not preserved sudo $HOME)."""
    script = (ROOT / "scripts/install.sh").read_text(encoding="utf8")
    start = script.index("resolve_root_home() {")
    end = script.index("install_system_unit() {")
    helpers = script[start:end]
    root_home = subprocess.check_output(
        ["sh", "-eu", "-c", helpers + "\nresolve_root_home"], text=True
    ).strip()
    assert root_home and root_home.startswith("/"), root_home

    cur_user = subprocess.check_output(["id", "-un"], text=True).strip()
    sudo_user = cur_user if cur_user != "root" else "nobody"
    if subprocess.run(["id", "-u", sudo_user], capture_output=True).returncode == 0:
        preserved_home = f"/home/{sudo_user}"
        env = {"PATH": os.environ["PATH"], "HOME": preserved_home, "SUDO_USER": sudo_user}
        got_user = subprocess.check_output(
            ["sh", "-eu", "-c", helpers + '\nresolve_system_svc_user "$1"', "sh",
             f"{preserved_home}/.local/bin/tailcat-easy"],
            text=True, env=env,
        ).strip()
        assert got_user == sudo_user, f"expected {sudo_user!r}, got {got_user!r}"

        got_root = subprocess.check_output(
            ["sh", "-eu", "-c", helpers + '\nresolve_system_svc_user "$1"', "sh",
             f"{root_home}/.local/bin/tailcat-easy"],
            text=True, env=env,
        ).strip()
        assert got_root == "root", f"expected 'root', got {got_root!r}"

    got_direct = subprocess.check_output(
        ["sh", "-eu", "-c", helpers + '\nresolve_system_svc_user "$1"', "sh",
         "/usr/local/bin/tailcat-easy"],
        text=True, env={"PATH": os.environ["PATH"], "HOME": root_home},
    ).strip()
    assert got_direct == "root", f"expected 'root', got {got_direct!r}"


if __name__ == "__main__":
    if SYSTEM == "linux":
        check_linux_system_unit_user()
    with TemporaryDirectory() as temp:
        handler = partial(SimpleHTTPRequestHandler, directory=temp)
        with ThreadingHTTPServer(("127.0.0.1", 0), handler) as server:
            thread = threading.Thread(target=server.serve_forever)
            thread.start()
            try:
                check(Path(temp), server.server_port)
            finally:
                server.shutdown()
                thread.join()
