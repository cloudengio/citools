#!/usr/bin/env bash
# This is a copy of regression/fix-env.sh in github.com/cloudengio/go.bio,
# kept with the copy of its environment.yml; scripts/bio-tools.sh runs it
# after creating the environment. Update both when go.bio's change.
#
# Fix up the conda environment of reference tools created from
# environment.yml at the prefix given as the only argument.
#
# bioconda's mummer4 4.0.1 package does not substitute the install paths in
# promer (its @BIN_DIR, @LIBEXEC_DIR and @LIB_DIR placeholders), so promer
# fails with "critical files could not be used". This replaces them with the
# paths of the environment, as the package does for nucmer. It is safe to run
# more than once.
#
# Run it after creating the environment, wherever that is done: the Makefile's
# regression-env target, regression/Dockerfile, and the self-hosted runner
# images' github-runners/scripts/bio-tools.sh in cloudengio/citools.
set -euo pipefail

if [[ $# -ne 1 ]]; then
  echo "usage: $0 <environment-prefix>" >&2
  exit 2
fi
PREFIX="$1"
PROMER="${PREFIX}/bin/promer"
# mummer4 depends on perl, so the environment has one.
PERL="${PREFIX}/bin/perl"
[[ -x "$PERL" ]] || PERL=perl

if [[ ! -f "$PROMER" ]]; then
  echo "ERROR: ${PROMER} not found" >&2
  exit 1
fi

if grep -q "'@BIN_DIR'\|'@LIBEXEC_DIR'\|'@LIB_DIR'" "$PROMER"; then
  echo "==> Substituting install paths in ${PROMER}"
  # perl -i rewrites the file in place, keeping its permissions, on both
  # Linux and macOS, unlike sed -i.
  BIN_DIR="${PREFIX}/bin" LIBEXEC_DIR="${PREFIX}/libexec/mummer" LIB_DIR="${PREFIX}/lib/mummer" \
    "$PERL" -pi -e "s{'\@BIN_DIR'}{'\$ENV{BIN_DIR}'}; s{'\@LIBEXEC_DIR'}{'\$ENV{LIBEXEC_DIR}'}; s{'\@LIB_DIR'}{'\$ENV{LIB_DIR}'}" "$PROMER"
fi

# promer -V succeeds even if the paths are wrong, so check that it aligns a
# sequence with itself.
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
"$PERL" -e 'srand(1); print ">s\n", join("", map { (qw(A C G T))[int rand 4] } 1..3000), "\n"' >"${WORK}/s.fa"
if ! (cd "$WORK" && PATH="${PREFIX}/bin:${PATH}" "$PROMER" -p out s.fa s.fa >run.log 2>&1) ||
  ! grep -q '^>s s 3000 3000' "${WORK}/out.delta" 2>/dev/null; then
  echo "ERROR: ${PROMER} does not work after substituting its install paths:" >&2
  # promer removes promer.* files other than promer.error when it exits.
  cat "${WORK}/run.log" "${WORK}/promer.error" >&2 2>/dev/null || true
  exit 1
fi
echo "==> promer works: $(grep -m1 -i version <<<"$("$PROMER" -V 2>&1)")"
