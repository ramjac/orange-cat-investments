#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# Orange Cat Investments (OCI) - Markdown Relative Link Integrity Checker (7.61)
# ==============================================================================
# Verifies all local relative markdown links across README.md and docs/**/*.md.
# Skips fenced code blocks, external URLs (http/https/mailto), file:// URIs,
# and pure in-page #anchor links; strips #fragment anchors before resolving paths.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${REPO_ROOT}"

python3 - <<'PY'
import glob
import os
import re
import sys

files = ["README.md"] + sorted(glob.glob("docs/**/*.md", recursive=True))
checked_links = 0
broken = []

link_re = re.compile(r"!?\[[^\]]*\]\(([^)]+)\)")

for path in files:
    base_dir = os.path.dirname(path) or "."
    in_fence = False
    with open(path, "r", encoding="utf-8") as fh:
        for line_no, line in enumerate(fh, 1):
            stripped = line.lstrip()
            if stripped.startswith("```"):
                in_fence = not in_fence
                continue
            if in_fence:
                continue
            for match in link_re.finditer(line):
                raw_target = match.group(1).strip()
                if not raw_target:
                    continue
                target = raw_target.split()[0].strip("<>")
                if target.startswith(("http://", "https://", "mailto:", "#", "file://")):
                    continue
                rel_path = target.split("#", 1)[0]
                if not rel_path:
                    continue
                checked_links += 1
                resolved = os.path.normpath(os.path.join(base_dir, rel_path))
                if not os.path.exists(resolved):
                    broken.append((path, line_no, target, resolved))

print(f"Checked {checked_links} local markdown links across {len(files)} files.")
if broken:
    for path, line_no, target, resolved in broken:
        print(f"BROKEN LINK: {path}:{line_no}: ({target}) -> {resolved} does not exist", file=sys.stderr)
    sys.exit(1)
print("All local markdown links resolved cleanly.")
PY
