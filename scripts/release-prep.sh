#!/bin/sh
# Prepares the pull request for a Differently release candidate, and checks
# that the files naming the current release agree on it.
#
#   scripts/release-prep.sh vX.Y.Z-rc.N   make the release prep edits
#   scripts/release-prep.sh --check       check the files name one release
#   scripts/release-prep.sh --files       list the files that name it
#
# The prep edits, run on a clean branch from origin/pre-release:
#   - each file in the list below names vX.Y.Z-rc.N where it named the
#     release before it. Test fixtures and example messages in cmd/ and
#     internal/ are not in the list and keep the version they name;
#   - CHANGELOG.md gets "## [X.Y.Z-rc.N] — release candidate" under the
#     Unreleased heading, so the entries listed there become this release's;
#   - docs/release/vX.Y.Z-readiness.md gets an intro line and a
#     "## vX.Y.Z-rc.N preparation" section listing the commits merged since
#     the previous tag, with TODO(release-prep) where a person writes what
#     the candidate is for and what was verified.
# It refuses on a working tree that is not clean, on a version that is not
# the one after the release the files name, and when that release's tag is
# not in this branch's history. It commits, tags and pushes nothing.
#
# --check (`make release-versions`, CI's "release versions" job) fails when a
# listed file does not name the release in the chart's appVersion or still
# names the candidate before it, when CHANGELOG.md has no heading for that
# release, or when the readiness page has no intro line or section for it or
# still says TODO(release-prep). A note about a past release that has to stay
# in a listed file names it in a way the next prep would not replace: these
# files name the current release only.
set -eu
cd "$(dirname "$0")/.."
export LC_ALL=C

repo=different-ai/differently
chart=deploy/helm/differently/Chart.yaml
changelog=CHANGELOG.md
marker='TODO(release-prep)'
files="README.md
deploy/compose/compose.yaml
$chart
docs/deploy/air-gapped.md
docs/deploy/day-2.md
docs/deploy/docker.md
docs/deploy/kubernetes.md
docs/deploy/single-vm.md
docs/guides/agents.md
install.sh
sdk/python/README.md
sdk/typescript/README.md
site/src/pages/index.astro
site/src/pages/why-open.astro"

die() {
	printf 'release-prep: %s\n' "$*" >&2
	exit 1
}

# X.Y.Z or X.Y.Z-rc.N, without the tag's leading v.
valid() {
	printf '%s\n' "$1" | grep -Eqx '(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.[1-9][0-9]*)?'
}
core() { printf '%s\n' "${1%%-*}"; }
rc() {
	case $1 in
	*-rc.*) printf '%s\n' "${1##*-rc.}" ;;
	*) printf '\n' ;;
	esac
}

# The releases allowed to follow $1: the next candidate of an X.Y.Z-rc.N,
# or the first candidate of the next patch, minor or major after an X.Y.Z.
following() {
	c=$(core "$1")
	major=${c%%.*} rest=${c#*.}
	minor=${rest%%.*} patch=${rest#*.}
	n=$(rc "$1")
	if [ -n "$n" ]; then
		printf '%s\n' "$c-rc.$((n + 1))"
	else
		printf '%s\n' "$major.$minor.$((patch + 1))-rc.1" "$major.$((minor + 1)).0-rc.1" "$((major + 1)).0.0-rc.1"
	fi
}

# An extended regular expression that finds version $1 and not a longer one
# (0.1.0-rc.1 is not in 0.1.0-rc.10, nor 0.1.0 in 10.1.0).
version_re() {
	printf '(^|[^0-9.])%s([^0-9]|$)\n' "$(printf '%s' "$1" | sed 's/\./\\./g')"
}

chart_version() {
	sed -n 's/^appVersion: "\(.*\)"$/\1/p' "$chart"
}

readiness() { printf 'docs/release/v%s-readiness.md\n' "$(core "$1")"; }

check() {
	version=$(chart_version)
	[ -n "$version" ] || die "$chart has no appVersion"
	valid "$version" || die "$chart names appVersion \"$version\", which is not a version such as 0.1.0-rc.1"
	failed=0
	fail() {
		printf 'release-versions: %s\n' "$*" >&2
		failed=1
	}
	re=$(version_re "$version")
	n=$(rc "$version")
	before=
	[ -z "$n" ] || [ "$n" -le 1 ] || before=$(core "$version")-rc.$((n - 1))
	count=0
	for f in $files; do
		count=$((count + 1))
		if [ ! -f "$f" ]; then
			fail "$f is missing"
			continue
		fi
		grep -Eq "$re" "$f" || fail "$f does not name $version, the release in the chart's appVersion"
		if [ -n "$before" ]; then
			lines=$(grep -En "$(version_re "$before")" "$f" | cut -d: -f1 | paste -sd, -)
			[ -z "$lines" ] || fail "$f still names $before, the candidate before $version (line $lines)"
		fi
	done
	grep -Eq '^## \[Unreleased\]' "$changelog" || fail "$changelog has no \"## [Unreleased]\" heading"
	grep -Fq "## [$version]" "$changelog" || fail "$changelog has no \"## [$version]\" heading"
	if [ -n "$n" ]; then
		page=$(readiness "$version")
		if [ ! -f "$page" ]; then
			fail "$page is missing"
		else
			grep -Eq "^RC\\.$n is the candidate for " "$page" || fail "$page has no intro line starting \"RC.$n is the candidate for\""
			grep -Fqx "## v$version preparation" "$page" || fail "$page has no \"## v$version preparation\" section"
			lines=$(grep -Fn "$marker" "$page" | cut -d: -f1 | paste -sd, -)
			[ -z "$lines" ] || fail "$page still says $marker (line $lines): write what it asks for"
		fi
	fi
	[ "$failed" = 0 ] || return 1
	printf 'release-versions: the %s files name %s\n' "$count" "$version"
}

prep() {
	tag=$1
	case $tag in
	v*) new=${tag#v} ;;
	*) die "name the release as its tag, such as v0.1.0-rc.10" ;;
	esac
	valid "$new" && [ -n "$(rc "$new")" ] || die "$tag is not a release candidate such as v0.1.0-rc.10"

	git rev-parse --is-inside-work-tree >/dev/null 2>&1 || die "run this in a git checkout"
	dirty=$(git status --porcelain)
	[ -z "$dirty" ] || die "the working tree is not clean; commit or remove these first:
$dirty"

	check >/dev/null || die "fix the files above before preparing $tag"
	prev=$(chart_version)
	following "$prev" | grep -Fqx "$new" ||
		die "$tag does not follow v$prev, the release the files name; the next is $(following "$prev" | sed 's/^/v/' | paste -sd' ' - | sed 's/ / or /g')"
	git rev-parse -q --verify "refs/tags/v$prev" >/dev/null ||
		die "the tag v$prev is not in this checkout; run: git fetch origin --tags"
	git merge-base --is-ancestor "v$prev" HEAD ||
		die "v$prev is not in this branch's history; branch from origin/pre-release"
	! git rev-parse -q --verify "refs/tags/$tag" >/dev/null || die "$tag is already tagged"
	! grep -Fq "## [$new]" "$changelog" || die "$changelog already has a heading for $new"
	perl -0777 -ne 'exit(/^## \[Unreleased\][^\n]*\n\n/m ? 0 : 1)' "$changelog" ||
		die "$changelog has no \"## [Unreleased]\" heading followed by a blank line"

	n=$(rc "$new")
	page=$(readiness "$new")
	if [ -f "$page" ]; then
		pn=$(rc "$prev")
		[ -n "$pn" ] && [ "$(core "$prev")" = "$(core "$new")" ] ||
			die "$page exists, but v$prev is not a candidate of $(core "$new")"
		grep -Eq '^## ' "$page" || die "$page has no section to put the new one above"
	fi

	# The version strings.
	for f in $files; do
		OLD=$prev NEW=$new perl -pi -e 's/(?<![0-9.])\Q$ENV{OLD}\E(?![0-9])/$ENV{NEW}/g' "$f"
	done

	# The changelog: what is under Unreleased becomes this release's.
	HEADING="## [$new] — release candidate" \
		perl -0777 -pi -e 's/^(## \[Unreleased\][^\n]*\n\n)/$1$ENV{HEADING}\n\n/m' "$changelog"

	# The readiness page: an intro line and a section to finish.
	commits=$(git log --first-parent --no-merges --reverse --format=%s "v$prev..HEAD" |
		REPO=$repo perl -pe 's{^(.*) \(#(\d+)\)$}{- $1 ([#$2](https://github.com/$ENV{REPO}/pull/$2))} or s/^/- /')
	[ -n "$commits" ] || commits="- $marker: nothing was merged since v$prev."
	section="## v$new preparation

$marker: what this candidate is for and what it adds, in a paragraph or a short list. Keep only the changes below that a person installing it needs to know about.

Merged since v$prev ([compare](https://github.com/$repo/compare/v$prev...v$new)):

$commits

Verified before tagging:

- $marker: what ran, and where.

Not verified in this candidate: $marker.

"
	if [ -f "$page" ]; then
		pn=$(rc "$prev")
		INTRO="RC.$n is the candidate for $marker. RC.$pn was the candidate for " PN=$pn \
			perl -pi -e 's/^RC\.\Q$ENV{PN}\E is the candidate for /$ENV{INTRO}/' "$page"
		SECTION=$section perl -0777 -pi -e 's/^## /$ENV{SECTION}## /m' "$page"
	else
		mkdir -p "$(dirname "$page")"
		printf '# Differently v%s release readiness\n\nRC.%s is the candidate for %s.\n\n%s' \
			"$(core "$new")" "$n" "$marker" "$section" | sed '$d' >"$page"
	fi

	git --no-pager diff --stat
	git ls-files --others --exclude-standard
	notes=$(git grep -n 'Remove this note in the release that ships' -- ':!scripts/release-prep.sh' ':!docs/maintaining.md' || true)
	cat <<EOF

Prepared $tag from v$prev. Next:
  - Finish $page: replace each $marker.
    \`make release-versions\` fails until none is left.
  - Read the diff. A line that names v$prev as a past release, not as the
    current one, now says $tag: put it back.
EOF
	if [ -n "$notes" ]; then
		cat <<EOF
  - Remove these version notes: $tag ships the commands they are about.
$(printf '%s\n' "$notes" | sed 's/^/      /')
EOF
	fi
	cat <<EOF
  - Commit with \`git commit -s\` as "chore(release): prepare $tag" and open
    the pull request against pre-release. Once it merges, tag the merge
    commit (git tag -s $tag -m $tag <merge commit>) and push the tag. The
    release workflow publishes the release, then publishes the site again.
EOF
}

usage() { die "usage: scripts/release-prep.sh vX.Y.Z-rc.N | --check | --files"; }

[ $# -eq 1 ] || usage
case $1 in
--check) check ;;
--files) printf '%s\n' "$files" ;;
-*) usage ;;
*) prep "$1" ;;
esac
