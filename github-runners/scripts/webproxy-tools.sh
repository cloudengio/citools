#!/usr/bin/env bash
set -euo pipefail

# Install the reference client/wire tools required by cloudeng.io/webapp/webproxy/regression:
# curl, GNU wget, OpenSSL (with s_client -proxy support), proxychains4, and
# python3 (with requests and PySocks).
#
# Tools are exposed under ${PREFIX}/bin and WEBPROXY_REGRESSION_PREFIX=${PREFIX}
# is added to ${RUNNER_HOME}/.env so only runner jobs prepend ${PREFIX}/bin
# (avoiding overriding system/login defaults such as macOS LibreSSL) and making
# missing/incapable tools fail rather than silently skip.

PREFIX="${WEBPROXY_TOOLS_PREFIX:-/opt/webproxy-regression}"
BIN_DIR="${PREFIX}/bin"
RUNNER_HOME="${HOME}/actions-runner"

sudo mkdir -p "${PREFIX}"
sudo install -d -o "$(id -un)" -g "$(id -gn)" "${PREFIX}" "${BIN_DIR}"

case "$(uname -s)" in
  Linux)
    export DEBIAN_FRONTEND=noninteractive
    echo "==> Installing webproxy regression tools via apt"
    sudo apt-get update -y
    sudo apt-get install -y --no-install-recommends \
      curl \
      wget \
      openssl \
      proxychains4 \
      python3 \
      python3-requests \
      python3-socks

    for tool in curl wget openssl proxychains4 python3; do
      ln -sf "$(command -v "${tool}")" "${BIN_DIR}/${tool}"
    done
    ;;
  Darwin)
    eval "$(/opt/homebrew/bin/brew shellenv)"
    echo "==> Installing webproxy regression tools via Homebrew"
    brew install curl wget openssl@3 proxychains-ng python@3

    BREW_PREFIX="$(brew --prefix)"
    CURL_PREFIX="$(brew --prefix curl)"
    OPENSSL_PREFIX="$(brew --prefix openssl@3)"

    PY_SYS="$(brew --prefix python@3)/bin/python3"
    if [[ ! -x "${PY_SYS}" ]]; then
      PY_SYS="$(brew --prefix python@3)/libexec/bin/python3"
    fi
    if [[ ! -x "${PY_SYS}" ]]; then
      PY_SYS="${BREW_PREFIX}/bin/python3"
    fi
    echo "==> Creating Python virtualenv at ${PREFIX} with requests and PySocks"
    # Create the venv directly at ${PREFIX} so ${BIN_DIR}/python3 finds
    # ${PREFIX}/pyvenv.cfg via argv[0] rather than symlinking into a nested venv.
    "${PY_SYS}" -m venv "${PREFIX}"
    "${BIN_DIR}/pip" install --quiet --no-cache-dir requests pysocks

    ln -sf "${CURL_PREFIX}/bin/curl" "${BIN_DIR}/curl"
    ln -sf "${BREW_PREFIX}/bin/wget" "${BIN_DIR}/wget"
    ln -sf "${OPENSSL_PREFIX}/bin/openssl" "${BIN_DIR}/openssl"
    ln -sf "${BREW_PREFIX}/bin/proxychains4" "${BIN_DIR}/proxychains4"
    ;;
  *)
    echo "ERROR: unsupported OS $(uname -s)" >&2
    exit 1
    ;;
esac

echo "==> Verifying installed webproxy regression tools under ${BIN_DIR}"
"${BIN_DIR}/curl" --version | head -n 1
"${BIN_DIR}/wget" --version | head -n 1
"${BIN_DIR}/openssl" version
if ! "${BIN_DIR}/openssl" s_client -help 2>&1 | grep -q -- "-proxy"; then
  echo "ERROR: ${BIN_DIR}/openssl does not support s_client -proxy" >&2
  exit 1
fi
if [[ ! -x "${BIN_DIR}/proxychains4" ]]; then
  echo "ERROR: ${BIN_DIR}/proxychains4 is not executable" >&2
  exit 1
fi
echo "proxychains4 -> $(readlink "${BIN_DIR}/proxychains4" || echo "${BIN_DIR}/proxychains4")"
"${BIN_DIR}/python3" -c 'import sys, socks, requests; print("python", sys.version.split()[0], "requests", requests.__version__)'

echo "==> Setting WEBPROXY_REGRESSION_PREFIX in ${RUNNER_HOME}/.env"
mkdir -p "${RUNNER_HOME}"
touch "${RUNNER_HOME}/.env"
if grep -q '^WEBPROXY_REGRESSION_PREFIX=' "${RUNNER_HOME}/.env"; then
  sed "s|^WEBPROXY_REGRESSION_PREFIX=.*|WEBPROXY_REGRESSION_PREFIX=${PREFIX}|" "${RUNNER_HOME}/.env" > "${RUNNER_HOME}/.env.tmp"
  mv "${RUNNER_HOME}/.env.tmp" "${RUNNER_HOME}/.env"
else
  echo "WEBPROXY_REGRESSION_PREFIX=${PREFIX}" >> "${RUNNER_HOME}/.env"
fi

echo "==> Webproxy regression tools installed at ${PREFIX}"
