#!/usr/bin/env sh
# Easy Tailcat installer for Linux & macOS.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/tailcat-easy/tailcat-easy/main/scripts/install.sh | sh
#
# Optional environment variables / flags:
#   REPO_URL      Repository base URL (default: https://github.com/tailcat-easy/tailcat-easy)
#   VERSION       Release tag to install (default: latest, e.g. v0.3.0)
#   INSTALL_DIR   Install directory (default: /usr/local/bin or ~/.local/bin)
#   TOKEN         Optional API/access token for private repositories
#   WITH_SYSTEMD  Set to 1 (or pass --systemd) on Linux to install a background service
#   EASY_TAILCAT_SKIP_VERIFY  Set to 1 to skip SHA256 verification (NOT recommended)

set -eu

REPO_URL="${REPO_URL:-https://github.com/tailcat-easy/tailcat-easy}"
VERSION="${VERSION:-latest}"
INSTALL_DIR="${INSTALL_DIR:-}"
TOKEN="${TOKEN:-}"
WITH_SYSTEMD="${WITH_SYSTEMD:-0}"
SKIP_VERIFY="${EASY_TAILCAT_SKIP_VERIFY:-0}"

# Inline usage text (do not read "$0": it is not a file under `curl | sh`).
usage() {
  cat <<'EOF'
Easy Tailcat installer for Linux & macOS.

Usage:
  curl -fsSL https://raw.githubusercontent.com/tailcat-easy/tailcat-easy/main/scripts/install.sh | sh
  curl -fsSL .../install.sh | sh -s -- [options]

Options:
  --repo URL      Repository base URL (env: REPO_URL,
                  default: https://github.com/tailcat-easy/tailcat-easy)
  --version TAG   Release tag to install, e.g. v0.3.0 (env: VERSION, default: latest)
  --dir DIR       Install directory (env: INSTALL_DIR,
                  default: /usr/local/bin or ~/.local/bin)
  --token TOKEN   API/access token for private repositories (env: TOKEN)
  --systemd       Linux only: install and start a background service
                  (env: WITH_SYSTEMD=1). As root a system unit is installed,
                  otherwise a systemd user unit (with lingering enabled).
  -h, --help      Show this help

Environment:
  EASY_TAILCAT_SKIP_VERIFY=1  Skip SHA256 checksum verification (NOT recommended).
EOF
}

need_arg() {
  if [ "$2" -lt 2 ]; then
    printf 'error: option %s requires an argument\n' "$1" >&2
    exit 1
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --repo)
      need_arg "$1" "$#"; REPO_URL="$2"; shift 2 ;;
    --version)
      need_arg "$1" "$#"; VERSION="$2"; shift 2 ;;
    --dir)
      need_arg "$1" "$#"; INSTALL_DIR="$2"; shift 2 ;;
    --token)
      need_arg "$1" "$#"; TOKEN="$2"; shift 2 ;;
    --systemd)
      WITH_SYSTEMD="1"; shift 1 ;;
    -h|--help)
      usage
      exit 0 ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 1 ;;
  esac
done

say() {
  printf '%s\n' "$*"
}

warn() {
  printf 'warning: %s\n' "$*" >&2
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

need_cmd curl
need_cmd tar

# 1. Detect OS & architecture
UNAME_S="$(uname -s)"
case "${UNAME_S}" in
  Linux)  OS="linux" ;;
  Darwin) OS="macos" ;;
  *)      die "unsupported OS: ${UNAME_S} (use scripts/install.ps1 on Windows)" ;;
esac

UNAME_M="$(uname -m)"
case "${UNAME_M}" in
  x86_64|amd64)   ARCH="amd64" ;;
  arm64|aarch64)  ARCH="arm64" ;;
  *)              die "unsupported architecture: ${UNAME_M}" ;;
esac

# Strip trailing slash from REPO_URL and parse host + owner/repo
REPO_URL="${REPO_URL%/}"
HOST_PART="$(printf '%s' "${REPO_URL}" | sed -E 's#^(https?://[^/]+)/.*#\1#')"
REPO_PATH="$(printf '%s' "${REPO_URL}" | sed -E 's#^https?://[^/]+/##')"

HOST_ONLY="$(printf '%s' "${HOST_PART}" | sed -E 's#^https?://##; s#:[0-9]+$##' | tr '[:upper:]' '[:lower:]')"
IS_GITHUB=0
case "${HOST_ONLY}" in
  github.com|*.github.com) IS_GITHUB=1 ;;
esac

http_get() {
  url="$1"
  if [ -n "${TOKEN}" ]; then
    if [ "${IS_GITHUB}" = "1" ]; then
      curl -fsSL -H "Authorization: Bearer ${TOKEN}" -H "Accept: application/vnd.github+json" "${url}"
    else
      curl -fsSL -H "Authorization: token ${TOKEN}" "${url}"
    fi
  else
    curl -fsSL "${url}"
  fi
}

http_download() {
  url="$1"
  out="$2"
  if [ -n "${TOKEN}" ]; then
    if [ "${IS_GITHUB}" = "1" ]; then
      curl -fsSL -H "Authorization: Bearer ${TOKEN}" -o "${out}" "${url}"
    else
      curl -fsSL -H "Authorization: token ${TOKEN}" -o "${out}" "${url}"
    fi
  else
    curl -fsSL -o "${out}" "${url}"
  fi
}

# 2. Resolve release version & asset URLs
RELEASE_JSON=""
RESOLVED_TAG=""
if [ "${IS_GITHUB}" = "1" ] && [ -z "${TOKEN}" ]; then
  if [ "${VERSION}" = "latest" ]; then
    say "Resolving latest release from ${REPO_URL}..."
    FINAL_URL="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "${REPO_URL}/releases/latest" 2>/dev/null || true)"
    case "${FINAL_URL}" in
      */releases/tag/*)
        RESOLVED_TAG="$(printf '%s' "${FINAL_URL}" | sed -E 's#.*/releases/tag/([^/?#]+).*#\1#')"
        ;;
    esac
  else
    RESOLVED_TAG="${VERSION}"
  fi
fi

if [ -z "${RESOLVED_TAG}" ]; then
  if [ "${IS_GITHUB}" = "1" ]; then
    if [ "${VERSION}" = "latest" ]; then
      API_URL="https://api.github.com/repos/${REPO_PATH}/releases/latest"
    else
      API_URL="https://api.github.com/repos/${REPO_PATH}/releases/tags/${VERSION}"
    fi
  else
    if [ "${VERSION}" = "latest" ]; then
      API_URL="${HOST_PART}/api/v1/repos/${REPO_PATH}/releases/latest"
    else
      API_URL="${HOST_PART}/api/v1/repos/${REPO_PATH}/releases/tags/${VERSION}"
    fi
  fi

  say "Fetching release metadata from ${REPO_URL} (${VERSION})..."
  RELEASE_JSON="$(http_get "${API_URL}")" || die "failed to fetch release metadata (if the repo is private, set TOKEN=...)"

  RESOLVED_TAG="$(printf '%s' "${RELEASE_JSON}" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
  [ -n "${RESOLVED_TAG}" ] || die "could not determine release tag from API response"
fi

ARCHIVE_NAME="tailcat-easy-${RESOLVED_TAG}-${OS}-${ARCH}.tar.gz"
SUMS_NAME="SHA256SUMS.txt"

# Print the GitHub API URL (.../releases/assets/<id>) of the named release
# asset. Works on pretty-printed or minified JSON: within each asset object
# the API "url" field precedes "name" (the uploader's url is /users/..., so it
# is ignored by the pattern).
github_asset_api_url() {
  # shellcheck disable=SC2020 # intentional: map each of , { } to a newline
  printf '%s' "${RELEASE_JSON}" | tr ',{}' '\n\n\n' | awk -v want="$1" '
    /"url"[[:space:]]*:[[:space:]]*"[^"]*\/releases\/assets\/[0-9]+"/ {
      u = $0
      sub(/.*"url"[[:space:]]*:[[:space:]]*"/, "", u)
      sub(/".*/, "", u)
      next
    }
    /"name"[[:space:]]*:[[:space:]]*"/ {
      n = $0
      sub(/.*"name"[[:space:]]*:[[:space:]]*"/, "", n)
      sub(/".*/, "", n)
      if (n == want && u != "") { print u; exit }
    }
  '
}

# fetch_asset NAME OUT: download a release asset.
# Private GitHub repos do not serve /releases/download/ URLs to API tokens, so
# when TOKEN is set on GitHub the asset is fetched through the REST API.
fetch_asset() {
  name="$1"
  dest="$2"
  if [ "${IS_GITHUB}" = "1" ] && [ -n "${TOKEN}" ]; then
    asset_url="$(github_asset_api_url "${name}")"
    if [ -z "${asset_url}" ]; then
      warn "asset ${name} not found in release ${RESOLVED_TAG}"
      return 1
    fi
    curl -fsSL -H "Authorization: Bearer ${TOKEN}" -H "Accept: application/octet-stream" \
      -o "${dest}" "${asset_url}"
  else
    http_download "${REPO_URL}/releases/download/${RESOLVED_TAG}/${name}" "${dest}"
  fi
}

TMP_DIR="$(mktemp -d)"
cleanup() { rm -rf "${TMP_DIR}"; }
trap cleanup EXIT

say "Downloading ${ARCHIVE_NAME}..."
fetch_asset "${ARCHIVE_NAME}" "${TMP_DIR}/${ARCHIVE_NAME}" || die "failed to download ${ARCHIVE_NAME} from release ${RESOLVED_TAG}"

# 3. Verify SHA256 checksum (fail closed unless explicitly skipped)
verify_fail() {
  die "$* -- refusing to install an unverified binary (set EASY_TAILCAT_SKIP_VERIFY=1 to bypass at your own risk)"
}

if [ "${SKIP_VERIFY}" = "1" ]; then
  warn "EASY_TAILCAT_SKIP_VERIFY=1: skipping SHA256 verification of ${ARCHIVE_NAME}. The download is NOT verified."
else
  fetch_asset "${SUMS_NAME}" "${TMP_DIR}/${SUMS_NAME}" 2>/dev/null \
    || verify_fail "could not download ${SUMS_NAME} for release ${RESOLVED_TAG}"
  EXPECTED="$(tr -d '\r' < "${TMP_DIR}/${SUMS_NAME}" | awk -v f="${ARCHIVE_NAME}" '{ n = $2; sub(/^\*/, "", n); if (n == f) { print tolower($1); exit } }')"
  [ -n "${EXPECTED}" ] || verify_fail "no checksum entry for ${ARCHIVE_NAME} in ${SUMS_NAME}"
  if command -v sha256sum >/dev/null 2>&1; then
    ACTUAL="$(sha256sum "${TMP_DIR}/${ARCHIVE_NAME}" | awk '{print tolower($1)}')"
  elif command -v shasum >/dev/null 2>&1; then
    ACTUAL="$(shasum -a 256 "${TMP_DIR}/${ARCHIVE_NAME}" | awk '{print tolower($1)}')"
  elif command -v openssl >/dev/null 2>&1; then
    ACTUAL="$(openssl dgst -sha256 -r "${TMP_DIR}/${ARCHIVE_NAME}" | awk '{print tolower($1)}')"
  else
    verify_fail "no SHA256 tool found (install sha256sum, shasum or openssl)"
  fi
  [ -n "${ACTUAL}" ] || verify_fail "failed to compute SHA256 of ${ARCHIVE_NAME}"
  if [ "${ACTUAL}" != "${EXPECTED}" ]; then
    die "SHA256 mismatch for ${ARCHIVE_NAME}: expected ${EXPECTED}, got ${ACTUAL}"
  fi
  say "SHA256 verified."
fi

# 4. Extract and install binaries
tar -xzf "${TMP_DIR}/${ARCHIVE_NAME}" -C "${TMP_DIR}"
EXTRACT_DIR="${TMP_DIR}/tailcat-easy-${RESOLVED_TAG}-${OS}-${ARCH}"
[ -f "${EXTRACT_DIR}/tailcat-easy" ] || die "tailcat-easy binary missing in archive"

if [ -z "${INSTALL_DIR}" ]; then
  if [ "$(id -u)" = "0" ] || [ -w "/usr/local/bin" ]; then
    INSTALL_DIR="/usr/local/bin"
  elif command -v sudo >/dev/null 2>&1 && [ -t 0 ]; then
    INSTALL_DIR="/usr/local/bin"
  else
    INSTALL_DIR="${HOME}/.local/bin"
  fi
fi

install_file() {
  src="$1"
  dst="$2"
  tmp_dst="${dst}.new.$$"
  if [ -w "${INSTALL_DIR}" ] || { [ ! -d "${INSTALL_DIR}" ] && mkdir -p "${INSTALL_DIR}" 2>/dev/null; }; then
    cp "${src}" "${tmp_dst}"
    chmod 755 "${tmp_dst}"
    mv -f "${tmp_dst}" "${dst}"
  else
    sudo mkdir -p "${INSTALL_DIR}"
    sudo cp "${src}" "${tmp_dst}"
    sudo chmod 755 "${tmp_dst}"
    sudo mv -f "${tmp_dst}" "${dst}"
  fi
}

install_file "${EXTRACT_DIR}/tailcat-easy" "${INSTALL_DIR}/tailcat-easy"
if [ -f "${EXTRACT_DIR}/tailcat-easy-gui" ]; then
  install_file "${EXTRACT_DIR}/tailcat-easy-gui" "${INSTALL_DIR}/tailcat-easy-gui"
fi

# Normalise to an absolute path (needed for the systemd ExecStart line).
INSTALL_DIR="$(cd "${INSTALL_DIR}" && pwd -P)" || die "cannot resolve install directory"
BIN_PATH="${INSTALL_DIR}/tailcat-easy"

say ""
say "Easy Tailcat ${RESOLVED_TAG} installed to ${INSTALL_DIR}:"
say "  - ${BIN_PATH}"
if [ -f "${INSTALL_DIR}/tailcat-easy-gui" ]; then
  say "  - ${INSTALL_DIR}/tailcat-easy-gui"
fi

# Optional Linux systemd background service
# write_unit FILE WANTED_BY [USER]
write_unit() {
  {
    printf '%s\n' "[Unit]"
    printf '%s\n' "Description=Easy Tailcat Remote Access Server"
    printf '%s\n' "After=network-online.target"
    printf '%s\n' "Wants=network-online.target"
    printf '\n%s\n' "[Service]"
    printf '%s\n' "Type=simple"
    if [ -n "${3:-}" ]; then
      printf 'User=%s\n' "$3"
    fi
    printf 'ExecStart="%s" serve\n' "${BIN_PATH}"
    printf '%s\n' "Restart=on-failure"
    printf '%s\n' "RestartSec=3"
    printf '\n%s\n' "[Install]"
    printf 'WantedBy=%s\n' "$2"
  } > "$1"
}

resolve_root_home() {
  root_home=""
  if command -v getent >/dev/null 2>&1; then
    root_home="$(getent passwd root 2>/dev/null | awk -F: 'NR==1 { print $6 }')"
  fi
  if [ -z "${root_home}" ] && [ -r /etc/passwd ]; then
    root_home="$(awk -F: '$1 == "root" { print $6; exit }' /etc/passwd 2>/dev/null)"
  fi
  root_home="${root_home%/}"
  [ -n "${root_home}" ] || root_home="/root"
  printf '%s\n' "${root_home}"
}

resolve_system_svc_user() {
  bin_path="$1"
  if [ -n "${SUDO_USER:-}" ] && [ "${SUDO_USER}" != "root" ] && id -u "${SUDO_USER}" >/dev/null 2>&1; then
    root_home="$(resolve_root_home)"
    case "${bin_path}" in
      "${root_home}"/*) printf '%s\n' "root" ;;
      *) printf '%s\n' "${SUDO_USER}" ;;
    esac
    return
  fi
  printf '%s\n' "root"
}

install_system_unit() {
  UNIT_FILE="/etc/systemd/system/tailcat-easy.service"
  # When invoked via sudo, run the service as the invoking user so it shares
  # that user's Easy Tailcat config/state (unless the binary lives in root's home).
  SVC_USER="$(resolve_system_svc_user "${BIN_PATH}")"
  write_unit "${UNIT_FILE}" "multi-user.target" "${SVC_USER}"
  chmod 644 "${UNIT_FILE}"
  say "  - systemd system unit written: ${UNIT_FILE} (User=${SVC_USER})"
  if [ -d /run/systemd/system ] && systemctl daemon-reload \
     && systemctl enable tailcat-easy.service \
     && systemctl restart tailcat-easy.service; then
    say "  - systemd service enabled and started: tailcat-easy.service"
  else
    warn "could not enable/restart the service automatically (is systemd running?). Run:"
    warn "  systemctl daemon-reload && systemctl enable tailcat-easy.service && systemctl restart tailcat-easy.service"
  fi
}

install_user_unit() {
  UNIT_DIR="${XDG_CONFIG_HOME:-${HOME}/.config}/systemd/user"
  mkdir -p "${UNIT_DIR}"
  write_unit "${UNIT_DIR}/tailcat-easy.service" "default.target"
  say "  - systemd user unit written: ${UNIT_DIR}/tailcat-easy.service"

  # Lingering keeps the user service running without an active login session
  # (and starts it at boot).
  USER_NAME="${USER:-$(id -un)}"
  if command -v loginctl >/dev/null 2>&1 \
     && loginctl show-user "${USER_NAME}" -p Linger 2>/dev/null | grep -q '^Linger=yes$'; then
    say "  - lingering already enabled for ${USER_NAME}"
  elif command -v loginctl >/dev/null 2>&1 \
     && loginctl --no-ask-password enable-linger "${USER_NAME}" >/dev/null 2>&1; then
    say "  - lingering enabled for ${USER_NAME} (service runs without an active login)"
  else
    warn "could not enable lingering; the service will stop when you log out. Run:"
    warn "  sudo loginctl enable-linger ${USER_NAME}"
  fi

  if systemctl --user show-environment >/dev/null 2>&1; then
    if systemctl --user daemon-reload \
       && systemctl --user enable tailcat-easy.service \
       && systemctl --user restart tailcat-easy.service; then
      say "  - systemd user service enabled and started: tailcat-easy.service"
    else
      warn "failed to enable/restart the user service. Run:"
      warn "  systemctl --user daemon-reload && systemctl --user enable tailcat-easy.service && systemctl --user restart tailcat-easy.service"
    fi
  else
    warn "no systemd user session bus available (e.g. su/ssh without a session)."
    warn "From a regular login session, run:"
    warn "  systemctl --user daemon-reload && systemctl --user enable tailcat-easy.service && systemctl --user restart tailcat-easy.service"
  fi
}

if [ "${WITH_SYSTEMD}" = "1" ]; then
  if [ "${OS}" != "linux" ]; then
    warn "--systemd is only supported on Linux; skipping service installation"
  elif ! command -v systemctl >/dev/null 2>&1; then
    warn "systemctl not found; skipping service installation (run '${BIN_PATH} serve' manually)"
  elif [ "$(id -u)" = "0" ]; then
    install_system_unit
  else
    install_user_unit
  fi
fi

case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ;;
  *)
    say ""
    say "Add ${INSTALL_DIR} to your PATH:"
    say "  export PATH=\"${INSTALL_DIR}:\$PATH\""
    ;;
esac

say ""
say "Quick Start:"
say "  1. Start GUI:                 tailcat-easy-gui"
say "  2. Generate pairing code:     tailcat-easy pair"
say "  3. Pair with a short code:    tailcat-easy join 12-483920"
say "  4. Connect AI assistant:      tailcat-easy mcp"
