#!/usr/bin/env bash
set -euo pipefail

# Install the reference bioinformatics tools (seqkit, samtools, jellyfish,
# minimap2, fastANI, skani, mash, sourmash, ...) that the regression tests of
# cloudeng.io/bio compare against. They are installed as a conda environment,
# created by micromamba, at ${PREFIX}; the packer template uploads the
# environment file (github-runners/bio-regression/environment.yml) to
# ${ENV_FILE}, and the script that repairs the environment
# (github-runners/bio-regression/fix-env.sh, which makes mummer4's promer
# usable) to ${FIX_FILE}, before this script runs.
#
# The environment is not activated or added to PATH. Instead
# BIO_REGRESSION_PREFIX is set in the runner's .env so that the tests, and
# only the tests, find the tools (they prepend ${PREFIX}/bin to their own
# PATH). Setting it also makes the tests fail, rather than skip, if a tool is
# missing or not at the version go.bio pins.
#
# Adds about 0.6-0.8 GB to the image, mostly the Python stack sourmash needs.

MICROMAMBA_VERSION="2.3.3-0"
PREFIX="${BIO_TOOLS_PREFIX:-/opt/bio-regression}"
ENV_FILE="${BIO_TOOLS_ENV_FILE:-/tmp/bio-regression-environment.yml}"
FIX_FILE="${BIO_TOOLS_FIX_FILE:-/tmp/bio-regression-fix-env.sh}"
RUNNER_HOME="${HOME}/actions-runner"

case "$(uname -s)-$(uname -m)" in
  Linux-aarch64|Linux-arm64)
    PLATFORM="linux-aarch64"
    SHA256="0289350c2c89f7410554041e25b444cce30df326b227e70ead3e4a1e0b316286" ;;
  Linux-x86_64)
    PLATFORM="linux-64"
    SHA256="9496f94a8b78c536573c93d946ec9bba74bd9ff79ee55aaa4b546e30db8f511b" ;;
  Darwin-arm64)
    PLATFORM="osx-arm64"
    SHA256="aa23d0e01d6f492f43aa86720c0f4c8db91978b81f8af46a852f6c4fcf6737d5" ;;
  *) echo "ERROR: unsupported platform $(uname -s)-$(uname -m)" >&2; exit 1 ;;
esac

if [[ ! -f "$ENV_FILE" ]]; then
  echo "ERROR: environment file ${ENV_FILE} not found" >&2
  exit 1
fi
if [[ ! -f "$FIX_FILE" ]]; then
  echo "ERROR: environment repair script ${FIX_FILE} not found" >&2
  exit 1
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

echo "==> Downloading micromamba ${MICROMAMBA_VERSION} (${PLATFORM})"
curl -fsSL -o "${WORK}/micromamba" \
  "https://github.com/mamba-org/micromamba-releases/releases/download/${MICROMAMBA_VERSION}/micromamba-${PLATFORM}"
if command -v sha256sum >/dev/null 2>&1; then
  actual="$(sha256sum "${WORK}/micromamba" | cut -d' ' -f1)"
else
  actual="$(shasum -a 256 "${WORK}/micromamba" | cut -d' ' -f1)"
fi
if [[ "$actual" != "$SHA256" ]]; then
  echo "ERROR: micromamba checksum mismatch: got ${actual}, want ${SHA256}" >&2
  exit 1
fi
chmod +x "${WORK}/micromamba"

# micromamba is only needed to create the environment, so it and its package
# cache (the root prefix) live in ${WORK} and are removed on exit.
echo "==> Creating ${PREFIX} from ${ENV_FILE}"
sudo mkdir -p "$(dirname "$PREFIX")"
sudo install -d -o "$(id -un)" -g "$(id -gn)" "$PREFIX"
MAMBA_ROOT_PREFIX="${WORK}/root" "${WORK}/micromamba" create --yes \
  --prefix "$PREFIX" --file "$ENV_FILE" --channel-priority strict
rm -f "$ENV_FILE"

echo "==> Repairing ${PREFIX}"
bash "$FIX_FILE" "$PREFIX"
rm -f "$FIX_FILE"

echo "==> Installed tools:"
"${PREFIX}/bin/seqkit" version
"${PREFIX}/bin/samtools" --version | head -1
"${PREFIX}/bin/jellyfish" --version
echo "minimap2 $("${PREFIX}/bin/minimap2" --version)"
echo "nucmer $("${PREFIX}/bin/nucmer" --version)"
echo "fastANI $("${PREFIX}/bin/fastANI" --version 2>&1 | head -1)"
"${PREFIX}/bin/skani" --version
echo "mash $("${PREFIX}/bin/mash" --version)"
"${PREFIX}/bin/sourmash" --version

echo "==> Setting BIO_REGRESSION_PREFIX in ${RUNNER_HOME}/.env"
mkdir -p "$RUNNER_HOME"
echo "BIO_REGRESSION_PREFIX=${PREFIX}" >> "${RUNNER_HOME}/.env"

echo "==> Bioinformatics reference tools installed at ${PREFIX}"
