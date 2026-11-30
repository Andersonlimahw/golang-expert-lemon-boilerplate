#!/usr/bin/env bash
# Creates a persistent local KEK in the ignored .env file without printing it.
set -euo pipefail

root="$(rtk proxy git rev-parse --show-toplevel)"
cd "$root"
umask 077

if rtk proxy git ls-files --error-unmatch .env >/dev/null 2>&1; then
  echo "Refusing to write: .env is tracked by Git" >&2
  exit 1
fi
if rtk proxy git ls-files --error-unmatch .local/metrics-scrape-token >/dev/null 2>&1; then
  echo "Refusing to write: metrics scrape token is tracked by Git" >&2
  exit 1
fi

exclude="$(rtk proxy git rev-parse --git-path info/exclude)"
if ! rtk proxy git check-ignore -q .env; then
  rtk proxy python3 -c '
from pathlib import Path
import sys
p = Path(sys.argv[1])
p.parent.mkdir(parents=True, exist_ok=True)
lines = p.read_text().splitlines() if p.exists() else []
for entry in ("/.env", "/.env.local", "/.local/"):
    if entry not in lines:
        lines.append(entry)
p.write_text("\n".join(lines) + "\n")
' "$exclude"
fi

if [ ! -e .env ]; then
  rtk proxy cp .env.example .env
fi

rtk proxy mkdir -p .local
if [ -e .local/metrics-scrape-token ]; then
  rtk proxy python3 -c '
from pathlib import Path
import sys
p = Path(sys.argv[1])
if not p.is_file() or len(p.read_text().strip()) < 32:
    print(".local/metrics-scrape-token is invalid; preserving it", file=sys.stderr)
    raise SystemExit(1)
' .local/metrics-scrape-token
else
  rtk proxy openssl rand -hex 32 | rtk proxy tr -d '\n' > .local/metrics-scrape-token
fi
rtk proxy chmod 600 .local/metrics-scrape-token

set +e
rtk proxy python3 -c '
import base64
from pathlib import Path
import sys
lines = Path(sys.argv[1]).read_text().splitlines()
values = [line.partition("=")[2] for line in lines if line.startswith("LGPD_KEK_BASE64=")]
if len(values) > 1:
    print(".env has duplicate LGPD_KEK_BASE64 settings", file=sys.stderr)
    raise SystemExit(2)
if not values or not values[0].strip():
    raise SystemExit(1)
try:
    valid = len(base64.b64decode(values[0].strip(), validate=True)) == 32
except Exception:
    valid = False
if not valid:
    print(".env contains an invalid LGPD_KEK_BASE64; preserving it", file=sys.stderr)
    raise SystemExit(2)
' .env
key_status=$?
set -e
if [ "$key_status" -eq 2 ]; then
  exit 1
fi
if [ "$key_status" -eq 0 ]; then
  rtk proxy chmod 600 .env
  echo "Persistent local KEK already configured; .env preserved."
  exit 0
fi

kek="$(rtk proxy openssl rand -base64 32 | rtk proxy tr -d '\n')"
LGPD_KEK_BASE64="$kek" rtk proxy python3 -c '
import os
from pathlib import Path
import sys
p = Path(sys.argv[1])
lines = p.read_text().splitlines()
values = [i for i, line in enumerate(lines) if line.startswith("LGPD_KEK_BASE64=")]
if len(values) > 1:
    print(".env has duplicate LGPD_KEK_BASE64 settings", file=sys.stderr)
    raise SystemExit(1)
value = os.environ["LGPD_KEK_BASE64"]
if values:
    lines[values[0]] = "LGPD_KEK_BASE64=" + value
else:
    lines.append("LGPD_KEK_BASE64=" + value)
tmp = p.with_name(".env.tmp")
fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w") as f:
    f.write("\n".join(lines) + "\n")
os.replace(tmp, p)
os.chmod(p, 0o600)
' .env
unset kek
echo "Persistent local KEK created in ignored .env; its value was not displayed."
