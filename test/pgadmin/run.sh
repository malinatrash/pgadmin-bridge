#!/bin/sh
# Runs the live tests through a fresh bridge against a real pgAdmin: run.sh [pgadmin version]
set -eu
cd "$(dirname "$0")/../.."
export PGADMIN_VERSION="${1:-latest}"
compose="docker compose -f test/pgadmin/compose.yml"
data=$(mktemp -d)
bridge=""
trap '[ -z "$bridge" ] || kill "$bridge"; $compose down -v >/dev/null 2>&1; rm -rf "$data"' EXIT

$compose up -d --wait

# what a person does once in the browser: sign in, connect to the server, save its password
site=http://127.0.0.1:${PGADMIN_PORT:-5050}
web() { curl -s -b "$data/jar" -c "$data/jar" "$@"; }
token=$(web "$site/login" | sed -nE 's/.*(csrfToken": |name="csrf_token" type="hidden" value=)"([^"]+)".*/\2/p' | head -1)
web -o /dev/null --data-urlencode "csrf_token=$token" -d "language=en&internal_button=Login" \
  --data-urlencode "email=admin@example.com" -d "password=only-for-tests" "$site/authenticate/login"
web -o /dev/null "$site/browser/"
token=$(web "$site/browser/js/utils.js" | sed -nE "s/.*pgAdmin\['csrf_token'\] = '([^']+)'.*/\1/p")
web -o /dev/null -w "saving the server password: %{http_code}\n" -H "X-pgA-CSRFToken: $token" -H "Referer: $site/browser/" \
  -H "Content-Type: application/json" -d '{"password": "unused", "save_password": true}' "$site/browser/server/connect/1/1"

# the preference of pgAdmin 9 that a bridge has to undo; older versions do not know it
$compose exec -T pgadmin /venv/bin/python3 - <<'PY'
import sqlite3
db = sqlite3.connect("/var/lib/pgadmin/pgadmin4.db")
known = db.execute("select id from preferences where name = 'server_cursor'").fetchone()
if known:
    db.execute("insert into user_preferences (pid, uid, value) values (?, 1, 'True')", known)
    db.commit()
print("server cursor preference:", "on" if known else "not in this version")
PY

cp test/pgadmin/config.json "$data/config.json"
go build -o "$data/pgadmin-bridge" ./cmd/pgadmin-bridge
PGADMIN_BRIDGE_DATA="$data" "$data/pgadmin-bridge" --port 5433 --web-port 8088 >"$data/log" 2>&1 &
bridge=$!

for _ in $(seq 30); do
  grep -q "User = pgAdmin server: compat/main" "$data/log" && break
  sleep 1
done

PGB_LIVE_ADDR=127.0.0.1:5433 PGB_LIVE_USER=main PGB_LIVE_DB=app PGB_LIVE_PASSWORD=only-for-tests \
  go test -tags live -run TestLive -count=1 -v ./internal/app/ || { tail -40 "$data/log"; exit 1; }
