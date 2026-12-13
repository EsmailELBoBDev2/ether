#!/usr/bin/env python3
"""Build/check an Ether .etherpkg using the package's file-tree digest."""
import argparse
import hashlib
import pathlib
import sys
import zipfile

ROOT = pathlib.Path(__file__).resolve().parent
DIGEST_FILE = "digest"

def content_files():
    return {
        p.relative_to(ROOT).as_posix(): p.read_bytes()
        for p in ROOT.rglob("*")
        if p.is_file() and p.relative_to(ROOT).as_posix() != DIGEST_FILE
        and "__pycache__" not in p.parts and p.relative_to(ROOT).parts[0] not in (".git",)
    }

def tree_digest(files):
    rows = [f"{name}={hashlib.sha256(files[name]).hexdigest()}" for name in sorted(files)]
    return hashlib.sha256("\n".join(rows).encode("utf-8")).hexdigest()

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--check", action="store_true", help="verify the digest file without writing")
    parser.add_argument("--output", help="output .etherpkg path; defaults to /tmp/community.parentsguide-<version>.etherpkg")
    args = parser.parse_args()
    import shutil, json
    shutil.copyfile(ROOT / "src" / "plugin.js", ROOT / "dist" / "plugin.js")
    version = json.loads((ROOT / "manifest.json").read_text())["version"]
    files = content_files()
    actual = tree_digest(files)
    digest_path = ROOT / DIGEST_FILE
    if args.check:
        expected = digest_path.read_text(encoding="utf-8").strip() if digest_path.exists() else ""
        if expected != actual:
            print(f"digest mismatch: expected={expected or '(missing)'} actual={actual}", file=sys.stderr)
            return 1
        print(f"digest OK: {actual}")
        return 0
    digest_path.write_text(actual + "\n", encoding="utf-8")
    files[DIGEST_FILE] = digest_path.read_bytes()
    output = pathlib.Path(args.output) if args.output else pathlib.Path("/tmp") / f"community.parentsguide-{version}.etherpkg"
    output.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(output, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
        for name in sorted(files):
            archive.writestr(name, files[name])
    print(f"wrote {output}")
    print(f"digest {actual}")
    return 0

if __name__ == "__main__":
    raise SystemExit(main())
