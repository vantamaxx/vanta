#!/usr/bin/env bash
set -euo pipefail

VERSION="${1:-1.1.0}"
OWNER="${2:-OWNER}"
TARBALL="dist/vanta-${VERSION}.tar.gz"

if [ "${OWNER}" = "OWNER" ]; then
  echo "error: OWNER is still the literal placeholder; pass your GitHub owner/org." >&2
  echo "usage: $0 <version> <github-owner>   (e.g. $0 1.0.0 my-org)" >&2
  exit 2
fi

# The tarball is built from the tagged commit, never from the working
# directory, so untracked or uncommitted files (secrets, scratch builds)
# cannot leak into a release.
if ! git rev-parse -q --verify "refs/tags/v${VERSION}^{commit}" >/dev/null; then
  echo "error: tag v${VERSION} does not exist. Create it first:" >&2
  echo "         git tag -a v${VERSION} -m 'Vanta v${VERSION}'" >&2
  exit 1
fi

echo "==> Running go vet + race test suite..."
go vet ./...
go test -race -timeout 300s ./...

echo "==> Creating clean source tarball ${TARBALL}..."
mkdir -p dist
git archive --format=tar.gz --prefix="vanta-${VERSION}/" -o "${TARBALL}" "v${VERSION}"

SHA="$(shasum -a 256 "${TARBALL}" | awk '{print $1}')"
echo "==> Built ${TARBALL}"
echo "    SHA256: ${SHA}"
echo ""
echo "Next steps to publish on Homebrew:"
echo "  1. Push your repo and the v${VERSION} tag to https://github.com/${OWNER}/vanta:"
echo "       git push origin v${VERSION}"
echo "  2. Compute the GitHub tag tarball SHA256:"
echo "       curl -sL https://github.com/${OWNER}/vanta/archive/refs/tags/v${VERSION}.tar.gz | shasum -a 256"
echo "  3. Create repo https://github.com/${OWNER}/homebrew-vanta with Formula/vanta.rb"
echo "     (copied from src/tools/packaging/homebrew/vanta.rb with OWNER and sha256 filled in)."
echo "  4. Anyone on macOS/Linux can then install immediately via:"
echo "       brew tap ${OWNER}/vanta && brew install vanta"
echo "  5. Once the repo meets homebrew-core notability (>=75 stars or >=30 forks),"
echo "     open a PR to Homebrew/homebrew-core with Formula/v/vanta.rb!"
