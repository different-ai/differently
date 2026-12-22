#!/bin/sh
# Proves deploy/compose/compose.yaml the way a user meets it: the file alone
# in an empty directory, the secrets made with the commands the guide prints
# (docs/deploy/docker.md), `docker compose up`, then one sandbox created,
# used and deleted with the CLI in the server image, and the state still
# there after the stack is recreated.
#
#   test/compose/check.sh                  the published image the file names
#   test/compose/check.sh --sqlite         exercise the SQLite store on the same volume
#   test/compose/check.sh --gvisor         every sandbox under gVisor and cut off
#                                          (COMPOSE_PROFILES=gvisor), with probes
#                                          from inside; the host needs runsc
#   test/compose/check.sh --runsc-install  print the guide's commands for runsc
#   test/compose/check.sh --static         only the checks that need no Docker
#   test/compose/check.sh --default-image  print the image the file names
#
# DIFFERENTLY_IMAGE and DIFFERENTLY_VERSION choose another image, as they do
# for the Compose file (`make compose-check-built` uses one built from this
# checkout). DOCKER_CONTEXT chooses the Docker host.
set -eu

repo=$(cd "$(dirname "$0")/../.." && pwd)
file=$repo/deploy/compose/compose.yaml
guide=$repo/docs/deploy/docker.md

step() { printf '\n== %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}

# --- Checks that need no Docker ---------------------------------------------

default_image=$(sed -n 's/^ *image: "\${DIFFERENTLY_IMAGE:-\([^}]*\)}:\${DIFFERENTLY_VERSION:-\([^}]*\)}"$/\1:\2/p' "$file")
[ -n "$default_image" ] || fail "cannot read the default image from $file"
if [ "${1:-}" = "--default-image" ]; then
	echo "$default_image"
	exit 0
fi

if [ "${1:-}" = "--runsc-install" ]; then
	block=$(awk '
		/<!-- test\/compose\/check.sh --runsc-install prints the next block -->/ { want = 1; next }
		want && /^```/ { fence++; next }
		want && fence == 1 { print }
		fence == 2 { exit }' "$guide")
	[ -n "$block" ] || fail "cannot find the runsc commands in $guide"
	printf '%s\n' "$block"
	exit 0
fi

step "the guide and the file name the same image and the same secrets commands"
# The fenced block after the marker comment in the guide.
secrets=$(awk '
	/<!-- test\/compose\/check.sh runs the next block -->/ { want = 1; next }
	want && /^```/ { fence++; next }
	want && fence == 1 { print }
	fence == 2 { exit }' "$guide")
[ -n "$secrets" ] || fail "cannot find the secrets block in $guide"
header=$(sed -n 's/^#      //p' "$file" | sed -n '/^img=/,/^fi$/p')
[ "$header" = "$secrets" ] || fail "the secrets commands at the top of compose.yaml and in docs/deploy/docker.md differ"
printf '%s\n' "$secrets" | grep -qx "img=$default_image" ||
	fail "the guide's secrets block does not use $default_image, the image compose.yaml defaults to"
# A release changes the version in one place and the lint finds the rest:
# every image the guide or the file names, and the default in the guide's
# settings table.
tag=${default_image##*:}
named=$(grep -ho 'differently-server:[A-Za-z0-9._-]*' "$guide" "$file" | sort -u)
[ "$named" = "differently-server:$tag" ] ||
	fail "the guide and compose.yaml name other images than differently-server:$tag: $(printf '%s' "$named" | tr '\n' ' ')"
grep -q "^| \`DIFFERENTLY_VERSION\` | \`$tag\` |" "$guide" ||
	fail "the settings table in the guide does not give $tag as the default DIFFERENTLY_VERSION"
echo "default image: $default_image"

# The end-to-end stack (test/e2e) is where these services are tested in
# depth. The two files stay separate, so check that this one runs the same
# images and runtime settings. Its Postgres is left out: that stack tests the
# shared store, and this one keeps its records in a volume.
step "the Compose runtime reaches the host bridge used for sandbox ports"
grep -Fq 'host.docker.internal:${SANDBOX_BRIDGE_GATEWAY:-172.17.0.1}' "$file" ||
    fail "OpenSandbox must resolve sandbox ports on the Docker bridge"
grep -Fq 'publish_host = "${SANDBOX_PUBLISH_HOST:-${SANDBOX_BRIDGE_GATEWAY:-172.17.0.1}}"' "$file" ||
    fail "sandbox ports must default to the bridge address"

step "the same images and runtime settings as the end-to-end stack"
for src in test/e2e/compose.yaml test/e2e/config.yaml test/opensandbox/config.toml; do
	[ -f "$repo/$src" ] || fail "$src is missing"
	settings=$(grep -E '^[[:space:]]*(image|execd_image|lineEndings|network_mode|host_ip|drop_capabilities|no_new_privileges|pids_limit|resolve_internal|isolation|mode)[[:space:]]*[:=]' "$repo/$src" |
		grep -v -e 'differently-server:e2e' -e 'image: postgres:' | sed 's/^[[:space:]]*//; s/[[:space:]]*#.*$//')
	[ -n "$settings" ] || fail "$src has no image or runtime setting to compare"
	printf '%s\n' "$settings" | while IFS= read -r line; do
		grep -qF -- "$line" "$file" || fail "$src has '$line', deploy/compose/compose.yaml does not"
		echo "same: $line"
	done
done

[ "${1:-}" != "--static" ] || exit 0

# --- The stack ---------------------------------------------------------------

image=${DIFFERENTLY_IMAGE:-${default_image%:*}}:${DIFFERENTLY_VERSION:-${default_image##*:}}
bind=${DIFFERENTLY_BIND:-127.0.0.1}
port=${DIFFERENTLY_PORT:-8080}
publish=${SANDBOX_PUBLISH_HOST:-${SANDBOX_BRIDGE_GATEWAY:-172.17.0.1}}
gvisor=
[ "${1:-}" != "--gvisor" ] || gvisor=1
unset COMPOSE_PROFILES SANDBOX_INTERNET_DNS
# Only the generated .env may supply these.
unset DIFFERENTLY_BOOTSTRAP_TOKEN DIFFERENTLY_SECRETS_KEY OPENSANDBOX_API_KEY
# The file names its project `differently`, which is also the project of a
# stack someone installed from the guide on this Docker host. This run ends
# with `down -v`, so it must be a project of its own or it would recreate
# that stack's containers and delete its records.
COMPOSE_PROJECT_NAME=differently-check-$$
export COMPOSE_PROJECT_NAME
unset COMPOSE_FILE

work=$(mktemp -d)
started=
id=
peer=
before=
cleanup() {
	status=$?
	trap - EXIT INT TERM
	if [ -n "$started" ]; then
		if [ "$status" -ne 0 ]; then
			docker compose ps -a || true
			docker ps -a --format '{{.Names}}\t{{.Status}}\t{{.Ports}}' || true
			docker compose logs --no-color --tail 200 || true
			# A sandbox is a container beside the stack: do not leave it behind.
			# Delete is asynchronous, so wait for the container before the stack goes.
			if [ -n "$id" ] && cli sandbox delete "$id" $peer >/dev/null 2>&1; then
				tries=0
				while [ -n "$(sandbox_bindings)" ] && [ "$tries" -lt 15 ]; do
					tries=$((tries + 1))
					sleep 2
				done
			fi
		fi
		docker compose down -v --remove-orphans >/dev/null 2>&1 || true
	fi
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT
# A signal must end the run as a failure, whatever command it interrupted.
trap 'exit 130' INT
trap 'exit 143' TERM

cd "$work"
driver=file
backup_record=store/audit.jsonl
if [ "${1:-}" = "--sqlite" ]; then
	driver=sqlite
	backup_record=sqlite/differently.db
	sed 's/^        driver: file$/        driver: sqlite/' "$file" > compose.yaml
else
	cp "$file" compose.yaml # the one file a user downloads
fi
cli() { docker compose exec -T server differently "$@"; }
# first_id PREFIX reads the first "id" with that prefix from indented JSON.
first_id() { sed -n "s/.*\"id\": *\"\\($1_[^\"]*\\)\".*/\\1/p" | head -n 1; }
# Every published port of the containers that publish a sandbox control port
# (44772) and were not running before this run created its sandbox ($before),
# so another stack's sandboxes on the same host are left out.
sandbox_bindings() {
	docker ps --format '{{.ID}} {{.Ports}}' | while read -r cid ports; do
		case " $before " in *" $cid "*) continue ;; esac
		printf '%s\n' "$ports"
	done | grep -e '->44772/tcp' | tr ',' '\n' | sed 's/^ *//' | grep -e '->' || true
}

step "without .env it refuses to start and says what to do"
if out=$(docker compose config -q 2>&1); then
	fail "docker compose accepted the file with no secrets set"
fi
case $out in
*"create .env first"*) echo "$out" ;;
*) fail "the refusal does not say what to do: $out" ;;
esac

step "create the secrets with the guide's commands (image: $image)"
printf '%s\n' "$secrets" | sed "s|^img=.*|img=$image|" | sh -eu
[ -f .env ] || fail "the guide's commands did not write .env"
for name in DIFFERENTLY_BOOTSTRAP_TOKEN DIFFERENTLY_SECRETS_KEY OPENSANDBOX_API_KEY; do
	grep -q "^$name=..*" .env || fail "$name is empty in the generated .env"
done
[ "$(wc -l <.env | tr -d ' ')" = 3 ] || fail ".env does not have exactly three lines"
[ "$(sort -u .env | cut -d= -f2- | sort -u | wc -l | tr -d ' ')" = 3 ] || fail "two secrets in .env have the same value"
case $(ls -l .env) in
-rw-------*) ;;
*) fail ".env is readable by others: $(ls -l .env)" ;;
esac
docker compose config -q

step "the same commands again keep the .env that is there"
written=$(cksum <.env)
again=$(printf '%s\n' "$secrets" | sed "s|^img=.*|img=$image|" | sh -eu)
case $again in
*"Keeping the .env"*) echo "$again" ;;
*) fail "a second run did not say it kept .env: $again" ;;
esac
[ "$written" = "$(cksum <.env)" ] || fail "a second run of the guide's commands changed .env"

if [ -n "$gvisor" ]; then
	echo "COMPOSE_PROFILES=gvisor" >>.env
fi

step "docker compose up -d --wait"
started=1
docker compose up -d --wait --wait-timeout 300
docker compose ps

step "the API is published on $bind:$port only, and answers"
[ "$(docker compose port server 8080)" = "$bind:$port" ] || fail "server port 8080 is published as $(docker compose port server 8080)"
curl -fsS "http://$bind:$port/healthz"
echo

step "the operator key works and the OpenSandbox pool is healthy"
tries=0
until out=$(cli doctor 2>&1) && printf '%s\n' "$out" | grep -q 'pool opensandbox (private): healthy'; do
	tries=$((tries + 1))
	[ "$tries" -lt 30 ] || fail "the pool did not become healthy: $out"
	sleep 2
done
printf '%s\n' "$out"

step "OpenSandbox refuses a call without its key"
code=$(docker compose exec -T opensandbox-server python -c "
import urllib.error, urllib.request
try:
    urllib.request.urlopen('http://localhost:8090/v1/sandboxes')
    print(200)
except urllib.error.HTTPError as e:
    print(e.code)
")
[ "$code" = 401 ] || fail "OpenSandbox answered $code, not 401, to a call without a key"
echo "401"

step "create an organization with a default project"
# -o json: a release after v0.1.0-alpha.5 prints a table here, and both it and
# that release print the API's answer when asked for JSON.
created=$(cli admin org create first-team -o json)
project=$(printf '%s\n' "$created" | first_id prj)
[ -n "$project" ] || fail "no project ID in the answer: $created"
echo "$project"

step "create a sandbox, run a command in it, delete it"
before=$(docker ps -q | tr '\n' ' ')
# On a failure the CLI still prints the sandbox, so keep its ID for the cleanup.
created=$(cli --project "$project" sandbox create --wait -o json) || {
	id=$(printf '%s\n' "$created" | first_id sbx)
	fail "the sandbox did not start: $created"
}
id=$(printf '%s\n' "$created" | first_id sbx)
[ -n "$id" ] || fail "no sandbox ID in the answer: $created"
echo "$id is running"
out=$(cli sandbox exec "$id" -- echo hello)
[ "$out" = hello ] || fail "echo hello printed: $out"
echo "$out"

bindings=$(sandbox_bindings)
[ -n "$bindings" ] || fail "no running container publishes a sandbox control port (44772)"
printf '%s\n' "$bindings"
if printf '%s\n' "$bindings" | grep -v "^$publish:" >/dev/null; then
	fail "a sandbox port is published on an address other than $publish"
fi

# probe SANDBOX HOST:PORT... prints, for each target, what a TCP connection
# from inside the sandbox met: open, refused (it reached a machine) or blocked
# (no answer; "no route" is what a sandbox sees when its neighbour's address
# does not resolve on the bridge).
probe() {
	from=$1
	shift
	cli sandbox exec "$from" -- bash -c '
		for t in "$@"; do
			(
				said=$(timeout 6 bash -c "exec 3<>/dev/tcp/${t%:*}/${t##*:}" 2>&1)
				case $?:$said in
				0:*) r=open ;;
				124:* | *"No route to host"*) r=blocked ;;
				*"Connection refused"*) r=refused ;;
				*) r="unclear: $said" ;;
				esac
				echo "$t $r"
			) &
		done
		wait' probe "$@"
}
if [ -n "$gvisor" ]; then
	step "the sandbox runs under gVisor, and is reported as gVisor and nothing else"
	cli sandbox exec "$id" -- cat /proc/version | grep -i gvisor || fail "the sandbox's kernel is not gVisor's"
	new_containers() { docker ps -q --filter network=differently-sandboxes; }
	[ "$(docker inspect -f '{{.HostConfig.Runtime}}' "$(new_containers)")" = runsc ] || fail "the sandbox's container does not use runsc"
	report=$(cli capabilities -o json)
	printf '%s\n' "$report" | grep -o '"isolation\.[a-z]*"' | sort -u
	[ "$(printf '%s\n' "$report" | grep -o '"isolation\.[a-z]*"' | sort -u)" = '"isolation.gvisor"' ] || fail "the pool reports another isolation"
	for feature in network.egress-control snapshots.disk fork; do
		! printf '%s\n' "$report" | grep -q "\"$feature\"" || fail "the pool offers $feature"
	done
	cli admin trust-report | grep -i 'gvisor' || fail "the trust report does not say gVisor"

	step "exit codes, separate output streams, and pause and resume with a process kept"
	code=0
	out=$(cli sandbox exec "$id" -- sh -c 'printf "a\nb"; echo err >&2; exit 7' 2>err.txt) || code=$?
	[ "$code" = 7 ] && [ "$out" = "$(printf 'a\nb')" ] && [ "$(cat err.txt)" = err ] || fail "exit $code, output '$out', errors '$(cat err.txt)'"
	cli sandbox exec "$id" -- sh -c 'nohup sleep 600 >/dev/null 2>&1 & echo $! >/tmp/pid'
	cli sandbox pause "$id" >/dev/null
	cli sandbox resume "$id" >/dev/null
	cli sandbox exec "$id" -- sh -c 'kill -0 $(cat /tmp/pid)' || fail "the process did not survive a pause"

	step "from one sandbox: the other, the host, the stack, metadata, the internet"
	first=$(new_containers)
	peer=$(cli --project "$project" sandbox create --wait -o json | first_id sbx)
	[ -n "$peer" ] || fail "the second sandbox did not start"
	second=$(new_containers | grep -v "$first")
	peer_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "differently-sandboxes").IPAddress}}' "$second")
	gateway=$(docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' differently-sandboxes)
	own() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(docker compose ps -q "$1")"; }
	private="$peer_ip:44772 $(docker port "$second" 44772/tcp | head -n 1) $gateway:22 $publish:22 $(own opensandbox-server):8090 $(own server):8080 169.254.169.254:80 168.63.129.16:80 10.0.0.1:80"
	# The control: the port is there, from inside the peer itself.
	[ "$(probe "$peer" 127.0.0.1:44772)" = "127.0.0.1:44772 open" ] || fail "the probe cannot see an open port"
	all_blocked() {
		probed=$(probe "$@")
		printf '%s\n' "$probed"
		shift
		[ "$(printf '%s\n' "$probed" | grep -c ' blocked$')" = "$#" ] || fail "a sandbox reaches something it must not"
	}
	# shellcheck disable=SC2086 # a list of targets
	all_blocked "$id" $private 1.1.1.1:443 8.8.8.8:53

	step "rules someone flushed come back"
	docker compose exec -T sandbox-firewall nft delete table inet differently_sandboxes
	tries=0
	until docker compose exec -T sandbox-firewall nft list chain inet differently_sandboxes input >/dev/null 2>&1; do
		tries=$((tries + 1))
		[ "$tries" -lt 15 ] || fail "the rules did not come back"
		sleep 1
	done
	# shellcheck disable=SC2086
	all_blocked "$id" $private 1.1.1.1:443

	step "SANDBOX_INTERNET_DNS opens the public internet and nothing else"
	echo "SANDBOX_INTERNET_DNS=1.1.1.1" >>.env
	docker compose up -d --wait --wait-timeout 120
	online=$(cli --project "$project" sandbox create --wait -o json | first_id sbx)
	[ -n "$online" ] || fail "a sandbox with internet access did not start"
	[ "$(probe "$online" example.com:443)" = "example.com:443 open" ] || fail "no internet access by name"
	echo "example.com:443 open"
	# shellcheck disable=SC2086
	all_blocked "$online" $private
	cli sandbox delete "$online" "$peer"
	peer=
fi

cli sandbox delete "$id"
tries=0
while [ -n "$(sandbox_bindings)" ]; do
	tries=$((tries + 1))
	[ "$tries" -lt 30 ] || fail "the sandbox's container is still there after delete: $(sandbox_bindings)"
	sleep 2
done
echo "deleted, and its container is gone"

step "no database runs, and the records are in a volume"
services=$(docker compose config --services | sort | tr '\n' ' ')
want="opensandbox-server server "
[ -z "$gvisor" ] || want="opensandbox-server sandbox-check sandbox-firewall server "
[ "$services" = "$want" ] || fail "the stack has other services than it documents: $services"
docker compose exec -T server differently-server version >/dev/null
docker volume inspect "${COMPOSE_PROJECT_NAME}_differently-data" >/dev/null || fail "the differently-data volume is missing"
# The start line is JSON in the container and text on a terminal.
docker compose logs server 2>&1 | grep -q -e "\"store\":\"$driver\"" -e "store=$driver" || fail "the server did not start on the $driver store"
echo "services: $services"

step "state survives removing and recreating the containers"
installation=$(curl -fsS "http://$bind:$port/version")
docker compose down
docker compose up -d --wait --wait-timeout 300
cli admin org list | grep -q first-team || fail "the organization is gone after the stack was recreated"
[ "$(curl -fsS "http://$bind:$port/version")" = "$installation" ] || fail "the installation changed when the stack was recreated"
cli admin verify-audit | grep -q '"ok": *true' || fail "the audit chain does not verify after the stack was recreated"
echo "the organization, the installation and the audit chain are still there"

step "the backup in the guide gives a copy of the records"
docker compose stop server >/dev/null
docker compose cp server:/var/lib/differently ./differently-backup >/dev/null
docker compose start server >/dev/null
[ -s "differently-backup/$backup_record" ] || fail "the backup is missing $backup_record"
echo "backed up $backup_record"

step "ok"
