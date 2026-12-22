#!/bin/sh
# Proves `differently up` on a real Docker host the way a person meets it:
# an empty home, the CLI alone, one command, a first sandbox, then status,
# a second run, stop, start and delete (docs/deploy/docker.md).
#
#   test/up/check.sh DIR            DIR holds the differently program to test
#   test/up/check.sh DIR --gvisor   the setup for code nobody trusts, with
#                                   probes from inside; the host needs runsc
#
# DIFFERENTLY_IMAGE and DIFFERENTLY_VERSION choose the server image, as they
# do for the Compose file (`make up-check-built` uses one built from this
# checkout). Needs docker and jq. A Docker host that already has a
# Differently stack is refused by up itself, and is left alone.
set -eu

bin=$(cd "${1:?usage: test/up/check.sh DIR [--gvisor]}" && pwd)
trust=trusted
services=2
if [ "${2:-}" = --gvisor ]; then
	trust=untrusted
	services=3
fi
PATH=$bin:$PATH
export DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}"
work=$(mktemp -d)
HOME=$work/home
mkdir "$HOME"
export HOME PATH
unset XDG_CONFIG_HOME DIFFERENTLY_HOME DIFFERENTLY_URL DIFFERENTLY_API_KEY DIFFERENTLY_PROJECT 2>/dev/null || true
folder=$HOME/.differently/up

step() { printf '\n== %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}
cleanup() {
	status=$?
	trap - EXIT INT TERM
	if [ -e "$folder/up.json" ]; then
		if [ "$status" -ne 0 ]; then
			(cd "$folder" && docker compose ps -a && docker compose logs --no-color --tail 200) || true
		fi
		# Only what this home's up made.
		(cd "$folder" && docker compose down --volumes) >/dev/null 2>&1 || true
	fi
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# up ARGS... runs it with --json; $answer is what it said and $code its exit.
up() {
	code=0
	answer=$(differently up "$@" --json) || code=$?
	[ "$(printf '%s' "$answer" | jq -r .exit)" = "$code" ] || fail "up $* exited $code and said: $answer"
}
want() { # EXPRESSION: true for $answer
	printf '%s' "$answer" | jq -e "$1" >/dev/null || fail "not $1 in: $answer"
}

if [ "$trust" = untrusted ]; then
	step "a machine has one gVisor stack: another one's network is left alone"
	docker network create differently-sandboxes >/dev/null
	up --where here --code untrusted --yes
	docker network rm differently-sandboxes >/dev/null
	want '.exit == 1 and .reasons[0].code == "stack-exists"'
elif ! docker info --format '{{json .Runtimes}}' | jq -e 'has("runsc")' >/dev/null; then
	step "code nobody trusts is refused on plain containers"
	up --where here --code untrusted --yes
	[ "$code" = 1 ] || fail "exit $code"
	want '.reasons[0].code == "not-isolated" and (.reasons[0].text | contains("runsc"))'
fi

step "without --yes it shows a plan and makes nothing"
up --where here --code "$trust"
[ "$code" = 3 ] || fail "exit $code"
want '.state == "planned" and .plan.setup == "docker"'
if [ "$trust" = untrusted ]; then
	want '(.plan.isolation | contains("gVisor")) and (.plan.internet | startswith("off."))'
else
	want '(.plan.isolation | contains("plain container")) and .plan.internet == null'
fi
[ ! -e "$folder" ] || fail "a plan made $folder"

step "one command: a running server and a first sandbox"
echo "images here before: $(docker image ls --format '{{.Repository}}:{{.Tag}}' | grep -e opensandbox/ -e differently-server -e '^debian:' | tr '\n' ' ')"
before=$(docker ps -q | wc -l)
up --where here --code "$trust" --yes
printf '%s\n' "$answer"
[ "$code" = 0 ] || fail "exit $code"
want '.state == "running" and .firstSandbox.output == "hello" and .firstSandbox.deleted'
if [ "$trust" = untrusted ]; then
	want '(.isolation | contains("gVisor")) and (.isolation | contains("no internet access"))'
	[ "$(grep -c '^COMPOSE_PROFILES=gvisor$' "$folder/.env")" = 1 ] || fail ".env does not turn gVisor on"
else
	want '.isolation | contains("run commands in another")'
	! grep -q COMPOSE_PROFILES "$folder/.env" || fail ".env has a Compose profile"
fi
echo "took $(printf '%s' "$answer" | jq .tookSeconds) s from the yes to a deleted first sandbox"
address=$(printf '%s' "$answer" | jq -r .url)
project=$(printf '%s' "$answer" | jq -r .project)
curl -fsS "$address/healthz"
echo
published=$(cd "$folder" && docker compose port server 8080)
[ "http://$published" = "$address" ] || fail "the API is published on $published, not only on $address"
case $published in 127.0.0.1:*) ;; *) fail "the API is published on $published" ;; esac

step "its files are the owner's alone, and no output holds a secret"
[ -z "$(find "$folder" -perm -004 -o -perm -040)" ] || fail "others can read: $(find "$folder" -perm -004 -o -perm -040)"
for name in DIFFERENTLY_BOOTSTRAP_TOKEN DIFFERENTLY_SECRETS_KEY OPENSANDBOX_API_KEY; do
	secret=$(sed -n "s/^$name=//p" "$folder/.env")
	[ -n "$secret" ] || fail "$name is empty"
	case $answer in *"$secret"*) fail "the answer holds $name" ;; esac
done

step "the CLI works with no flags, and the sandbox containers go"
[ "$(differently run -- echo again)" = again ] || fail "differently run"
# reaches ADDRESS PORT: whether a sandbox can open a connection to it.
reaches() {
	[ "$(differently run -- bash -c "timeout 6 bash -c 'exec 3<>/dev/tcp/$1/$2' 2>/dev/null && echo open || echo blocked")" = open ]
}
if [ "$trust" = untrusted ]; then
	differently run -- cat /proc/version | grep -i gvisor || fail "a sandbox's kernel is not gVisor's"
	! reaches 1.1.1.1 443 || fail "a sandbox reaches the internet"
	echo "1.1.1.1:443 blocked"
fi
tries=0
while [ "$(docker ps -q | wc -l)" -gt $((before + services)) ]; do
	tries=$((tries + 1))
	[ "$tries" -lt 30 ] || fail "a sandbox's container is still there: $(docker ps)"
	sleep 1
done

step "a second run changes nothing"
sum=$(cat "$folder/.env" "$folder/compose.yaml" | cksum)
up
want ".ok and .project == \"$project\" and .firstSandbox == null"
[ "$sum" = "$(cat "$folder/.env" "$folder/compose.yaml" | cksum)" ] || fail "a second run changed its files"

step "stop keeps the records, and up brings them back"
up stop
want '.ok and .state == "stopped"'
up status
[ "$code" = 1 ] || fail "status of a stopped setup exits $code"
up
want ".ok and .project == \"$project\""
up status
want '.ok and .pools[0].health == "healthy"'

if [ "$trust" = untrusted ]; then
	step "the internet, turned on the way the plan says"
	echo SANDBOX_INTERNET_DNS=1.1.1.1 >>"$folder/.env"
	up stop
	up
	want '.ok and (.isolation | contains("public internet address"))'
	reaches example.com 443 || fail "a sandbox does not reach the internet"
	! reaches 169.254.169.254 80 || fail "a sandbox reaches cloud metadata"
	echo "example.com:443 open, 169.254.169.254:80 blocked"
fi

step "delete needs a yes, and takes everything it made"
up stop --delete-data
[ "$code" = 3 ] || fail "exit $code"
up stop --delete-data --yes
want '.ok and .state == "none"'
if [ "$trust" = untrusted ]; then
	want '.reasons | map(.code) | index("network-rules-kept") != null'
	[ -z "$(docker network ls -q --filter name=differently-sandboxes)" ] || fail "the sandboxes' network is left"
fi
[ ! -e "$folder" ] || fail "$folder is still there"
[ -z "$(docker ps -aq --filter label=com.docker.compose.project=differently-up)" ] || fail "containers are left"
[ -z "$(docker volume ls -q --filter name=differently-up_)" ] || fail "a volume is left"

step "ok"
