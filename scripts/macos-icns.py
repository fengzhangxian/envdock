#!/usr/bin/env python3
"""Helper utilities for macOS packaging:
1. Build a valid Apple .icns file from EnvDock's multi-resolution ICO PNG frames.
2. Zip a macOS .app bundle with proper POSIX permissions (+x on Contents/MacOS/*)
   so archives produced on Windows extract as executable macOS apps.
"""

import os
import stat
import struct
import sys
import zipfile

ICO_TO_ICNS = {
    16: b"icp4",
    32: b"icp5",
    64: b"icp6",
    128: b"ic07",
    256: b"ic08",
}


def build_icns(ico_path: str, out_icns_path: str) -> None:
    with open(ico_path, "rb") as f:
        data = f.read()
    if len(data) < 6:
        raise ValueError("Invalid ICO file")
    _reserved, img_type, count = struct.unpack_from("<HHH", data, 0)
    if img_type != 1 or count == 0:
        raise ValueError("Not a valid ICO container")

    chunks = []
    for i in range(count):
        entry_off = 6 + i * 16
        w, h, _colors, _res, _planes, _bpp, size, offset = struct.unpack_from(
            "<BBBBHHII", data, entry_off
        )
        width = 256 if w == 0 else w
        height = 256 if h == 0 else h
        if width != height or width not in ICO_TO_ICNS:
            continue
        payload = data[offset : offset + size]
        if not payload.startswith(b"\x89PNG\r\n\x1a\n"):
            continue
        tag = ICO_TO_ICNS[width]
        chunks.append(tag + struct.pack(">I", 8 + len(payload)) + payload)

    if not chunks:
        raise ValueError("No compatible PNG frames found in ICO")

    body = b"".join(chunks)
    total_len = 8 + len(body)
    os.makedirs(os.path.dirname(os.path.abspath(out_icns_path)), exist_ok=True)
    with open(out_icns_path, "wb") as f:
        f.write(b"icns" + struct.pack(">I", total_len) + body)


def zip_app_bundle(app_dir: str, out_zip_path: str) -> None:
    app_dir = os.path.abspath(app_dir)
    app_name = os.path.basename(app_dir)
    if not os.path.isdir(app_dir):
        raise ValueError(f"App bundle directory does not exist: {app_dir}")

    os.makedirs(os.path.dirname(os.path.abspath(out_zip_path)), exist_ok=True)
    with zipfile.ZipFile(out_zip_path, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=6) as zf:
        for root, dirs, files in os.walk(app_dir):
            dirs.sort()
            files.sort()
            rel_root = os.path.relpath(root, app_dir)
            arc_dir = app_name if rel_root == "." else f"{app_name}/{rel_root.replace(os.sep, '/')}"
            dir_info = zipfile.ZipInfo(arc_dir.rstrip("/") + "/")
            dir_info.create_system = 3  # Unix
            dir_info.external_attr = (stat.S_IFDIR | 0o755) << 16
            zf.writestr(dir_info, b"")

            for fname in files:
                full_path = os.path.join(root, fname)
                rel_path = os.path.relpath(full_path, app_dir).replace(os.sep, "/")
                arc_name = f"{app_name}/{rel_path}"
                is_exec = rel_path.startswith("Contents/MacOS/") or fname.endswith(".sh")
                mode = 0o755 if is_exec else 0o644
                with open(full_path, "rb") as f:
                    content = f.read()
                info = zipfile.ZipInfo(arc_name)
                info.create_system = 3  # Unix
                info.compress_type = zipfile.ZIP_DEFLATED
                info.external_attr = (stat.S_IFREG | mode) << 16
                zf.writestr(info, content)


def main() -> int:
    if len(sys.argv) < 2:
        print("Usage: macos-icns.py icns <in.ico> <out.icns> | zip <EnvDock.app> <out.zip>", file=sys.stderr)
        return 2
    cmd = sys.argv[1]
    if cmd == "icns" and len(sys.argv) == 4:
        build_icns(sys.argv[2], sys.argv[3])
        return 0
    if cmd == "zip" and len(sys.argv) == 4:
        zip_app_bundle(sys.argv[2], sys.argv[3])
        return 0
    print("Invalid arguments", file=sys.stderr)
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
