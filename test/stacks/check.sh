#!/bin/sh
# Proves `differently diff` and `differently apply` on a stack against a real
# Kubernetes cluster: a first install, the same file applied twice, a chart
# value changed, an update through the migration hook, a migration that
# fails, a chart too new to update to, a database that already exists, a
# generated key that is replaced, a cache in a container that asks for its
# password, and an application that asks this installation for sandboxes:
# its project and its key, written into a Secret of its own, and a sandbox
# started with that key on the control plane's development pool.
#
# The chart is test/stacks/hello: public images only (nginx, and a migration
# that really connects to the MySQL it is given), so it runs anywhere.
#
#   test/stacks/check.sh                  on a kind cluster it creates and deletes
#   KUBE_CONTEXT=name test/stacks/check.sh   on a cluster you already have
#
# Needs go, helm, kubectl and, without KUBE_CONTEXT, kind and Docker. With
# KUBE_CONTEXT it uses your kubeconfig, creates the namespace stackcheck on
# that cluster and deletes it at the end.
# PORT chooses where the local control plane listens (default 18931) and
# CLUSTER names the kind cluster (default differently-stacks-check): set
# both when two runs share a machine.
set -eu

repo=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
port=${PORT:-18931}
cluster=${CLUSTER:-differently-stacks-check}
made_cluster=
server_pid=

step() { printf '\n== %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}
has() { printf '%s\n' "$1" | grep -qF -- "$2" || fail "expected \"$2\" in:
$1"; }
hasnot() { ! printf '%s\n' "$1" | grep -qF -- "$2" || fail "did not expect \"$2\" in:
$1"; }

cleanup() {
	status=$?
	[ -z "$server_pid" ] || kill "$server_pid" 2>/dev/null || true
	if [ -n "$made_cluster" ]; then
		kind delete cluster --name "$cluster" --kubeconfig "$work/kubeconfig" >/dev/null 2>&1 || true
	elif [ -n "${KUBE_CONTEXT:-}" ]; then
		kubectl --context "$KUBE_CONTEXT" delete namespace stackcheck --ignore-not-found --wait=false >/dev/null 2>&1 || true
	fi
	if [ $status -ne 0 ] && [ -f "$work/server.log" ]; then
		printf '\n-- control plane log --\n' >&2
		tail -20 "$work/server.log" >&2
	fi
	rm -rf "$work"
	exit $status
}
# A signal ends the run as a failure: without these, the exit status of
# an interrupted run is the last command's, which may be 0.
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

for tool in go helm kubectl; do
	command -v $tool >/dev/null || fail "$tool is not installed"
done

step "build the CLI and the control plane from this checkout"
(cd "$repo" && go build -o "$work/differently" ./cmd/differently && go build -o "$work/differently-server" ./cmd/differently-server)
cli=$work/differently

if [ -n "${KUBE_CONTEXT:-}" ]; then
	context=$KUBE_CONTEXT
	step "using the cluster of kubectl context $context"
else
	command -v kind >/dev/null || fail "kind is not installed; or name a cluster with KUBE_CONTEXT"
	step "create a kind cluster"
	kind create cluster --name "$cluster" --kubeconfig "$work/kubeconfig" --wait 180s
	made_cluster=1
	export KUBECONFIG=$work/kubeconfig
	context=kind-$cluster
fi
k() { kubectl --context "$context" "$@"; }

step "start a local control plane"
# Another run's control plane on this port would answer in place of ours.
if curl -fsS -o /dev/null --max-time 2 "http://127.0.0.1:$port/healthz" 2>/dev/null; then
	fail "something already answers on 127.0.0.1:$port: set PORT to a free port"
fi
"$work/differently-server" --dev --data-dir "$work/data" --listen "127.0.0.1:$port" >"$work/server.log" 2>&1 &
server_pid=$!
i=0
until [ -s "$work/data/token" ] && curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2>/dev/null; do
	i=$((i + 1))
	# Two minutes: a busy machine has taken twenty seconds.
	[ $i -lt 240 ] || fail "the control plane did not start"
	kill -0 "$server_pid" 2>/dev/null || fail "the control plane stopped"
	sleep 0.5
done
export DIFFERENTLY_URL=http://127.0.0.1:$port
DIFFERENTLY_API_KEY=$(cat "$work/data/token")
export DIFFERENTLY_API_KEY
# The one that answers must be the one started here: it takes this key.
kill -0 "$server_pid" 2>/dev/null || fail "the control plane stopped; is 127.0.0.1:$port taken? Set PORT"
curl -fsS -o /dev/null -H "Authorization: Bearer $DIFFERENTLY_API_KEY" "$DIFFERENTLY_URL/v1/templates" ||
	fail "the server on 127.0.0.1:$port does not take this run's key: another one is listening there. Set PORT"

# The chart at other versions, the way a vendor would publish them.
version() {
	rm -rf "$work/hello-$1"
	cp -R "$repo/test/stacks/hello" "$work/hello-$1"
	sed "s/^version: 1.0.0/version: $1/; s/^appVersion: \"1.0.0\"/appVersion: \"$1\"/" "$repo/test/stacks/hello/Chart.yaml" >"$work/hello-$1/Chart.yaml"
}
version 1.1.0
version 1.2.0
version 3.0.0
sed 's/from: ">=1.0.0"/from: ">=2.0.0"/' "$repo/test/stacks/hello/stack.yaml" >"$work/hello-3.0.0/stack.yaml"

file=$work/differently.yaml
# setup CHART [extra lines of the stack]
setup() {
	chart=$1
	shift
	{
		printf 'version: 2\ninstallation: stackcheck\nstacks:\n  stackcheck:\n    context: %s\n    release: %s\n    profile: evaluation\n    inputs: {address: hello.example.com}\n' "$context" "$chart"
		for line in "$@"; do printf '    %s\n' "$line"; done
		[ -z "${second:-}" ] || printf '%s\n' "$second"
	} >"$file"
}
# The versions the chart's migration has recorded, read inside the database
# pod. It is asked a few times: the answer matters, not how soon it comes.
migrations() {
	i=0
	while :; do
		if rows=$(k -n stackcheck exec stackcheck-database-0 -- sh -c \
			'mysql -N -h 127.0.0.1 -u"$MYSQL_USER" -p"$MYSQL_PASSWORD" "$MYSQL_DATABASE" -e "select version from migrations order by version"' 2>"$work/mysql.err") && [ -n "$rows" ]; then
			printf '%s' "$rows" | tr '\n' ' '
			return 0
		fi
		i=$((i + 1))
		if [ $i -ge 10 ]; then
			printf 'could not read the migrations table:\n' >&2
			grep -v 'Using a password' "$work/mysql.err" >&2 || true
			return 0
		fi
		sleep 2
	done
}
ready() { k -n "$1" get deployment "$1-web" -o jsonpath='{.status.readyReplicas}'; }

step "diff shows the stack and changes nothing"
setup "$repo/test/stacks/hello"
out=$("$cli" diff -f "$file")
printf '%s\n' "$out"
has "$out" "+ stack/stackcheck"
has "$out" "database: mysql 8.4 in a container in the cluster"
has "$out" "values.secret.existingSecret = stackcheck"
[ -z "$(k get namespace stackcheck --ignore-not-found -o name)" ] || fail "diff created the namespace"

step "apply installs it: database, Secret, migration, services"
"$cli" apply -f "$file"
[ "$(ready stackcheck)" = 1 ] || fail "the service is not ready"
has "$(migrations)" "1.0.0"
password=$(k -n stackcheck get secret stackcheck-database -o jsonpath='{.data.password}' | base64 -d)
[ -n "$password" ] || fail "the database has no password"
hasnot "$(helm --kube-context "$context" -n stackcheck get values stackcheck -a -o json)" "$password"
first=$(k -n stackcheck get secret stackcheck -o jsonpath='{.data.APP_SECRET}')

step "applying the same file again changes nothing"
has "$("$cli" diff -f "$file")" "matches"
has "$("$cli" apply -f "$file")" "matches"
[ "$(k -n stackcheck get secret stackcheck -o jsonpath='{.data.APP_SECRET}')" = "$first" ] || fail "the generated key was made again"

step "a chart value changes"
setup "$repo/test/stacks/hello" "values: {replicas: 2}"
has "$("$cli" diff -f "$file")" "~ stack/stackcheck.values.replicas: (unset) → 2"
"$cli" apply -f "$file" >/dev/null
[ "$(ready stackcheck)" = 2 ] || fail "there are not two pods"

step "an update runs the migration first"
setup "$work/hello-1.1.0" "values: {replicas: 2}"
has "$("$cli" diff -f "$file")" "version: 1.0.0 → 1.1.0"
"$cli" apply -f "$file" >/dev/null
has "$(migrations)" "1.0.0 1.1.0"

step "a migration that fails stops the update with the old version serving"
setup "$work/hello-1.2.0" "values: {replicas: 2, failMigration: true}"
if out=$("$cli" apply -f "$file" 2>&1); then
	fail "apply succeeded although the migration fails"
fi
has "$out" "Nothing is rolled back"
[ "$(ready stackcheck)" = 2 ] || fail "the old pods are not serving"
hasnot "$(migrations)" "1.2.0"
out=$("$cli" diff -f "$file")
printf '%s\n' "$out"
has "$out" "last update: to 1.2.0, failed; 1.1.0 is still running"

step "a chart that takes updates from 2.0.0 on is refused while 1.1.0 runs"
setup "$work/hello-3.0.0" "values: {replicas: 2}"
out=$("$cli" diff -f "$file")
has "$out" "! stack/stackcheck"
has "$out" "version 1.1.0 is installed and this chart takes updates from 2.0.0 on"
if "$cli" apply -f "$file" >/dev/null 2>&1; then
	fail "apply went ahead with an update the chart refuses"
fi

step "going back to the file that worked clears the failed update"
setup "$work/hello-1.1.0" "values: {replicas: 2}"
"$cli" apply -f "$file" >/dev/null
has "$("$cli" diff -f "$file")" "matches"

# The database is the first stack's container, which lets in its own
# namespace only, so the second stack runs there too.
step "a second stack uses a database that already exists"
STACKCHECK_DATABASE="mysql://stackcheck:$password@stackcheck-database.stackcheck.svc.cluster.local:3306/stackcheck"
export STACKCHECK_DATABASE
second="  stackcheck2:
    context: $context
    release: $work/hello-1.1.0
    namespace: stackcheck
    profile: production
    inputs: {address: hello2.example.com}
    needs:
      database: {existing: env:STACKCHECK_DATABASE}"
setup "$work/hello-1.1.0" "values: {replicas: 2}"
out=$("$cli" diff -f "$file")
has "$out" "+ stack/stackcheck2"
has "$out" "its connection read from env:STACKCHECK_DATABASE; nothing is created"
hasnot "$out" "$password"
out=$("$cli" apply -f "$file" 2>&1) || fail "the second stack was not applied:
$out"
hasnot "$out" "$password"
[ "$(k -n stackcheck get deployment stackcheck2-web -o jsonpath='{.status.readyReplicas}')" = 2 ] || fail "the second stack is not ready"
[ -z "$(k -n stackcheck get statefulset stackcheck2-database --ignore-not-found -o name)" ] || fail "a database was started for a stack that has its own"
hasnot "$(helm --kube-context "$context" -n stackcheck get values stackcheck2 -a -o json)" "$password"
has "$("$cli" diff -f "$file")" "matches"

step "a generated key taken out of the Secret is made again, and the pods restart"
[ "$(k -n stackcheck get secret stackcheck -o jsonpath='{.metadata.annotations.differently\.dev/generated-keys}')" = "APP_SECRET,DATA_KEY" ] ||
	fail "the Secret does not record which keys were generated"
before=$(k -n stackcheck get secret stackcheck -o jsonpath='{.data.APP_SECRET}')
generation=$(k -n stackcheck get deployment stackcheck-web -o jsonpath='{.metadata.generation}')
k -n stackcheck patch secret stackcheck --type json -p '[{"op":"remove","path":"/data/APP_SECRET"}]' >/dev/null
has "$("$cli" diff -f "$file")" "secret keys: (missing) → APP_SECRET"
"$cli" apply -f "$file" >/dev/null
after=$(k -n stackcheck get secret stackcheck -o jsonpath='{.data.APP_SECRET}')
[ -n "$after" ] && [ "$after" != "$before" ] || fail "the key was not made again"
[ "$(k -n stackcheck get deployment stackcheck-web -o jsonpath='{.metadata.generation}')" != "$generation" ] || fail "the pods were not restarted"
k -n stackcheck rollout status deployment/stackcheck-web --timeout 120s >/dev/null
has "$("$cli" diff -f "$file")" "matches"

step "a key the chart says must never be replaced is not made a second time"
kept=$(k -n stackcheck get secret stackcheck -o jsonpath='{.data.DATA_KEY}')
[ -n "$kept" ] || fail "the key was never made"
k -n stackcheck patch secret stackcheck --type json -p '[{"op":"remove","path":"/data/DATA_KEY"}]' >/dev/null
out=$("$cli" diff -f "$file")
printf '%s\n' "$out"
has "$out" "! stack/stackcheck"
has "$out" "the Secret stackcheck no longer holds DATA_KEY"
if "$cli" apply -f "$file" >/dev/null 2>&1; then
	fail "apply went ahead without the key"
fi
[ -z "$(k -n stackcheck get secret stackcheck -o jsonpath='{.data.DATA_KEY}')" ] || fail "a second key was made"
k -n stackcheck patch secret stackcheck --type json -p "[{\"op\":\"add\",\"path\":\"/data/DATA_KEY\",\"value\":\"$kept\"}]" >/dev/null
has "$("$cli" diff -f "$file")" "matches"

step "a cache in a container asks for its password"
setup "$work/hello-1.1.0" "values: {replicas: 2}" "needs: {cache: {provider: container}}"
out=$("$cli" diff -f "$file")
printf '%s\n' "$out"
has "$out" "cache: redis"
"$cli" apply -f "$file" >/dev/null
cache_password=$(k -n stackcheck get secret stackcheck-cache -o jsonpath='{.data.password}' | base64 -d)
[ -n "$cache_password" ] || fail "the cache has no password"
[ "$(k -n stackcheck get secret stackcheck -o jsonpath='{.data.CACHE_URL}' | base64 -d)" = "redis://:$cache_password@stackcheck-cache.stackcheck.svc.cluster.local:6379" ] ||
	fail "the application's Secret does not hold the cache's connection"
has "$(k -n stackcheck exec deployment/stackcheck-cache -- redis-cli ping)" "PONG"
has "$(k -n stackcheck exec deployment/stackcheck-cache -- sh -c 'unset REDISCLI_AUTH; redis-cli ping' 2>&1 || true)" "NOAUTH"
k -n stackcheck get networkpolicy stackcheck-cache stackcheck-database >/dev/null || fail "the containers have no NetworkPolicy"
[ "$(ready stackcheck)" = 2 ] || fail "the service is not ready after its Secret changed"
has "$("$cli" diff -f "$file")" "matches"

step "a part with a sandboxes need gets a project and a key in its own Secret"
# The address is one a pod could use. The worker here is nginx and calls
# nothing: what is proven is the key apply wrote into the cluster.
address=http://differently.stackcheck.svc.cluster.local:$port
setup "$work/hello-1.1.0" "values: {replicas: 2}" "parts: [worker]" "needs:" "  sandboxes: {url: \"$address\"}"
out=$("$cli" diff -f "$file")
printf '%s\n' "$out"
has "$out" "~ stack/stackcheck"
has "$out" "secret stackcheck-worker: (missing) → 1 keys"
has "$out" "needs.sandboxes: project applications/stackcheck: (missing) → created"
out=$("$cli" apply -f "$file" 2>&1)
key=$(k -n stackcheck get secret stackcheck-worker -o jsonpath='{.data.DIFFERENTLY_API_KEY}' | base64 -d)
[ -n "$key" ] || fail "the worker's Secret has no key"
hasnot "$out" "$key"
hasnot "$(helm --kube-context "$context" -n stackcheck get values stackcheck -a -o json)" "$key"
[ -z "$(k -n stackcheck get secret stackcheck -o jsonpath='{.data.DIFFERENTLY_API_KEY}')" ] || fail "the web service's Secret holds the worker's key"
[ "$(k -n stackcheck get deployment stackcheck-worker -o jsonpath='{.status.readyReplicas}')" = 1 ] || fail "the worker is not ready"
project=$(k -n stackcheck get deployment stackcheck-worker -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="DIFFERENTLY_PROJECT")].value}')
[ -n "$project" ] || fail "the worker was not given its project"
[ "$(k -n stackcheck exec deployment/stackcheck-worker -- printenv DIFFERENTLY_API_KEY)" = "$key" ] || fail "the worker's pod does not read the key from its Secret"

step "the key in the Secret starts a sandbox in the application's project, and reaches nothing else"
out=$(DIFFERENTLY_API_KEY=$key DIFFERENTLY_PROJECT=$project "$cli" run -- echo from-the-stacks-key)
has "$out" "from-the-stacks-key"
if DIFFERENTLY_API_KEY=$key "$cli" admin org list >/dev/null 2>&1; then
	fail "the application's key reads the admin API"
fi

step "applying again makes no second key"
has "$("$cli" diff -f "$file")" "matches"
"$cli" apply -f "$file" >/dev/null
[ "$(k -n stackcheck get secret stackcheck-worker -o jsonpath='{.data.DIFFERENTLY_API_KEY}' | base64 -d)" = "$key" ] || fail "the key was made again"

step "taking the part away revokes the key"
setup "$work/hello-1.1.0" "values: {replicas: 2}"
has "$("$cli" diff -f "$file")" "needs.sandboxes: no longer used: its key"
"$cli" apply -f "$file" >/dev/null
if DIFFERENTLY_API_KEY=$key DIFFERENTLY_PROJECT=$project "$cli" run -- echo still-works >/dev/null 2>&1; then
	fail "the key still starts sandboxes after its need was taken away"
fi
has "$("$cli" diff -f "$file")" "matches"

printf '\nPASS: a stack was installed, changed, updated, refused and given sandboxes on %s\n' "$context"
