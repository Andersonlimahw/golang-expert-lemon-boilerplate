#!/usr/bin/env python3
"""Check documentation front matter, evaluation sections, and index links."""

from pathlib import Path
import re
import sys


ROOT = Path(__file__).resolve().parents[1]
DOCS = ROOT / "docs"
REQUIRED_KEYS = ("title", "status", "updated")
LINK_RE = re.compile(r"\[[^\]]+\]\(([^)]+)\)")


def fail(message: str) -> None:
    print(f"docs validation: FAIL: {message}", file=sys.stderr)
    raise SystemExit(1)


pages = sorted(DOCS.rglob("*.md"))
if not pages:
    fail("no Markdown pages under docs/")

for page in pages:
    text = page.read_text(encoding="utf-8")
    if not text.startswith("---\n"):
        fail(f"{page.relative_to(ROOT)} is missing YAML front matter")
    front_matter = text.split("\n---\n", 1)
    if len(front_matter) != 2:
        fail(f"{page.relative_to(ROOT)} has an unterminated front matter block")
    missing = [key for key in REQUIRED_KEYS if not re.search(rf"^{key}:\s*\S", front_matter[0], re.M)]
    if missing:
        fail(f"{page.relative_to(ROOT)} is missing front matter keys: {', '.join(missing)}")
    if not re.search(r"^## Eval\s*$", text, re.M):
        fail(f"{page.relative_to(ROOT)} is missing an ## Eval section")

index = DOCS / "llms.txt"
index_text = index.read_text(encoding="utf-8")
checked_links = 0
for match in LINK_RE.finditer(index_text):
    target = match.group(1).split("#", 1)[0]
    if not target or target.startswith(("https://", "http://", "mailto:")):
        continue
    resolved = (DOCS / target).resolve()
    try:
        resolved.relative_to(DOCS.resolve())
    except ValueError:
        fail(f"docs/llms.txt points outside docs/: {target}")
    if not resolved.is_file():
        fail(f"docs/llms.txt points to missing or external local path: {target}")
    checked_links += 1

print(f"docs validation: PASS ({len(pages)} Markdown pages, {checked_links} local index links)")
