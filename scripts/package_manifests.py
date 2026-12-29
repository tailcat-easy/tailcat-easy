"""Generate installation metadata for an Easy Tailcat stable release."""
import argparse
import hashlib
import json
import re
import tarfile
import zipfile
from pathlib import Path

DESCRIPTION = "Pair devices and forward local services through encrypted tunnels"
LICENSE = "BSD-3-Clause"


def archive(directory, base, stem, windows):
    path = directory / (stem + (".zip" if windows else ".tar.gz"))
    if windows:
        with zipfile.ZipFile(path) as z:
            for name in ("tailcat-easy.exe", "EasyTailcat.exe"):
                z.getinfo(f"{stem}/{name}")
    else:
        with tarfile.open(path, "r:gz") as tar:
            for name in ("tailcat-easy", "tailcat-easy-gui"):
                tar.getmember(f"{stem}/{name}")
    digest = hashlib.sha256()
    with path.open("rb") as src:
        for chunk in iter(lambda: src.read(1024 * 1024), b""):
            digest.update(chunk)
    return f"{base}/{path.name}", digest.hexdigest()


def generate(directory, repo, tag):
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag):
        raise ValueError("expected a stable vX.Y.Z tag")
    if not re.fullmatch(r"https://[A-Za-z0-9.-]+(?::[0-9]+)?(?:/[A-Za-z0-9_.-]+){2,}", repo):
        raise ValueError("expected an HTTPS repository URL")
    version = tag[1:]
    base = f"{repo}/releases/download/{tag}"
    formula = f'''class TailcatEasy < Formula
  desc "{DESCRIPTION}"
  homepage "{repo}"
  version "{version}"
  license "{LICENSE}"
'''
    for platform in ("macos", "linux"):
        formula += f"\n  on_{platform} do\n"
        for cpu, arch in (("arm", "arm64"), ("intel", "amd64")):
            stem = f"tailcat-easy-{tag}-{platform}-{arch}"
            url, digest = archive(directory, base, stem, False)
            formula += f'''    on_{cpu} do
      url "{url}"
      sha256 "{digest}"
    end
'''
        formula += "  end\n"
    formula += '''
  def install
    bin.install "tailcat-easy", "tailcat-easy-gui"
    doc.install "LICENSE", "THIRD_PARTY_LICENSES.md"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/tailcat-easy version")
  end
end
'''
    scoop = dict(version=version, description=DESCRIPTION, homepage=repo,
                 license=LICENSE, architecture={}, bin="tailcat-easy.exe",
                 shortcuts=[["EasyTailcat.exe", "Easy Tailcat"]])
    package = "TailcatEasy.EasyTailcat"
    identity = f"""PackageIdentifier: {package}
PackageVersion: "{version}"
"""
    locale = f"""PackageLocale: en-US
Publisher: Easy Tailcat contributors
PackageName: Easy Tailcat
PackageUrl: {repo}
License: {LICENSE}
ShortDescription: {DESCRIPTION}
"""
    installer = """InstallerType: zip
NestedInstallerType: portable
Installers:
"""
    for arch, scoop_arch, win_arch in (("amd64", "64bit", "x64"), ("arm64", "arm64", "arm64")):
        stem = f"tailcat-easy-{tag}-windows-{arch}"
        url, digest = archive(directory, base, stem, True)
        scoop["architecture"][scoop_arch] = dict(url=url, hash=digest, extract_dir=stem)
        installer += f'''  - Architecture: {win_arch}
    InstallerUrl: {url}
    InstallerSha256: {digest.upper()}
    NestedInstallerFiles:
      - RelativeFilePath: {stem}\\tailcat-easy.exe
        PortableCommandAlias: tailcat-easy
      - RelativeFilePath: {stem}\\EasyTailcat.exe
        PortableCommandAlias: EasyTailcat
'''
    # WinGet singleton manifests allow only one installer. Keep both CPUs in
    # a multi-file manifest and distribute the three YAML files together.
    manifests = [
        ("", "version", "DefaultLocale: en-US\n"),
        (".locale.en-US", "defaultLocale", locale),
        (".installer", "installer", installer),
    ]
    with zipfile.ZipFile(directory / "winget.zip", "w", zipfile.ZIP_DEFLATED) as bundle:
        for suffix, kind, metadata in manifests:
            body = identity + metadata + f"ManifestType: {kind}\nManifestVersion: 1.9.0\n"
            bundle.writestr(f"{package}{suffix}.yaml", body)
    (directory / "tailcat-easy.rb").write_text(formula, encoding="utf-8")
    (directory / "tailcat-easy.json").write_text(json.dumps(scoop, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("repo")
    parser.add_argument("tag")
    args = parser.parse_args()
    generate(args.directory, args.repo, args.tag)
