#!/bin/sh
# Prepares the pull request for a Differently release candidate, and checks
# that the files naming the current release agree on it.
#
#   scripts/release-prep.sh vX.Y.Z-rc.N   make the release prep edits
#   scripts/release-prep.sh --check       check the files name one release
#   scripts/release-prep.sh --files       list the files that name it
#
# The prep edits, run on a clean branch from origin/pre-release:
#   - at each spot in the table below, the files name vX.Y.Z-rc.N instead of
#     the release before it. Nothing else in them changes, so a line naming a
#     past release keeps it, and test fixtures and example messages in cmd/
#     and internal/ are not in the table at all;
#   - CHANGELOG.md gets "## [X.Y.Z-rc.N] — release candidate" under the
#     Unreleased heading, so the entries listed there become this release's.
#     A subsection heading that pull requests repeated there ("### Added"
#     once for each) becomes one, with every entry in the order it had;
#   - docs/release/vX.Y.Z-readiness.md gets an intro line and a
#     "## vX.Y.Z-rc.N preparation" section listing the commits merged since
#     the previous tag, with TODO(release-prep) where a person writes what
#     the candidate is for and what was verified.
# It refuses on a working tree that is not clean, on a branch that does not
# hold the tip of pre-release (it fetches it from origin first), on a
# version that is not the one after the release the files name, and when
# that release's tag is not in this branch's history. Beside that fetch it
# only edits files: it commits, tags and pushes nothing.
#
# --check (`make release-versions`, CI's "release versions" job) fails when a
# spot in the table names another version than the chart's appVersion or
# matches no line, when CHANGELOG.md has no heading for that release, or when
# the readiness page has no intro line or section for it or still says
# TODO(release-prep).
set -eu
cd "$(dirname "$0")/.."
export LC_ALL=C

repo=different-ai/differently
chart=deploy/helm/differently/Chart.yaml
changelog=CHANGELOG.md
marker='TODO(release-prep)'
tab=$(printf '\t')

# Where the files name the current release: a file, a tab, and an extended
# regular expression in which @V@ stands for the version, without its leading
# v. Every match must name the chart's appVersion, and every line must match
# at least once. When a page starts naming the current release, add it here.
spots=$(
	cat <<'EOF'
README.md	Pre-release \(\[`v@V@`\]
deploy/compose/compose.yaml	differently-server:@V@
deploy/compose/compose.yaml	DIFFERENTLY_VERSION:-@V@\}
deploy/helm/differently/Chart.yaml	^appVersion: "@V@"
docs/deploy/air-gapped.md	differently-(server|cli|console):@V@
docs/deploy/air-gapped.md	/\$img:@V@
docs/deploy/day-2.md	differently-server:@V@
docs/deploy/docker.md	differently-server:@V@
docs/deploy/docker.md	`DIFFERENTLY_VERSION` \| `@V@`
docs/deploy/docker.md	DIFFERENTLY_VERSION=@V@
docs/deploy/kubernetes.md	differently-@V@\.tgz
docs/deploy/single-vm.md	^VERSION=@V@
docs/deploy/single-vm.md	DIFFERENTLY_VERSION=v@V@
docs/guides/agents.md	--branch v@V@
docs/guides/agents.md	differently\.git@v@V@#
install.sh	e\.g\. v@V@
install.sh	DIFFERENTLY_VERSION=v@V@
install.sh	such as v@V@
sdk/python/differently/_version.py	^RELEASE = "@V@"
sdk/python/README.md	release `v@V@`
sdk/python/README.md	differently\.git@v@V@#
sdk/typescript/README.md	--branch v@V@
sdk/typescript/package-lock.json	^  "version": "@V@"
sdk/typescript/package.json	^  "version": "@V@"
sdk/typescript/src/http.ts	SDK_VERSION = "@V@"
site/src/pages/index.astro	const version = 'v@V@'
site/src/pages/why-open.astro	const version = 'v@V@'
EOF
)
files=$(printf '%s\n' "$spots" | cut -f1 | uniq)
# The lockfile names the SDK's version a second time, on a line that looks like
# any dependency's. No spot can tell it apart, so it is found by the package's
# name on the line above.
lock=sdk/typescript/package-lock.json
lock_name='"name": "\@differently/sdk",\n\s+"version": "'
# A version where a spot names one, whatever it is.
any_version='[0-9]+\.[0-9]+\.[0-9]+(-[a-z]+\.[0-9]+)?'

die() {
	printf 'release-prep: %s\n' "$*" >&2
	exit 1
}

failed=0
fail() {
	printf 'release-versions: %s\n' "$*" >&2
	failed=1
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

# An extended regular expression that finds a mention of version $1 and not
# of a longer one: 0.1.0-rc.1 is not in 0.1.0-rc.10 or 10.1.0-rc.1, and 0.1.0
# is not in v0.1.0-rc.1 or v0.1.0-readiness.md.
mention_re() {
	printf '(^|[^0-9.])%s([^0-9A-Za-z-]|-[^0-9A-Za-z]|$)\n' "$(printf '%s' "$1" | sed 's/\./\\./g')"
}

chart_version() {
	sed -n 's/^appVersion: "\(.*\)"$/\1/p' "$chart"
}

readiness() { printf 'docs/release/v%s-readiness.md\n' "$(core "$1")"; }

# Fails for every listed file that is missing and every spot that does not
# name version $1.
spots_check() {
	for f in $files; do
		[ -f "$f" ] || fail "$f is missing"
	done
	while IFS=$tab read -r f pattern; do
		[ -f "$f" ] || continue
		found=$(grep -noE -e "${pattern%%@V@*}$any_version${pattern#*@V@}" "$f" || true)
		if [ -z "$found" ]; then
			fail "$f: no line matches /$pattern/; if the page changed, change its spot in scripts/release-prep.sh"
			continue
		fi
		wrong=$(printf '%s\n' "$found" | while IFS=: read -r line match; do
			v=$(printf '%s\n' "$match" | grep -oE "$any_version" | head -n 1)
			[ "$v" = "$1" ] || printf 'release-versions: %s:%s names %s, not %s\n' "$f" "$line" "$v" "$1"
		done)
		if [ -n "$wrong" ]; then
			printf '%s\n' "$wrong" >&2
			failed=1
		fi
	done <<EOF
$spots
EOF
	if [ -f "$lock" ]; then
		for v in $(NAME=$lock_name perl -0777 -ne 'print "$1\n" while /$ENV{NAME}([^"]+)"/g' "$lock"); do
			[ "$v" = "$1" ] || fail "$lock names $v for the SDK, not $1"
		done
	fi
}

check() {
	version=$(chart_version)
	[ -n "$version" ] || die "$chart has no appVersion"
	valid "$version" || die "$chart names appVersion \"$version\", which is not a version such as 0.1.0-rc.1"
	failed=0
	spots_check "$version"
	grep -Eq '^## \[Unreleased\]' "$changelog" || fail "$changelog has no \"## [Unreleased]\" heading"
	grep -Fq "## [$version]" "$changelog" || fail "$changelog has no \"## [$version]\" heading"
	n=$(rc "$version")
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
	printf 'release-versions: the %s files name %s\n' "$(printf '%s\n' "$files" | wc -l | tr -d ' ')" "$version"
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
	# On an old copy of pre-release the readiness page would miss what was
	# merged since. The refspec is explicit so that a clone of one branch
	# gets origin/pre-release too.
	git fetch -q origin +refs/heads/pre-release:refs/remotes/origin/pre-release ||
		die "could not fetch pre-release from origin; a candidate is prepared on its tip"
	git merge-base --is-ancestor refs/remotes/origin/pre-release HEAD ||
		die "this branch does not hold the tip of origin/pre-release, $(git log -1 --format='%h "%s"' refs/remotes/origin/pre-release); rebase onto it or branch from it again"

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

	# The version, at each spot and nowhere else.
	while IFS=$tab read -r f pattern; do
		PRE=${pattern%%@V@*} POST=${pattern#*@V@} OLD=$prev NEW=$new perl -pi -e \
			's/(?:$ENV{PRE})\K\Q$ENV{OLD}\E(?![0-9A-Za-z]|-[0-9A-Za-z])(?=$ENV{POST})/$ENV{NEW}/g' "$f"
	done <<EOF
$spots
EOF
	NAME=$lock_name OLD=$prev NEW=$new perl -0777 -pi -e 's/$ENV{NAME}\K\Q$ENV{OLD}\E(?=")/$ENV{NEW}/g' "$lock"
	failed=0
	spots_check "$new"
	[ "$failed" = 0 ] || die "after the edits a spot above does not name $new; git checkout -- . undoes this run"

	# The changelog: what is under Unreleased becomes this release's. Each
	# pull request adds its own "### Added" or "### Fixed" there, and merging
	# them one after another keeps both sides; the entries of a repeated
	# heading join its first one, in the order they appear. A section without
	# a repeated heading is left as it is. The headings merged are printed.
	merged=$(perl -0777 -pi -e '
		s{^(## \[Unreleased\][^\n]*\n)(.*?)(?=^## |\z)}{$1 . merge($2)}mse;
		sub merge {
			my ($section) = @_;
			my ($pre, $cur, @order, %count, %bodies) = ("");
			for my $line (split /^/m, $section) {
				if ($line =~ /^### +(.*?)\s*$/) {
					$cur = $1;
					push @order, $cur unless $count{$cur}++;
					push @{$bodies{$cur}}, "";
				} elsif (defined $cur) {
					$bodies{$cur}[-1] .= $line;
				} else {
					$pre .= $line;
				}
			}
			my @repeated = grep { $count{$_} > 1 } @order;
			return $section unless @repeated;
			print STDOUT "### $_ ($count{$_})\n" for @repeated;
			my $out = $pre;
			for my $h (@order) {
				my @entries;
				for (@{$bodies{$h}}) {
					next unless /\S/;
					(my $body = $_) =~ s/\A\s*\n//;
					$body =~ s/\s*\z/\n/;
					push @entries, $body;
				}
				$out .= "### $h\n\n" . join("\n", @entries) . (@entries ? "\n" : "");
			}
			return $out;
		}
	' "$changelog")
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
	left=$(for f in $files; do grep -nE "$(mention_re "$prev")" "$f" | sed "s|^|$f:|"; done)
	notes=$(git grep -n 'Remove this note in the release that ships' -- ':!scripts/release-prep.sh' ':!docs/maintaining.md' || true)
	cat <<EOF

Prepared $tag from v$prev. Next:
  - Finish $page: replace each $marker.
    \`make release-versions\` fails until none is left.
  - Read the diff.
EOF
	if [ -n "$merged" ]; then
		cat <<EOF
  - Under Unreleased, $changelog had these headings more than once; each
    is one now, with its entries in the order they had:
    $(printf '%s\n' "$merged" | paste -sd, - | sed 's/,/, /g').
EOF
	fi
	if [ -n "$left" ]; then
		cat <<EOF
  - These lines still name v$prev. That is right for a past release; a
    line that should name the current one needs a spot in
    scripts/release-prep.sh (then run it again on a clean tree):
$(printf '%s\n' "$left" | cut -c1-160 | sed 's/^/      /')
EOF
	fi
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
