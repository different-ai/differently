#!/bin/sh
# Runs the Go tests in parts, so that CI's runners share them.
#
#   .github/scripts/go-test.sh packages   every package but ./cmd/differently
#   .github/scripts/go-test.sh cli N M    part N of M of ./cmd/differently
#   .github/scripts/go-test.sh all        both, on one machine (`make test-fast`)
#
# ./cmd/differently holds several hundred tests that run one after another
# and takes six minutes alone, with or without the race detector, which is
# longer than every other package together. Its tests are dealt out like
# cards, the Nth of every M in the order `go test -list` prints them, so the
# parts are the same size, a slow file's tests are spread over all of them,
# and the M parts together are every test, each exactly once.
#
# GO_TEST_FLAGS adds flags (CI's deep run passes -race). Without it the tests
# run without the race detector: that is the quick run a merge waits for.
set -eu
cd "$(dirname "$0")/../.."

cli=./cmd/differently
# shellcheck disable=SC2086 # GO_TEST_FLAGS is a list of flags
run() { go test -count=1 ${GO_TEST_FLAGS:-} "$@"; }

packages() {
	# shellcheck disable=SC2046 # one argument for each package
	run $(go list ./... | grep -v '/cmd/differently$')
}

part() {
	n=$1 m=$2
	[ "$n" -ge 1 ] && [ "$n" -le "$m" ] || {
		echo "go-test: part $n of $m does not exist" >&2
		exit 2
	}
	# shellcheck disable=SC2086
	names=$(go test ${GO_TEST_FLAGS:-} -list '.' "$cli" | grep -E '^(Test|Example|Fuzz)' |
		awk -v n="$n" -v m="$m" 'NR % m == n % m')
	[ -n "$names" ] || {
		echo "go-test: part $n of $m of $cli holds no test" >&2
		exit 1
	}
	echo "part $n of $m: $(printf '%s\n' "$names" | wc -l | tr -d ' ') tests of $cli"
	run -run "^($(printf '%s\n' "$names" | paste -sd '|' -))\$" "$cli"
}

case "${1:-}" in
packages) packages ;;
cli) part "${2:?part number}" "${3:?number of parts}" ;;
all)
	packages
	run "$cli"
	;;
*)
	sed -n '2,6p' "$0" >&2
	exit 2
	;;
esac
