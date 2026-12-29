"""Check the package generator with local archives for every supported CPU."""
import hashlib
import json
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[1] / "scripts" / "package_manifests.py"
REPO = "https://example.org/tailcat-easy/tailcat-easy"
TAG = "v0.3.0"


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)
        self.cmd = [sys.executable, str(SCRIPT), temp.name, REPO, TAG]

    def test_manifests(self):
        files = {}
        for arch in ("arm64", "amd64"):
            for platform in ("linux", "macos", "windows"):
                stem = f"tailcat-easy-{TAG}-{platform}-{arch}"
                if platform == "windows":
                    path = self.directory / (stem + ".zip")
                    with zipfile.ZipFile(path, "w") as z:
                        for exe in ("tailcat-easy.exe", "EasyTailcat.exe"):
                            z.writestr(f"{stem}/{exe}", arch)
                else:
                    path = self.directory / (stem + ".tar.gz")
                    with tarfile.open(path, "w:gz") as tar:
                        for exe in ("tailcat-easy", "tailcat-easy-gui"):
                            tar.addfile(tarfile.TarInfo(f"{stem}/{exe}"))
                files[platform, arch] = path

        subprocess.run(self.cmd, check=True)
        formula = (self.directory / "tailcat-easy.rb").read_text()
        scoop = json.loads((self.directory / "tailcat-easy.json").read_text())
        with zipfile.ZipFile(self.directory / "winget.zip") as bundle:
            self.assertEqual(len(bundle.namelist()), 3)
            for name in bundle.namelist():
                data = bundle.read(name).decode()
                self.assertIn('PackageVersion: "0.3.0"', data)
                self.assertIn("PackageIdentifier: TailcatEasy.EasyTailcat", data)
            winget = bundle.read("TailcatEasy.EasyTailcat.installer.yaml").decode()
        for (platform, arch), path in files.items():
            url = f"{REPO}/releases/download/{TAG}/{path.name}"
            digest = hashlib.sha256(path.read_bytes()).hexdigest()
            if platform == "windows":
                key = "64bit" if arch == "amd64" else "arm64"
                self.assertEqual(scoop["architecture"][key],
                                 dict(url=url, hash=digest, extract_dir=path.stem))
                self.assertIn(f"InstallerUrl: {url}\n    InstallerSha256: {digest.upper()}", winget)
                self.assertIn(path.stem + r"\tailcat-easy.exe", winget)
            else:
                cpu = "intel" if arch == "amd64" else "arm"
                self.assertIn(f'on_{cpu} do\n      url "{url}"\n      sha256 "{digest}"', formula)

    def test_missing_archives(self):
        result = subprocess.run(self.cmd, capture_output=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(list(self.directory.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
