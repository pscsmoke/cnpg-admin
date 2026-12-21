#!/usr/bin/env bash
# Puts the Build workflow's artifacts on a draft GitHub release for a tag.
# Usage: hack/release.sh TAG ARTIFACTS_DIR (needs gh, GH_TOKEN and GH_REPO)
#
# Safe to run again while the release is a draft; it refuses to change one
# that is published.
set -euo pipefail
tag=$1
artifacts=$2

out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
# The per-artifact checksums are replaced by one SHA256SUMS; build logs stay
# on the workflow run.
find "$artifacts" -type f ! -name '*.sha256' ! -name '*.log' -exec cp -- {} "$out" \;

for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64 windows-amd64.exe windows-arm64.exe; do
  if [ ! -s "$out/cnpg-admin-$tag-$target" ]; then
    echo "no binary cnpg-admin-$tag-$target in $artifacts" >&2
    exit 1
  fi
done
(cd "$out" && sha256sum -- * > "$out.sums" && mv "$out.sums" SHA256SUMS)

if draft=$(gh release view "$tag" --json isDraft --jq .isDraft 2>/dev/null); then
  if [ "$draft" != true ]; then
    echo "release $tag is already published; not changing it" >&2
    exit 1
  fi
else
  flags=(--draft --verify-tag --generate-notes --title "cnpg-admin $tag")
  case $tag in *-*) flags+=(--prerelease) ;; esac
  gh release create "$tag" "${flags[@]}"
fi
gh release upload "$tag" --clobber "$out"/*
