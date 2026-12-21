#!/usr/bin/env bash
# Behavioral tests for deploy/nas/entrypoint.sh using a mock opencloud binary.
# Usage (from the repo root): ./deploy/nas/test_entrypoint.sh
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
ENTRYPOINT="$REPO_ROOT/deploy/nas/entrypoint.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
PASS=0
FAIL=0

ok()  { echo "✅ PASS: $1"; PASS=$((PASS + 1)); }
bad() { echo "❌ FAIL: $1 — $2"; FAIL=$((FAIL + 1)); }

# Mock opencloud: records argv and "creates" the config file on init.
MOCK_BIN="$TMP/bin"
mkdir -p "$MOCK_BIN"
cat > "$MOCK_BIN/opencloud" <<'MOCK'
#!/bin/sh
echo "$@" >> "${MOCK_LOG:?}/calls.log"
if [ "${1:-}" = "init" ]; then
    cfg=""; prev=""
    for a in "$@"; do
        if [ "$prev" = "--config-path" ]; then cfg="$a"; fi
        prev="$a"
    done
    mkdir -p "$cfg" 2>/dev/null || true
    : > "$cfg/opencloud.yaml" 2>/dev/null || true
fi
if [ -n "${MOCK_DUMP_ENV:-}" ]; then
    env | grep -E '^(STORAGE_USERS_DRIVER|STORAGE_USERS_POSIX_PERSONAL_SPACE_PATH_TEMPLATE|STORAGE_USERS_POSIX_GENERAL_SPACE_PATH_TEMPLATE|STORAGE_USERS_POSIX_WATCH_FS|STORAGE_USERS_POSIX_WATCH_TYPE|STORAGE_USERS_POSIX_SCAN_FS|PROXY_HTTP_ADDR|PROXY_TLS|HOME_INTERNAL_URL|HOME_OIDC_JWKS_URL|OC_CONFIG_DIR|OC_BASE_DATA_PATH)=' | sort > "$MOCK_LOG/env.txt"
fi
MOCK
chmod +x "$MOCK_BIN/opencloud"

run_ep() { # run_ep <logdir> [VAR=val ...] -- env assignments then fixed args
    local log="$1"; shift
    mkdir -p "$log"
    env -i PATH="$MOCK_BIN:/usr/bin:/bin" MOCK_LOG="$log" HOME="$TMP" OPENCLOUD_BIN="$MOCK_BIN/opencloud" "$@" sh "$ENTRYPOINT" server
}

calls_of() { tr '\n' '|' < "$1/calls.log" 2>/dev/null; }

# 1. Standalone mode: no /app-data on this host, no NOMIDO_HOME_ID -> /data defaults, no home env.
[ -d /app-data ] && { echo "SKIP: /app-data exists on this host"; exit 1; }
L="$TMP/l1"
run_ep "$L" MOCK_DUMP_ENV=1
ENV_OUT="$(cat "$L/env.txt" 2>/dev/null)"
EXPECTED="OC_BASE_DATA_PATH=/data/storage
OC_CONFIG_DIR=/data/config"
if [ "$ENV_OUT" = "$EXPECTED" ] && [ "$(calls_of "$L")" = "init --insecure true --quiet --config-path /data/config|server|" ]; then
    ok "standalone mode: /data paths, init on first boot, exec server"
else
    bad "standalone mode: /data paths, init on first boot, exec server" "env=$ENV_OUT calls=$(calls_of "$L")"
fi

# 2. Existing config: no init, straight exec.
L="$TMP/l2"; mkdir -p "$TMP/cfg2"; touch "$TMP/cfg2/opencloud.yaml"
run_ep "$L" OC_CONFIG_DIR="$TMP/cfg2" OC_BASE_DATA_PATH="$TMP/st2"
[ "$(calls_of "$L")" = "server|" ] && ok "existing config skips init" || bad "existing config skips init" "calls=$(calls_of "$L")"

# 3. Home mode (NOMIDO_HOME_ID set): /app-data paths selected, safe defaults exported, init then exec.
L="$TMP/l3"
run_ep "$L" MOCK_DUMP_ENV=1 NOMIDO_HOME_ID=home-1
ENV_OUT="$(cat "$L/env.txt" 2>/dev/null)"
EXPECTED="HOME_INTERNAL_URL=http://home:7781
HOME_OIDC_JWKS_URL=http://home:7780/oidc/jwks.json
OC_BASE_DATA_PATH=/app-data/storage
OC_CONFIG_DIR=/app-data/config
PROXY_HTTP_ADDR=0.0.0.0:8090
PROXY_TLS=false
STORAGE_USERS_DRIVER=posix
STORAGE_USERS_POSIX_GENERAL_SPACE_PATH_TEMPLATE=shared/workspaces/{{.SpaceId}}
STORAGE_USERS_POSIX_PERSONAL_SPACE_PATH_TEMPLATE=homes/{{.User.Id.OpaqueId}}
STORAGE_USERS_POSIX_SCAN_FS=true
STORAGE_USERS_POSIX_WATCH_FS=true
STORAGE_USERS_POSIX_WATCH_TYPE=inotifywait"
if [ "$ENV_OUT" = "$EXPECTED" ] && [ "$(calls_of "$L")" = "init --insecure true --quiet --config-path /app-data/config|server|" ]; then
    ok "home mode: /app-data paths, safe defaults, init, exec"
else
    bad "home mode: /app-data paths, safe defaults, init, exec" "env=$ENV_OUT calls=$(calls_of "$L")"
fi

# 4. Explicit env wins over home defaults.
L="$TMP/l4"; mkdir -p "$TMP/cfg4"; touch "$TMP/cfg4/opencloud.yaml"
run_ep "$L" MOCK_DUMP_ENV=1 NOMIDO_HOME_ID=home-9 OC_CONFIG_DIR="$TMP/cfg4" OC_BASE_DATA_PATH="$TMP/st4" \
    HOME_INTERNAL_URL=http://home.internal:9999 PROXY_TLS=true STORAGE_USERS_DRIVER=other
ENV_OUT="$(grep -E '^(HOME_INTERNAL_URL|PROXY_TLS|STORAGE_USERS_DRIVER)=' "$L/env.txt")"
EXPECTED="HOME_INTERNAL_URL=http://home.internal:9999
PROXY_TLS=true
STORAGE_USERS_DRIVER=other"
[ "$ENV_OUT" = "$EXPECTED" ] && ok "explicit env overrides home defaults" || bad "explicit env overrides home defaults" "got: $ENV_OUT"

# 4b. Explicit STORAGE_USERS_POSIX_* env wins over the F-10 home defaults (C-3 templates).
L="$TMP/l4b"; mkdir -p "$TMP/cfg4b"; touch "$TMP/cfg4b/opencloud.yaml"
run_ep "$L" MOCK_DUMP_ENV=1 NOMIDO_HOME_ID=home-9 OC_CONFIG_DIR="$TMP/cfg4b" OC_BASE_DATA_PATH="$TMP/st4b" \
    STORAGE_USERS_POSIX_PERSONAL_SPACE_PATH_TEMPLATE='custom/{{.User.Id.OpaqueId}}' \
    STORAGE_USERS_POSIX_GENERAL_SPACE_PATH_TEMPLATE='custom/{{.SpaceId}}' \
    STORAGE_USERS_POSIX_WATCH_FS=false STORAGE_USERS_POSIX_WATCH_TYPE=fanotify STORAGE_USERS_POSIX_SCAN_FS=false
ENV_OUT="$(grep -E '^STORAGE_USERS_POSIX_' "$L/env.txt")"
EXPECTED="STORAGE_USERS_POSIX_GENERAL_SPACE_PATH_TEMPLATE=custom/{{.SpaceId}}
STORAGE_USERS_POSIX_PERSONAL_SPACE_PATH_TEMPLATE=custom/{{.User.Id.OpaqueId}}
STORAGE_USERS_POSIX_SCAN_FS=false
STORAGE_USERS_POSIX_WATCH_FS=false
STORAGE_USERS_POSIX_WATCH_TYPE=fanotify"
[ "$ENV_OUT" = "$EXPECTED" ] && ok "explicit env overrides STORAGE_USERS_POSIX_* defaults" || bad "explicit env overrides STORAGE_USERS_POSIX_* defaults" "got: $ENV_OUT"

# 5. Structural: entrypoint prefers /app-data when the directory exists.
grep -q '\[ -d /app-data \]' "$ENTRYPOINT" && ok "entrypoint checks /app-data presence" || bad "entrypoint checks /app-data presence" "pattern missing"

echo "──────────────"
echo "Passed: $PASS  Failed: $FAIL"
[[ "$FAIL" -eq 0 ]]
