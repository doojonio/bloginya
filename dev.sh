#!/usr/bin/env bash
# Starts the backend (morbo, live reload), the frontend (ng serve) and the backups service (go run).
# Postgres/Redis are NOT started here: docker compose -f docker-compose.dev.yml up -d
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
[ -d "$HOME/perl5/bin" ] && PATH="$HOME/perl5/bin:$PATH"

trap 'trap - INT TERM EXIT; kill 0 2>/dev/null || true' INT TERM EXIT

# Run from back/ (log4perl.conf path is relative). Watch only source dirs,
# otherwise every upload into public/drive would restart the server.
(
  cd "$ROOT/back"
  MOJO_MODE=development exec carmel exec morbo -l http://127.0.0.1:3000 \
    -w lib -w script -w db -w log4perl.conf -w bloginya.development.yml \
    script/bloginya
) 2>&1 | sed -u 's/^/[back]  /' &

(
  cd "$ROOT/front"
  exec npx ng serve
) 2>&1 | sed -u 's/^/[front] /' &

(
  cd "$ROOT/backups"
  exec go run .
) 2>&1 | sed -u 's/^/[backups] /' &

wait -n
