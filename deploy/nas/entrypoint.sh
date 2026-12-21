#!/bin/sh
# Nomidocloud File container entrypoint.
# Home runtime: when /app-data is present (or NOMIDO_HOME_ID is set), keep config and
# storage on the writable /app-data volume so the root filesystem can stay read-only.
# Standalone compose keeps the image defaults (/data).
set -eu

OPENCLOUD_BIN="${OPENCLOUD_BIN:-/usr/bin/opencloud}"
DATA_ROOT=/data
if [ -d /app-data ] || [ -n "${NOMIDO_HOME_ID:-}" ]; then
    DATA_ROOT=/app-data
fi

export OC_CONFIG_DIR="${OC_CONFIG_DIR:-$DATA_ROOT/config}"
export OC_BASE_DATA_PATH="${OC_BASE_DATA_PATH:-$DATA_ROOT/storage}"

if [ -n "${NOMIDO_HOME_ID:-}" ]; then
    # Home-mode safe defaults; explicit env always wins.
    export STORAGE_USERS_DRIVER="${STORAGE_USERS_DRIVER:-posix}"
    # F-10 unified layout (C-3): personal homes/<user_uuid>, shared workspaces on the default location.
    # (Defaults live in variables because the templates end in "}}" which would break ${VAR:-...} inline.)
    _posix_personal_default='homes/{{.User.Id.OpaqueId}}'
    _posix_general_default='shared/workspaces/{{.SpaceId}}'
    export STORAGE_USERS_POSIX_PERSONAL_SPACE_PATH_TEMPLATE="${STORAGE_USERS_POSIX_PERSONAL_SPACE_PATH_TEMPLATE:-$_posix_personal_default}"
    export STORAGE_USERS_POSIX_GENERAL_SPACE_PATH_TEMPLATE="${STORAGE_USERS_POSIX_GENERAL_SPACE_PATH_TEMPLATE:-$_posix_general_default}"
    unset _posix_personal_default _posix_general_default
    export STORAGE_USERS_POSIX_WATCH_FS="${STORAGE_USERS_POSIX_WATCH_FS:-true}"
    export STORAGE_USERS_POSIX_WATCH_TYPE="${STORAGE_USERS_POSIX_WATCH_TYPE:-inotifywait}"
    export STORAGE_USERS_POSIX_SCAN_FS="${STORAGE_USERS_POSIX_SCAN_FS:-true}"
    export PROXY_HTTP_ADDR="${PROXY_HTTP_ADDR:-0.0.0.0:8090}"
    export PROXY_TLS="${PROXY_TLS:-false}"
    export HOME_INTERNAL_URL="${HOME_INTERNAL_URL:-http://home:7781}"
    export HOME_OIDC_JWKS_URL="${HOME_OIDC_JWKS_URL:-http://home:7780/oidc/jwks.json}"
fi

mkdir -p "$OC_CONFIG_DIR" "$OC_BASE_DATA_PATH" 2>/dev/null || true

# First boot in a fresh volume: generate the config non-interactively.
if [ ! -f "$OC_CONFIG_DIR/opencloud.yaml" ]; then
    if [ -z "${ADMIN_PASSWORD:-}" ]; then
        ADMIN_PASSWORD="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
        export ADMIN_PASSWORD
    fi
    "$OPENCLOUD_BIN" init --insecure true --quiet --config-path "$OC_CONFIG_DIR" || true
fi

exec "$OPENCLOUD_BIN" "$@"
