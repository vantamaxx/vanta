#!/usr/bin/env bash
set -euo pipefail

VERSION="${1:-1.0.0}"
OWNER="${2:-OWNER}"
TARBALL="dist/vanta-${VERSION}.tar.gz"

echo "==> Running go vet + race test suite..."
go vet ./...
go test -race -timeout 300s ./...

echo "==> Creating clean source tarball ${TARBALL}..."
mkdir -p dist
tar --exclude='./dist' --exclude='./.git' --exclude='./vanta' \
    -czf "${TARBALL}" \
    --transform "s,^\.,vanta-${VERSION}," . 2>/dev/null || \
tar --exclude='./dist' --exclude='./.git' --exclude='./vanta' \
    -s ",^\.,vanta-${VERSION}," \
    -czf "${TARBALL}" .

SHA="$(shasum -a 256 "${TARBALL}" | awk '{print $1}')"
echo "==> Built ${TARBALL}"
echo "    SHA256: ${SHA}"
echo ""
echo "Next steps to publish on Homebrew:"
echo "  1. Push your repo to https://github.com/${OWNER}/vanta and tag v${VERSION}:"
echo "       git tag -a v${VERSION} -m 'Vanta v${VERSION}' && git push origin v${VERSION}"
echo "  2. Compute the GitHub tag tarball SHA256:"
echo "       curl -sL https://github.com/${OWNER}/vanta/archive/refs/tags/v${VERSION}.tar.gz | shasum -a 256"
echo "  3. Create repo https://github.com/${OWNER}/homebrew-vanta with Formula/vanta.rb"
echo "     (copied from packaging/homebrew/vanta.rb with OWNER and sha256 filled in)."
echo "  4. Anyone on macOS/Linux can then install immediately via:"
echo "       brew tap ${OWNER}/vanta && brew install vanta"
echo "  5. Once the repo meets homebrew-core notability (>=75 stars or >=30 forks),"
echo "     open a PR to Homebrew/homebrew-core with Formula/v/vanta.rb!"
