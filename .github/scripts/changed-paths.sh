#!/bin/sh
# Prints the paths a pull request changes, one per line, for changes.sh.
#
#   .github/scripts/changed-paths.sh [BASE [HEAD]]   default HEAD^1 and HEAD,
#                                                    a pull request's merge commit
#
# A file that names the current release (scripts/release-prep.sh --files) is
# left out when nothing in it changed but that release's version: the prep
# pull request of a release candidate renames the release in the Compose
# file, the chart, install.sh and the website, and those edits are checked by
# `make release-versions`, not by starting clusters. Only the two versions
# the chart names at BASE and at HEAD count as "the version": any other
# change in such a file, another image's tag included, keeps the path.
set -eu
cd "$(dirname "$0")/../.."
export LC_ALL=C

base=${1:-HEAD^1} head=${2:-HEAD}
chart=deploy/helm/differently/Chart.yaml

# The chart's appVersion at a commit, with its dots escaped for sed.
app_version() {
	git show "$1:$chart" 2>/dev/null | sed -n 's/^appVersion: "\(.*\)"$/\1/p' | sed 's/[.]/\\./g'
}
# A file at a commit with that commit's release version replaced.
without_version() {
	git show "$1:$3" 2>/dev/null | sed "s/$2/@V@/g"
}

old=$(app_version "$base")
new=$(app_version "$head")
listed=$(scripts/release-prep.sh --files)

git diff --name-only "$base" "$head" | while IFS= read -r f; do
	if [ -n "$old" ] && [ -n "$new" ] && [ "$old" != "$new" ] &&
		printf '%s\n' "$listed" | grep -qxF "$f" &&
		git cat-file -e "$base:$f" 2>/dev/null && git cat-file -e "$head:$f" 2>/dev/null &&
		[ "$(without_version "$base" "$old" "$f")" = "$(without_version "$head" "$new" "$f")" ]; then
		echo "$f names $new where it named $old and changes nothing else" | sed 's/\\//g' >&2
		continue
	fi
	printf '%s\n' "$f"
done
