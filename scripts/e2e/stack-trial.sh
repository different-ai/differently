#!/usr/bin/env bash
# A guarded runbook for a trial of one stack in your own cloud account:
#
#   cloud estimate, cloud diff   read only
#   cloud apply --yes            billable: asks first
#   wait cluster                 read only, when the target gets a cluster
#   diff --stack                 read only
#   apply --stack                billable: asks first
#   wait healthy, wait address   read only
#   status                       read only
#
# Usage: scripts/e2e/stack-trial.sh CLOUD [-f FILE] ACCOUNT REGION [STACK]
#
# CLOUD is gcp, aws or azure. ACCOUNT is the Google Cloud project, the AWS
# account ID or the Azure subscription ID, and REGION its location: the
# setup file (FILE, differently.yaml by default) must have exactly one
# target with those three, so the script never bills an account you did not
# name. STACK is needed only when that target runs more than one.
# gcp-stack.sh, aws-stack.sh and azure-stack.sh pass CLOUD for you.
#
# Nothing billable runs without a "y" typed at the prompt. It never signs
# in for you, never writes the setup file and never deletes anything.
set -euo pipefail

usage() {
	sed -n '2,/^set -euo/p' "$0" | sed -e '$d' -e 's/^# \{0,1\}//' >&2
	exit 2
}
[ $# -ge 1 ] || usage
cloud=$1 file=differently.yaml
shift
if [ "${1:-}" = -f ] && [ $# -ge 2 ]; then
	file=$2
	shift 2
fi
[ $# -ge 2 ] && [ $# -le 3 ] || usage
account=$1 region=$2 stack=${3:-}

say() { printf '\n== %s\n' "$*" >&2; }
stop() {
	printf 'stopped: %s\n' "$*" >&2
	exit 1
}
# run prints a command, then runs it.
run() {
	printf '$ %s\n' "$*" >&2
	"$@"
}
# ask asks before a step that the cloud bills; anything but y is no.
ask() {
	printf '\n%s\n  %s\nRun it? [y/N] ' "$1" "$2" >&2
	local answer=""
	read -r answer || true
	[ "$answer" = y ] || [ "$answer" = yes ]
}
# has says whether this differently has a command, as its help lists it.
has() {
	local help
	help=$(differently help "$@" 2>/dev/null) || return 1
	grep -q "^  differently $* " <<<"$help"
}

for tool in differently jq; do
	command -v "$tool" >/dev/null || stop "$tool is not installed"
done

say "Signed in to $cloud?"
case $cloud in
gcp) signed_in=$(gcloud auth list --filter=status:ACTIVE --format='value(account)' 2>/dev/null || true) login="gcloud auth login" ;;
aws) signed_in=$(aws sts get-caller-identity --query Arn --output text 2>/dev/null || true) login="aws sso login (or aws configure)" ;;
azure) signed_in=$(az account show --query user.name --output tsv 2>/dev/null || true) login="az login" ;;
*) stop "CLOUD is gcp, aws or azure, not $cloud" ;;
esac
[ -n "$signed_in" ] || stop "not signed in to $cloud: run $login yourself, then run this again"
echo "signed in as $signed_in" >&2

say "Which target of $file is $cloud $account in $region?"
setup=$(differently config show "$file" -o json)
target=$(jq -r --arg c "$cloud" --arg a "$account" --arg r "$region" \
	'[.targets // {} | to_entries[] | select(.value.cloud == $c and .value.account == $a and .value.location == $r) | .key] |
	 if length == 1 then .[0] else empty end' <<<"$setup")
[ -n "$target" ] || stop "$file needs exactly one target with cloud: $cloud, account: $account, location: $region"
if [ -z "$stack" ]; then
	stack=$(jq -r --arg t "$target" \
		'[.stacks // {} | to_entries[] | select(.value.target == $t) | .key] | if length == 1 then .[0] else empty end' <<<"$setup")
	[ -n "$stack" ] || stop "name the stack: target $target runs none, or more than one"
fi
echo "target $target, stack $stack" >&2

say "What it costs (public reference rates; read only)"
run differently cloud estimate -f "$file" --target "$target"

say "What cloud apply would create (read only)"
plan=$(run differently cloud diff -f "$file" --target "$target" -o json)
jq -r '.targets[] | "\(.target) gets a \(.gets // "cluster"): \(.actions | length) step(s)", "  + \(.actions[]?.description)"' <<<"$plan" >&2
if [ "$(jq '[.targets[].actions | length] | add' <<<"$plan")" -gt 0 ]; then
	ask "cloud apply creates the target's cluster or network. Google Cloud, AWS or Azure bills it." \
		"differently cloud apply --yes -f $file --target $target" ||
		stop "nothing was created"
	run differently cloud apply --yes -f "$file" --target "$target"
fi
if [ "$(jq -r '.targets[0].gets' <<<"$plan")" = cluster ]; then
	run differently wait cluster "$target" -f "$file"
fi

say "What applying the stack would change (read only)"
if run differently diff -f "$file" --stack "$stack" --exit-code; then
	echo "the stack already matches $file" >&2
else
	ask "apply deploys the stack and the database, cache and buckets it needs. The cloud bills them." \
		"differently apply -f $file --stack $stack" ||
		stop "the stack was not deployed"
	run differently apply -f "$file" --stack "$stack"
fi

say "Waiting for the stack (read only)"
run differently wait healthy "$stack" -f "$file"
address=$(jq -r --arg s "$stack" '.stacks[$s].inputs.address // empty' <<<"$setup")
if [ -n "$address" ]; then
	# DNS and the certificate can take longer than the rest: a timeout here
	# is said, and the runbook goes on to status.
	run differently wait address "$address" --timeout 15m ||
		echo "$address does not answer over HTTPS yet: status says whether its DNS records match" >&2
fi
run differently status "$stack" -f "$file" || true

say "When you are done"
if has remove; then
	echo "  differently remove $stack -f $file    deletes the stack (it reviews first: differently remove --help)" >&2
else
	echo "  differently remove STACK deletes a stack once your CLI has it (differently help remove)" >&2
fi
if has cloud destroy; then
	echo "  differently cloud destroy $target -f $file    deletes what cloud apply made (it reviews first)" >&2
else
	echo "  differently cloud destroy TARGET deletes what cloud apply made once your CLI has it (differently help cloud)" >&2
fi
