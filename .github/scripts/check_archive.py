#!/usr/bin/env python3
"""Fails unless a saved image archive loads one image, for ARCH, and holds
no other architecture's.

    check_archive.py FILE ARCH
"""
import json
import sys
import tarfile


def architectures(path):
    """The architecture docker load would give, and every image config's in the file."""
    with tarfile.open(path) as tar:
        manifest = json.load(tar.extractfile("manifest.json"))
        if len(manifest) != 1:
            sys.exit(f"{path}: {len(manifest)} images, want 1")
        loads = json.load(tar.extractfile(manifest[0]["Config"])).get("architecture")
        present = set()
        for member in tar.getmembers():
            if not member.isfile() or member.size > 1 << 20:
                continue
            try:
                blob = json.load(tar.extractfile(member))
            except (ValueError, UnicodeDecodeError):
                continue
            if isinstance(blob, dict) and "architecture" in blob and "rootfs" in blob:
                present.add(blob["architecture"])
    return loads, present


if __name__ == "__main__":
    path, arch = sys.argv[1], sys.argv[2]
    loads, present = architectures(path)
    if loads != arch or present != {arch}:
        sys.exit(f"{path}: loads {loads}, holds {sorted(present)}, want {arch} only")
    print(f"{path}: {arch} only")
