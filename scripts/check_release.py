"""Check stable release assets without extracting any archive members."""
import hashlib
import re
import sys
import tarfile
import zipfile
from pathlib import Path, PurePosixPath

SENSITIVE = re.compile(
    rb"-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----|gh[pousr]_[a-zA-Z0-9]{36}"
    rb"|github_pat_[a-zA-Z0-9_]{70,}|AKIA[A-Z0-9]{16}"
    rb"|/(?:home|Users)/[\w.-]+/(?:go/pkg/mod|work|projects|Desktop)/"
    rb"|[A-Za-z]:\\Users\\[\w.-]+\\(?:go|source|Desktop)\\"
)
DOCS = {"LICENSE", "THIRD_PARTY_LICENSES.md", "README.md", "README.zh-TW.md", "README.zh-CN.md"}


def check_member(name, data):
    path = PurePosixPath(name)
    if path.is_absolute() or ".." in path.parts or "\\" in name:
        raise ValueError("unsafe archive path")
    if path.suffix.lower() in {".jks", ".keystore", ".p12", ".key", ".pem"} or path.name == ".env":
        raise ValueError("unexpected key or environment file")
    if SENSITIVE.search(data):
        raise ValueError(f"possible credential or build path in {name}")


def check_binary(data, platform, arch):
    arm = arch == "arm64"
    if platform == "windows":
        offset = int.from_bytes(data[60:64], "little")
        valid = data.startswith(b"MZ") and data[offset:offset+6] == b"PE\0\0" + (b"\x64\xaa" if arm else b"\x64\x86")
    elif platform == "macos":
        valid = data[:8] == b"\xcf\xfa\xed\xfe" + (b"\x0c" if arm else b"\x07") + b"\0\0\x01"
    else:
        valid = data.startswith(b"\x7fELF\x02\x01") and data[18:20] == (b"\xb7\0" if arm else b"\x3e\0")
    if not valid:
        raise ValueError(f"unexpected executable format for {platform}/{arch}")


def check(directory, tag):
    metadata = {"winget.zip", "tailcat-easy.rb", "tailcat-easy.json"}
    expected = {f"EasyTailcat-{tag}-android.apk"}
    for platform in ("linux", "macos", "windows"):
        for arch in ("amd64", "arm64"):
            stem = f"tailcat-easy-{tag}-{platform}-{arch}"
            win = platform == "windows"
            name = stem + (".zip" if win else ".tar.gz")
            expected.add(name)
            binaries = {"EasyTailcat.exe", "tailcat-easy.exe"} if win else {"tailcat-easy", "tailcat-easy-gui"}
            remaining = {f"{stem}/{f}" for f in DOCS | binaries}
            with (zipfile.ZipFile(directory / name) if win else tarfile.open(directory / name)) as package:
                for entry in package.infolist() if win else package:
                    is_dir = entry.is_dir() if win else entry.isdir()
                    if is_dir:
                        continue
                    path = entry.filename if win else entry.name
                    if not win and not entry.isfile():
                        raise ValueError(f'unexpected archive member: {path}')
                    remaining.remove(path)
                    data = package.read(entry) if win else package.extractfile(entry).read()
                    check_member(path, data)
                    if path.split("/")[-1] in binaries:
                        check_binary(data, platform, arch)
            if remaining:
                raise ValueError(f"missing files in {name}")
    libs = {"lib/arm64-v8a/libtailcat_easy.so": "arm64", "lib/x86_64/libtailcat_easy.so": "amd64"}
    for name in ("winget.zip", f"EasyTailcat-{tag}-android.apk"):
        with zipfile.ZipFile(directory / name) as package:
            for entry in package.infolist():
                data = package.read(entry)
                check_member(entry.filename, data)
                if name.endswith(".apk") and entry.filename in libs:
                    check_binary(data, "linux", libs.pop(entry.filename))
    if libs:
        raise ValueError("missing Android native engine")
    for name in ("tailcat-easy.json", "tailcat-easy.rb"):
        check_member(name, (directory / name).read_bytes())
    if {p.name for p in directory.iterdir()} != expected | metadata:
        raise ValueError("unexpected release asset set")
    with (directory / "SHA256SUMS.txt").open("w", encoding="ascii") as sums:
        for name in sorted(expected):
            digest = hashlib.sha256((directory / name).read_bytes()).hexdigest()
            print(f"{digest}  {name}", file=sums)


if __name__ == "__main__":
    check(Path(sys.argv[1]), sys.argv[2])
