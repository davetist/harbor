#!/usr/bin/env python3
"""Build a standalone runner with an architecture-matched pair of LMDB tools."""
import hashlib
import io
import os
import pathlib
import platform
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[1]
# OpenLDAP LMDB 0.9.36. Verify cached inputs too, before parsing or compiling.
REV = "028f61b6832032174f893484719ed4848d8d60db"
SHA256 = "aebe35eee247b1204ad5befaeeb5f6fe1ba084e5d02834920cc528ab7e19c692"
SOURCES = ("lmdb.h", "midl.h", "midl.c", "mdb.c", "mdb_copy.c", "mdb_dump.c")


def sources(cache, work):
    if cache.exists():
        data = cache.read_bytes()
    else:
        with urllib.request.urlopen(f"https://codeload.github.com/LMDB/lmdb/tar.gz/{REV}", timeout=60) as response:
            data = response.read(2 << 20)
    if hashlib.sha256(data).hexdigest() != SHA256:
        raise ValueError("LMDB source checksum mismatch")
    if not cache.exists():
        cache.write_bytes(data)
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
        for name in (*SOURCES, "COPYRIGHT", "LICENSE", "mdb_load.c"):
            member = archive.getmember(f"lmdb-{REV}/libraries/liblmdb/{name}")
            if not member.isfile():
                raise ValueError("Expected regular LMDB source file")
            (work / name).write_bytes(archive.extractfile(member).read())


def write_notices(work, system, notices):
    license_text = "\n--- LMDB 0.9.36 ---\n" + (work / "COPYRIGHT").read_text() + (work / "LICENSE").read_text()
    # The individual source headers also contain the original btree notice.
    for name in SOURCES:
        text = (work / name).read_text()
        start = text.index("Copyright")
        license_text += f"\n--- {name} ---\n" + text[start:text.index("*/", start)] + "\n"
    if system == "linux":
        compiler = shutil.which("zig")
        if not compiler:
            raise SystemExit("Install the official Zig 0.15.2 distribution to build Linux installers")
        zig = pathlib.Path(compiler).resolve().parent
        license_text += "\n--- musl ---\n" + (zig / "lib/libc/musl/COPYRIGHT").read_text()
        license_text += "\n--- Zig ---\n" + (zig / "LICENSE").read_text()
    pathlib.Path(notices).write_text((ROOT / "dist/THIRD_PARTY_NOTICES.txt").read_text() + license_text)


def build(notices, go, *args):
    system, arch = os.environ["GOOS"], os.environ["GOARCH"]
    cpu = {"amd64": "x86_64", "arm64": "aarch64"}[arch]
    if system == "darwin":
        cc = ["xcrun", "clang", "-arch", "arm64" if arch == "arm64" else cpu, "-mmacosx-version-min=13.0"]
    elif system == "linux":
        cc = ["zig", "cc", "-target", cpu + "-linux-musl", "-static", "-s"]
    else:
        raise ValueError("Unsupported LMDB target")
    cache = ROOT / ".tools"
    cache.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=cache) as tmp:
        work = pathlib.Path(tmp)
        sources(cache / f"lmdb-{REV}.tar.gz", work)
        write_notices(work, system, notices)

        # Use an exclusive directory so concurrent builds cannot mix targets.
        assets = ROOT / "internal/database/dist"
        assets.mkdir()
        try:
            for name in ("mdb_copy", "mdb_dump"):
                binary = assets / name
                subprocess.run(cc + ["-O2", "-pthread", "mdb.c", "midl.c", name + ".c", "-o", binary],
                               cwd=work, check=True)
                if system == "darwin":
                    subprocess.run(["codesign", "--force", "--sign", "-", binary], check=True)
            if system == platform.system().lower() and platform.machine() in (arch, cpu):
                subprocess.run(cc + ["-O2", "-pthread", "mdb.c", "midl.c", "mdb_load.c", "-o", "mdb_load"],
                               cwd=work, check=True)
                shutil.copy2(assets / "mdb_dump", work / "mdb_dump")
                subprocess.run([go, "test", "-tags=harbor_lmdb", "-count=1", "-run", "^TestBundledCompact$", "./internal/jobs"],
                               cwd=ROOT, env=dict(os.environ, HARBOR_LMDB_FIXTURES=str(work)), umask=0o077, check=True)
            subprocess.run([go, "build", "-tags=harbor_lmdb", *args], cwd=ROOT, check=True)
        finally:
            shutil.rmtree(assets)


if __name__ == "__main__":
    build(*sys.argv[1:])
