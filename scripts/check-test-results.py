#!/usr/bin/env python3
"""Fail if any Go test declared in an integration test file did not pass."""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
GO_TEST = re.compile(r"^func\s+(Test[A-Za-z0-9_]*)\s*\(", re.MULTILINE)
MODULE = re.compile(r"^module\s+([^\s]+)", re.MULTILINE)


def main() -> int:
    if len(sys.argv) != 2:
        print("usage: check-test-results.py <go-test-jsonl>", file=sys.stderr)
        return 2

    module_match = MODULE.search((ROOT / "go.mod").read_text())
    if not module_match:
        print("go.mod has no module path", file=sys.stderr)
        return 2
    module = module_match.group(1)

    expected: dict[tuple[str, str], Path] = {}
    for source in sorted(ROOT.rglob("*_integration_test.go")):
        # Mirror `go test ./...`: it skips directories starting with "." or
        # "_" (such as .worktrees/ checkouts), plus testdata and vendor.
        parts = source.parent.relative_to(ROOT).parts
        if any(part.startswith((".", "_")) or part in {"testdata", "vendor"} for part in parts):
            continue
        relative = source.parent.relative_to(ROOT).as_posix()
        package = module if relative == "." else f"{module}/{relative}"
        for name in GO_TEST.findall(source.read_text()):
            if name != "TestMain":
                expected[(package, name)] = source

    observed: dict[tuple[str, str], str] = {}
    with Path(sys.argv[1]).open() as stream:
        for line in stream:
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                continue
            if event.get("Test") and event.get("Action") in {"pass", "skip", "fail"}:
                observed[(event.get("Package", ""), event["Test"].split("/", 1)[0])] = event["Action"]

    if not expected:
        print("FAIL: no integration tests were found", file=sys.stderr)
        return 1

    missing, skipped, failed = [], [], []
    for key, source in sorted(expected.items()):
        action = observed.get(key)
        item = f"{source.relative_to(ROOT)}: {key[1]}"
        if action is None:
            missing.append(item)
        elif action == "skip":
            skipped.append(item)
        elif action != "pass":
            failed.append(f"{item} ({action})")

    if missing or skipped or failed:
        for label, items in (("missing", missing), ("skipped", skipped), ("failed", failed)):
            for item in items:
                print(f"{label}: {item}", file=sys.stderr)
        passed = len(expected) - len(missing) - len(skipped) - len(failed)
        print(f"FAIL integration test audit: {passed}/{len(expected)} passed", file=sys.stderr)
        return 1

    packages = {package for package, _ in expected}
    print(f"PASS integration test audit: {len(expected)} tests passed across {len(packages)} packages")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
