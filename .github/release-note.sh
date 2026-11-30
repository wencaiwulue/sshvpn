#!/usr/bin/env bash

RELEASE=${RELEASE:-$2}
PREVIOUS_RELEASE=${PREVIOUS_RELEASE:-$1}

# ref https://stackoverflow.com/questions/1441010/the-shortest-possible-output-from-git-log-containing-author-and-date
CHANGELOG=$(git log --no-merges --date=short --pretty=format:'- %h %an %ad %s' "${PREVIOUS_RELEASE}".."${RELEASE}")

cat <<EOF
# SSHIP release ${RELEASE}

SSHIP ${RELEASE} is available now ! 🎉

## Download SSHIP for your platform

**Mac** (x86-64/Intel)

\`\`\`
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${RELEASE}/sship_${RELEASE}_darwin_amd64.zip && unzip -d sship sship.zip
\`\`\`

**Mac** (AArch64/Apple M1 silicon)

\`\`\`
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${RELEASE}/sship_${RELEASE}_darwin_arm64.zip && unzip -d sship sship.zip
\`\`\`

**Linux** (x86-64)

\`\`\`
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${RELEASE}/sship_${RELEASE}_linux_amd64.zip && unzip -d sship sship.zip
\`\`\`

**Linux** (AArch64)

\`\`\`
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${RELEASE}/sship_${RELEASE}_linux_arm64.zip && unzip -d sship sship.zip
\`\`\`

**Linux** (i386)

\`\`\`
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${RELEASE}/sship_${RELEASE}_linux_386.zip && unzip -d sship sship.zip
\`\`\`

**Windows** (x86-64)

\`\`\`
curl -LO https://github.com/wencaiwulue/sship/releases/download/${RELEASE}/sship_${RELEASE}_windows_amd64.zip
\`\`\`

**Windows** (AArch64)

\`\`\`
curl -LO https://github.com/wencaiwulue/sship/releases/download/${RELEASE}/sship_${RELEASE}_windows_arm64.zip
\`\`\`

**Windows** (i386)

\`\`\`
curl -LO https://github.com/wencaiwulue/sship/releases/download/${RELEASE}/sship_${RELEASE}_windows_386.zip
\`\`\`

**Android** (arm64, for Termux or embedding; TUN requires root or a host app's VpnService)

\`\`\`
curl -Lo sship.zip https://github.com/wencaiwulue/sship/releases/download/${RELEASE}/sship_${RELEASE}_android_arm64.zip && unzip -d sship sship.zip
\`\`\`

## Checksums

SHA256 checksums available for compiled binaries.
Run \`shasum -a 256 -c checksums.txt\` to verify.

## Upgrading

Download the new archive and replace the binary. The client and the server
must be the same version — upgrade both ends together.

## Changelog

${CHANGELOG}

## Detailed notes

See \`docs/release-notes-${RELEASE}.md\` in the repository (when present) and
the pull requests linked above for the full change description.
EOF
