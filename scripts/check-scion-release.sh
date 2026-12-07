#!/usr/bin/env bash
set -euo pipefail

tag=${1:?Pass the provider version tag, for example v0.4.0.}
if [[ ! "$tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
    echo "Expected a stable version tag (vMAJOR.MINOR.PATCH)." >&2
    exit 1
fi

pin="$(dirname "$0")/../.github/scion-release.json"
if ! jq -e --arg tag "$tag" '.tag == $tag and (.commit | test("^[0-9a-f]{40}$"))' "$pin" >/dev/null; then
    echo "$tag is not the Scion version verified for this provider commit." >&2
    exit 1
fi

api=https://api.github.com/repos/GoogleCloudPlatform/scion
if ! curl --fail --silent --show-error --retry 2 --max-time 20 "$api/releases/tags/$tag" |
    jq -e --arg tag "$tag" '
      .tag_name == $tag and .draft == false and .prerelease == false and .published_at != null
    ' >/dev/null; then
    echo "Could not verify a published stable Scion release for $tag." >&2
    exit 1
fi

commit=$(jq -er '.commit' "$pin")
if ! curl --fail --silent --show-error --retry 2 --max-time 20 "$api/commits/$tag" |
    jq -e --arg commit "$commit" '.sha == $commit' >/dev/null; then
    echo "The Scion tag $tag does not resolve to the verified commit $commit." >&2
    exit 1
fi

printf 'Verified published Scion release %s at %s.\n' "$tag" "$commit"
