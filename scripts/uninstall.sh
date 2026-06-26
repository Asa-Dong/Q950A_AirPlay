#!/usr/bin/env bash
set -euo pipefail

APP_ID="q950a-airplay-output"
SERVICE_NAME="${APP_ID}.service"
EXTENSION_UUID="q950a-airplay-output@local"

BIN_PATH="${HOME}/.local/bin/${APP_ID}"
SYSTEMD_USER_DIR="${XDG_CONFIG_HOME:-${HOME}/.config}/systemd/user"
SERVICE_DST="${SYSTEMD_USER_DIR}/${SERVICE_NAME}"
EXTENSION_DST="${XDG_DATA_HOME:-${HOME}/.local/share}/gnome-shell/extensions/${EXTENSION_UUID}"

info() {
    printf '==> %s\n' "$*"
}

info "stopping and disabling user service"
systemctl --user disable --now "${SERVICE_NAME}" >/dev/null 2>&1 || true

if command -v gnome-extensions >/dev/null 2>&1; then
    info "disabling GNOME extension ${EXTENSION_UUID}"
    gnome-extensions disable "${EXTENSION_UUID}" >/dev/null 2>&1 || true
fi

info "removing installed files"
rm -f "${SERVICE_DST}"
rm -f "${BIN_PATH}"
rm -rf "${EXTENSION_DST}"

systemctl --user daemon-reload >/dev/null 2>&1 || true

info "uninstalled ${APP_ID}"
info "logs under ~/.local/state/q950a-airplay-output are kept"
