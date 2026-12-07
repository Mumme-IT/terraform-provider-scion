#!/usr/bin/env bash
set -euo pipefail

tag=${1:?Pass the provider version tag, for example v0.4.0.}
scion_tag=${tag%%-*}
if [[ ! "$scion_tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
    echo "Expected vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-<provider-commit>." >&2
    exit 1
fi

if [[ "$tag" != "$scion_tag" && "$tag" != "$scion_tag-$(git rev-parse --verify HEAD)" ]]; then
    echo "The test release suffix must be the full provider commit SHA." >&2
    exit 1
fi

pin="$(dirname "$0")/../.github/scion-release.json"
if ! jq -e --arg tag "$scion_tag" '.tag == $tag and (.commit | test("^[0-9a-f]{40}$"))' "$pin" >/dev/null; then
    echo "$scion_tag is not the Scion version verified for this provider commit." >&2
    exit 1
fi

api=https://api.github.com/repos/GoogleCloudPlatform/scion
if ! curl --fail --silent --show-error --retry 2 --max-time 20 "$api/releases/tags/$scion_tag" |
    jq -e --arg tag "$scion_tag" '
      .tag_name == $tag and .draft == false and .prerelease == false and .published_at != null
    ' >/dev/null; then
    echo "Could not verify a published stable Scion release for $scion_tag." >&2
    exit 1
fi

commit=$(jq -er '.commit' "$pin")
if ! curl --fail --silent --show-error --retry 2 --max-time 20 "$api/commits/$scion_tag" |
    jq -e --arg commit "$commit" '.sha == $commit' >/dev/null; then
    echo "The Scion tag $scion_tag does not resolve to the verified commit $commit." >&2
    exit 1
fi

printf 'Verified provider tag %s against published Scion release %s at %s.\n' "$tag" "$scion_tag" "$commit"
