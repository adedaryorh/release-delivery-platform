#!/usr/bin/env python3
"""Generate a Compose environment without printing secrets."""
import base64
import json
import os
from pathlib import Path
import secrets

root = Path(__file__).resolve().parents[1]
path = root / ".env"
if path.exists():
    raise SystemExit(".env already exists; no credentials were overwritten")

users = [
    {
        "id": role,
        "token": secrets.token_urlsafe(36),
        "role": role,
        "environments": ["development", "staging", "production"],
    }
    for role in ("admin", "developer", "reviewer")
]
values = {
    "POSTGRES_PASSWORD": secrets.token_hex(24),
    "ENCRYPTION_KEY": base64.b64encode(secrets.token_bytes(32)).decode(),
    "API_IDENTITIES": json.dumps(users, separators=(",", ":")),
    "GITHUB_WEBHOOK_SECRET": secrets.token_urlsafe(36),
    "GITLAB_WEBHOOK_TOKEN": secrets.token_urlsafe(36),
    "AI_SERVICE_TOKEN": secrets.token_urlsafe(36),
}
template = (root / ".env.example").read_text()
lines = []
for line in template.splitlines():
    name, _, _ = line.partition("=")
    lines.append(f"{name}='{values[name]}'" if name in values else line)

fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
with os.fdopen(fd, "w") as env:
    env.write("\n".join(lines) + "\n")

print("Created .env with unique local credentials. Open it privately to copy a dashboard token. Production is disabled.")
