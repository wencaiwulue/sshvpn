#!/usr/bin/env bash
# Generates a curated release page. Structure:
#   tagline + curated notes (docs/release-notes-<tag>.md when present)
#   + compact download table + checksums/upgrading + changelog.
# The goal: every release answers "what changed" before "how to download".
set -e

RELEASE=${RELEASE:-$2}
PREVIOUS_RELEASE=${PREVIOUS_RELEASE:-$1}

CHANGELOG=$(git log --no-merges --date=short --pretty=format:'- %h %an %ad %s' "${PREVIOUS_RELEASE}".."${RELEASE}")

# Curated release notes, if the repo carries one for this tag, form the body.
CURATED=""
if [ -f "docs/release-notes-${RELEASE}.md" ]; then
  CURATED=$(cat "docs/release-notes-${RELEASE}.md")
fi

cat <<EOF
# SSHIP ${RELEASE}

*sship: ship your traffic through any SSH server* — a safety virtual personal network over SSH and Gvisor.

EOF

if [ -n "${CURATED}" ]; then
  printf '%s\n\n' "${CURATED}"
fi

DL_BASE="https://github.com/wencaiwulue/sship/releases/download/${RELEASE}"

cat <<EOF
## Download

| Platform | Download |
|---|---|
| macOS (Apple silicon) | [sship_${RELEASE}_darwin_arm64.zip](${DL_BASE}/sship_${RELEASE}_darwin_arm64.zip) |
| macOS (Intel) | [sship_${RELEASE}_darwin_amd64.zip](${DL_BASE}/sship_${RELEASE}_darwin_amd64.zip) |
| Linux amd64 | [sship_${RELEASE}_linux_amd64.zip](${DL_BASE}/sship_${RELEASE}_linux_amd64.zip) |
| Linux arm64 | [sship_${RELEASE}_linux_arm64.zip](${DL_BASE}/sship_${RELEASE}_linux_arm64.zip) |
| Linux 386 | [sship_${RELEASE}_linux_386.zip](${DL_BASE}/sship_${RELEASE}_linux_386.zip) |
| Windows amd64 | [sship_${RELEASE}_windows_amd64.zip](${DL_BASE}/sship_${RELEASE}_windows_amd64.zip) |
| Windows arm64 | [sship_${RELEASE}_windows_arm64.zip](${DL_BASE}/sship_${RELEASE}_windows_arm64.zip) |
| Windows 386 | [sship_${RELEASE}_windows_386.zip](${DL_BASE}/sship_${RELEASE}_windows_386.zip) |
| Android **App** (no root, APK) | [sship-app_${RELEASE}.apk](${DL_BASE}/sship-app_${RELEASE}.apk) |
| Android CLI (Termux, needs root) | [sship_${RELEASE}_android_arm64.zip](${DL_BASE}/sship_${RELEASE}_android_arm64.zip) |

Each archive contains the binary, LICENSE, both READMEs and a SHA256
\`checksums.txt\` — verify with \`shasum -a 256 -c checksums.txt\`.

## Upgrading

Download the new archive above and replace the binary. The client and the
server must be the same version — upgrade both ends together.

## Changelog

${CHANGELOG}
EOF
