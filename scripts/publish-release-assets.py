#!/usr/bin/env python3
"""Idempotent, race-safe GitHub Release publisher for independent platform pipelines.

Designed so Windows and macOS release workflows can run completely independently
and asynchronously for the same tag without blocking or overwriting each other's
assets or SHA-256 checksums.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import random
import re
import subprocess
import sys
import tempfile
import time
from pathlib import Path

PLATFORM_ORDER = ("windows", "macos")
RE_SHA_LINE = re.compile(r"^\s*-\s+([^:\s]+)\s*:\s*([0-9a-fA-F]{64})\s*$")


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest().lower()


def platform_markers(platform: str) -> tuple[str, str]:
    return (f"<!-- sha256:{platform}:start -->", f"<!-- sha256:{platform}:end -->")


def render_platform_block(platform: str, entries: list[tuple[str, str]]) -> str:
    start, end = platform_markers(platform)
    lines = [start]
    for name, digest in entries:
        lines.append(f"- {name} : {digest}")
    lines.append(end)
    return "\n".join(lines)


def run_git(args: list[str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["git", *args],
        text=True,
        encoding="utf-8",
        errors="replace",
        capture_output=True,
        check=False,
    )


def extract_git_tag_notes(tag: str) -> str:
    """Return multi-line release notes from an annotated git tag if present."""
    res = run_git(["tag", "-l", "--format=%(contents)", tag])
    if res.returncode != 0:
        return ""
    raw = res.stdout.replace("\r\n", "\n").strip()
    if not raw:
        return ""
    lines = raw.splitlines()
    first = lines[0].strip()
    # Ignore bare default tag titles like "EnvDock v0.6.5" with no body.
    if re.fullmatch(r"(?:EnvDock\s+)?v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?", first, re.IGNORECASE):
        body = "\n".join(lines[1:]).strip()
        return body
    return raw


def extract_git_commit_notes(tag: str) -> str:
    """Build a markdown changelog from git commits between the previous v* tag and tag."""
    prev = run_git(["describe", "--tags", "--abbrev=0", "--match", "v*", f"{tag}^"])
    rev_range = f"{prev.stdout.strip()}..{tag}" if prev.returncode == 0 and prev.stdout.strip() else f"{tag}~10..{tag}"
    res = run_git(["log", "--no-merges", "--format=%s%x1f%b%x1e", rev_range])
    if res.returncode != 0 or not res.stdout.strip():
        return ""
    bullets: list[str] = []
    for entry in res.stdout.split("\x1e"):
        entry = entry.strip()
        if not entry:
            continue
        parts = entry.split("\x1f", 1)
        subject = parts[0].strip()
        body = parts[1].strip() if len(parts) > 1 else ""
        if not subject:
            continue
        subject = re.sub(r"^Release\s+v?\d+\.\d+\.\d+[^:：]*[:：]\s*", "", subject, flags=re.IGNORECASE).strip()
        if subject:
            bullets.append(f"- {subject}")
        for line in body.splitlines():
            s = line.strip()
            if s.startswith(("- ", "* ")):
                bullets.append(f"  {s}")
    if not bullets:
        return ""
    return "### 更新内容\n" + "\n".join(bullets)


def fetch_generated_changelog(repo: str, tag: str) -> str:
    tag_notes = extract_git_tag_notes(tag)
    if tag_notes:
        return tag_notes
    commit_notes = extract_git_commit_notes(tag)
    if commit_notes:
        return commit_notes
    res = run_gh(
        ["api", f"repos/{repo}/releases/generate-notes", "-f", f"tag_name={tag}", "--jq", ".body"],
        check=False,
    )
    if res.returncode != 0:
        return ""
    return res.stdout.strip()


def build_initial_body(tag: str, changelog: str = "") -> str:
    version = tag.lstrip("vV")
    win_start, win_end = platform_markers("windows")
    mac_start, mac_end = platform_markers("macos")
    parts = [f"## EnvDock v{version}"]
    if changelog:
        parts.append(changelog)
    parts.append(
        "### 安装与更新\n"
        f"- **Windows**：已装 v0.4.0+ 可直接在「关于 → 检查更新」一键升级；新装请下载 "
        f"`EnvDock-v{version}-windows-amd64-setup.exe`（ARM64 设备选 `arm64`）。\n"
        f"- **macOS**：Apple Silicon 下载 `EnvDock-v{version}-darwin-arm64.zip`（或 `.dmg`），"
        f"Intel Mac 下载 `EnvDock-v{version}-darwin-amd64.zip`（或 `.dmg`）。"
    )
    parts.append(f"### SHA-256 校验值\n{win_start}\n{win_end}\n{mac_start}\n{mac_end}")
    return "\n\n".join(parts) + "\n"


def merge_release_body(existing_body: str, tag: str, platform: str, entries: list[tuple[str, str]]) -> str:
    body = existing_body.replace("\r\n", "\n") if existing_body else build_initial_body(tag)
    block = render_platform_block(platform, entries)
    start, end = platform_markers(platform)

    pattern = re.compile(re.escape(start) + r".*?" + re.escape(end), re.DOTALL)
    if pattern.search(body):
        return pattern.sub(lambda _: block, body, count=1)

    if "### SHA-256 校验值" in body:
        if not body.endswith("\n"):
            body += "\n"
        return body + block + "\n"

    if body and not body.endswith("\n"):
        body += "\n"
    if body:
        body += "\n"
    return body + "### SHA-256 校验值\n" + block + "\n"


def extract_all_checksums(body: str) -> list[tuple[str, str]]:
    seen: dict[str, str] = {}
    order: list[str] = []
    for line in body.replace("\r\n", "\n").splitlines():
        m = RE_SHA_LINE.match(line)
        if not m:
            continue
        name, digest = m.group(1), m.group(2).lower()
        if name not in seen:
            order.append(name)
        seen[name] = digest
    return [(name, seen[name]) for name in order]


def run_gh(args: list[str], *, check: bool = True) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["gh", *args],
        text=True,
        encoding="utf-8",
        capture_output=True,
        check=check,
    )


def ensure_release_exists(repo: str, tag: str, title: str, notes_file: Path | None) -> None:
    view = run_gh(["release", "view", tag, "--repo", repo, "--json", "tagName"], check=False)
    if view.returncode == 0:
        return

    if notes_file and notes_file.is_file():
        body_text = notes_file.read_text(encoding="utf-8")
    else:
        body_text = build_initial_body(tag, fetch_generated_changelog(repo, tag))
    with tempfile.NamedTemporaryFile("w", suffix=".md", encoding="utf-8", delete=False) as tmp:
        tmp.write(body_text)
        tmp_path = Path(tmp.name)

    try:
        cmd = [
            "release",
            "create",
            tag,
            "--repo",
            repo,
            "--title",
            title,
            "--notes-file",
            str(tmp_path),
        ]
        res = run_gh(cmd, check=False)
        if res.returncode != 0:
            # Another platform job may have created the release concurrently; verify.
            verify = run_gh(["release", "view", tag, "--repo", repo, "--json", "tagName"], check=False)
            if verify.returncode != 0:
                raise RuntimeError(f"gh release create failed: {res.stderr.strip() or res.stdout.strip()}")
    finally:
        tmp_path.unlink(missing_ok=True)


def get_release_body(repo: str, tag: str) -> str:
    res = run_gh(["release", "view", tag, "--repo", repo, "--json", "body"])
    data = json.loads(res.stdout or "{}")
    return str(data.get("body") or "")


def update_release_body_safely(
    repo: str,
    tag: str,
    platform: str,
    entries: list[tuple[str, str]],
    max_attempts: int = 5,
) -> str:
    expected_block = render_platform_block(platform, entries)
    for attempt in range(1, max_attempts + 1):
        current = get_release_body(repo, tag)
        merged = merge_release_body(current, tag, platform, entries)
        with tempfile.NamedTemporaryFile("w", suffix=".md", encoding="utf-8", delete=False) as tmp:
            tmp.write(merged)
            tmp_path = Path(tmp.name)
        try:
            run_gh(["release", "edit", tag, "--repo", repo, "--notes-file", str(tmp_path)])
        finally:
            tmp_path.unlink(missing_ok=True)

        # Read back after a brief jitter to verify our block was not overwritten by a concurrent job.
        time.sleep(random.uniform(0.6, 1.5))
        confirmed = get_release_body(repo, tag)
        if expected_block in confirmed.replace("\r\n", "\n"):
            return confirmed
        if attempt < max_attempts:
            time.sleep(random.uniform(1.0, 2.5))
    raise RuntimeError(f"Failed to persist {platform} SHA-256 block into release {tag} after {max_attempts} attempts")


def main() -> int:
    parser = argparse.ArgumentParser(description="Upload platform assets and safely merge SHA-256 into a GitHub Release.")
    parser.add_argument("--repo", required=True, help="GitHub repository in owner/name format")
    parser.add_argument("--tag", required=True, help="Release tag, e.g. v0.5.6")
    parser.add_argument("--platform", required=True, choices=PLATFORM_ORDER, help="Platform publishing these assets")
    parser.add_argument("--title", default="", help="Optional release title (defaults to 'EnvDock <tag>')")
    parser.add_argument("--notes-file", default="", help="Optional release notes template file used only when creating a new release")
    parser.add_argument("assets", nargs="+", help="Artifact file paths to upload")
    args = parser.parse_args()

    asset_paths = [Path(p).resolve() for p in args.assets]
    for p in asset_paths:
        if not p.is_file():
            raise FileNotFoundError(f"Missing release asset: {p}")

    title = args.title.strip() or f"EnvDock {args.tag}"
    notes_file = Path(args.notes_file) if args.notes_file else None

    entries = [(p.name, sha256_file(p)) for p in asset_paths]

    ensure_release_exists(args.repo, args.tag, title, notes_file)

    with tempfile.TemporaryDirectory(prefix=f"envdock-sums-{args.platform}-") as tmpdir:
        plat_sums = Path(tmpdir) / f"SHA256SUMS-{args.platform}.txt"
        plat_sums.write_text(
            "".join(f"{digest}  {name}\n" for name, digest in entries),
            encoding="utf-8",
            newline="\n",
        )

        upload_files = [str(p) for p in asset_paths] + [str(plat_sums)]
        run_gh(["release", "upload", args.tag, "--repo", args.repo, "--clobber", *upload_files])

        final_body = update_release_body_safely(args.repo, args.tag, args.platform, entries)

        all_entries = extract_all_checksums(final_body)
        if all_entries:
            combined_sums = Path(tmpdir) / "SHA256SUMS.txt"
            combined_sums.write_text(
                "".join(f"{digest}  {name}\n" for name, digest in all_entries),
                encoding="utf-8",
                newline="\n",
            )
            run_gh(["release", "upload", args.tag, "--repo", args.repo, "--clobber", str(combined_sums)])

    print(f"Published {len(entries)} {args.platform} asset(s) to {args.repo}@{args.tag}:")
    for name, digest in entries:
        print(f"  - {name} : {digest}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
