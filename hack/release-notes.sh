#!/usr/bin/env bash
# Prints release notes in Markdown for a tag: the commits since the previous tag, grouped by
# their Conventional Commits type, followed by install and verification instructions.
#
#   hack/release-notes.sh <tag> <image-without-tag> [<digest>]
#
# Run from a clone with full history and tags (actions/checkout with fetch-depth: 0).
set -euo pipefail

tag=${1:?usage: release-notes.sh <tag> <image> [<digest>]}
image=${2:?usage: release-notes.sh <tag> <image> [<digest>]}
digest=${3:-}
repo=${GITHUB_REPOSITORY:-tarique-iqbal/preview-env-operator}

# The previous release tag reachable from this one; empty for the first release.
prev=$(git describe --tags --abbrev=0 --match 'v[0-9]*' "${tag}^" 2>/dev/null || true)
range=${prev:+${prev}..}${tag}

subjects=$(git log --no-merges --format='%s (%h)' "$range")
known='^(feat|fix|docs|build|ci|test|refactor|perf|chore|style|revert)(\([^)]+\))?!?: '

section() { # title, then grep arguments selecting commit subjects
  local title=$1 lines
  shift
  lines=$(printf '%s\n' "$subjects" | grep -E "$@" || true)
  if [ -n "$lines" ]; then
    printf '### %s\n\n' "$title"
    printf '%s\n' "$lines" | sed 's/^/- /'
    printf '\n'
  fi
}

printf '## Changes%s\n\n' "${prev:+ since ${prev}}"
section 'Features' '^feat(\([^)]+\))?!?: '
section 'Fixes' '^fix(\([^)]+\))?!?: '
section 'Documentation' '^docs(\([^)]+\))?!?: '
section 'Other' '^(build|ci|test|refactor|perf|chore|style|revert)(\([^)]+\))?!?: '
section 'Uncategorized' -v "$known"

cat <<EOF
## Install

\`\`\`sh
kubectl apply -f https://github.com/${repo}/releases/download/${tag}/install.yaml
\`\`\`

The cluster needs cert-manager and the Gateway API CRDs; see the
[routing guide](https://github.com/${repo}/blob/${tag}/docs/routing.md#cluster-setup).

## Image

\`${image}:${tag}\`${digest:+ (\`${digest}\`)}, for linux/amd64 and linux/arm64, with an SBOM and
provenance attached. Verify its signature:

\`\`\`sh
cosign verify ${image}:${tag} \\
  --certificate-identity-regexp '^https://github.com/${repo}/\.github/workflows/release\.yml@refs/tags/v' \\
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
\`\`\`
EOF
