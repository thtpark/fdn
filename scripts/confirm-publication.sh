#!/usr/bin/env bash
# Read-only reconciliation after the draft is published. Retrying this script
# never creates, edits, re-tags, deletes or overwrites a GitHub release.
set -euo pipefail
: "${RELEASE_COMMIT:?}" "${GITHUB_REPOSITORY:?}" "${GITHUB_STEP_SUMMARY:?}"
version=$(tr -d '\r\n' < VERSION)
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
[[ "$RELEASE_COMMIT" =~ ^[0-9a-f]{40}$ ]]
tag="v$version"
metadata=$(gh release view "$tag" --repo "$GITHUB_REPOSITORY" --json tagName,isDraft,isPrerelease,publishedAt,url,databaseId)
actual=$(gh api "repos/$GITHUB_REPOSITORY/commits/$tag" --jq .sha)
[[ "$actual" == "$RELEASE_COMMIT" ]] || { echo "Published tag does not resolve to the reviewed merge" >&2; exit 1; }
receipt=$(jq -ce --arg repo "$GITHUB_REPOSITORY" --arg version "$version" --arg commit "$actual" '
  select(.tagName == ("v"+$version) and .isDraft == false and .isPrerelease == false
    and (.publishedAt | type == "string" and length > 0)
    and (.databaseId | type == "number" and . > 0)
    and .url == ("https://github.com/"+$repo+"/releases/tag/v"+$version))
  | {repository:$repo,version:$version,status:"published",commit:$commit,release_id:.databaseId,published_at:.publishedAt,url}' <<< "$metadata")
mkdir -p publish
printf '%s\n' "$receipt" > publish/publication.json
printf 'Published [Foundation %s](https://github.com/%s/releases/tag/%s) from `%s`.\n' "$version" "$GITHUB_REPOSITORY" "$tag" "$actual" >> "$GITHUB_STEP_SUMMARY"
