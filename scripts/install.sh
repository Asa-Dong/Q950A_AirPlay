#!/usr/bin/env bash
set -euo pipefail

APP_ID="q950a-airplay-output"
SERVICE_NAME="${APP_ID}.service"
EXTENSION_UUID="q950a-airplay-output@local"

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
BUILD_DIR="$(mktemp -d "${TMPDIR:-/tmp}/${APP_ID}.install.XXXXXX")"
BIN_DIR="${HOME}/.local/bin"
BIN_PATH="${BIN_DIR}/${APP_ID}"
SYSTEMD_USER_DIR="${XDG_CONFIG_HOME:-${HOME}/.config}/systemd/user"
SERVICE_SRC="${ROOT_DIR}/scripts/${SERVICE_NAME}"
SERVICE_DST="${SYSTEMD_USER_DIR}/${SERVICE_NAME}"
EXTENSION_SRC="${ROOT_DIR}/extension"
EXTENSION_DST="${XDG_DATA_HOME:-${HOME}/.local/share}/gnome-shell/extensions/${EXTENSION_UUID}"

info() {
    printf '==> %s\n' "$*"
}

warn() {
    printf 'warning: %s\n' "$*" >&2
}

need() {
    if ! command -v "$1" >/dev/null 2>&1; then
        printf 'error: required command not found: %s\n' "$1" >&2
        exit 1
    fi
}

set_binary_capability() {
    if ! command -v setcap >/dev/null 2>&1; then
        warn "setcap not found; run with a package that provides libcap tools, then grant cap_net_bind_service to ${BIN_PATH}"
        return
    fi
    if setcap cap_net_bind_service=+ep "${BIN_PATH}" 2>/dev/null; then
        return
    fi
    if command -v sudo >/dev/null 2>&1; then
        sudo setcap cap_net_bind_service=+ep "${BIN_PATH}"
        return
    fi
    warn "could not set cap_net_bind_service on ${BIN_PATH}; AirPlay PTP ports 319/320 may fail"
}

need go
need install
need systemctl

trap 'rm -rf "${BUILD_DIR}"' EXIT

info "building ${APP_ID}"
(
    cd "${ROOT_DIR}"
    go build -o "${BUILD_DIR}/${APP_ID}" ./cmd/q950a-airplay-output
)

info "installing binary to ${BIN_PATH}"
install -Dm755 "${BUILD_DIR}/${APP_ID}" "${BIN_PATH}"
set_binary_capability

info "installing user service to ${SERVICE_DST}"
install -Dm644 "${SERVICE_SRC}" "${SERVICE_DST}"

info "installing GNOME extension to ${EXTENSION_DST}"
install -dm755 "${EXTENSION_DST}"
install -m644 "${EXTENSION_SRC}/extension.js" "${EXTENSION_DST}/extension.js"
install -m644 "${EXTENSION_SRC}/metadata.json" "${EXTENSION_DST}/metadata.json"

info "reloading and starting user service"
systemctl --user stop "${SERVICE_NAME}" >/dev/null 2>&1 || true
systemctl --user daemon-reload
systemctl --user enable --now "${SERVICE_NAME}"

if command -v gnome-extensions >/dev/null 2>&1; then
    info "enabling GNOME extension ${EXTENSION_UUID}"
    gnome-extensions disable "${EXTENSION_UUID}" >/dev/null 2>&1 || true
    if ! gnome-extensions enable "${EXTENSION_UUID}"; then
        warn "could not enable GNOME extension automatically; log out/in or enable ${EXTENSION_UUID} from Extension Manager"
    fi
else
    warn "gnome-extensions not found; enable ${EXTENSION_UUID} manually after install"
fi

info "installed ${APP_ID}"
info "service: systemctl --user status ${SERVICE_NAME}"
info "logs: journalctl --user -u ${SERVICE_NAME} -f"
