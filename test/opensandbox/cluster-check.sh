#!/bin/sh
# Proves the whole path of a private sandbox pool inside one cluster, on a
# local kind cluster: `differently cloud opensandbox` installs OpenSandbox's
# Kubernetes runtime (the install `differently cloud apply` runs on a GKE,
# EKS or AKS cluster with runtime.opensandbox) and copies its API key to the
# namespace of Differently's chart; the chart from this checkout is installed
# with the server image built from this checkout; the `opensandbox` pool is
# healthy; `differently run` starts a sandbox and gets a command's output
# byte for byte; a sandbox cannot open a connection out (egress: none); and
# a pod in another namespace, holding a key for one project, starts a
# sandbox through the Service and is refused on an admin route.
#
#   test/opensandbox/cluster-check.sh          create a kind cluster, check, delete it
#   KEEP=1 test/opensandbox/cluster-check.sh   leave the cluster for a look around
#
# Needs docker (with buildx), kind, helm, kubectl, curl, jq and go. It uses
# its own kubeconfig and its own CLI settings, and never touches
# ~/.kube/config.
# What it cannot show: a cloud's nodes, registries, storage and network
# policy engine, which need a real cluster (docs/deploy/kubernetes.md).
set -eu

repo=$(cd "$(dirname "$0")/../.." && pwd)
cluster=${CLUSTER:-differently-opensandbox}
port=${PORT:-18941}
image=differently-server:cluster-check
forward_pid=
work=$(mktemp -d)
export KUBECONFIG="$work/kubeconfig"
context=kind-$cluster
mkdir -p "$work/home"

step() { printf '\n== %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}
k() { kubectl --context "$context" "$@"; }
cleanup() {
	[ -z "$forward_pid" ] || kill "$forward_pid" 2>/dev/null || true
	if [ -z "${KEEP:-}" ]; then
		kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
		rm -rf "$work"
	else
		echo "kept: KUBECONFIG=$KUBECONFIG kubectl --context $context get pods -A"
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

step "build differently and the server image"
(cd "$repo" && go build -o "$work/differently-bin" ./cmd/differently)
# The CLI saves a default project: it gets a home of its own, so the
# person's saved settings are neither read nor changed.
cat >"$work/differently" <<CLI
#!/bin/sh
HOME="$work/home" XDG_CONFIG_HOME="$work/home/.config" exec "$work/differently-bin" "\$@"
CLI
chmod +x "$work/differently"
differently="$work/differently"
(cd "$repo" && docker build -q -f build/server.Dockerfile -t "$image" . >/dev/null)

step "create kind cluster $cluster"
kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
kind create cluster --name "$cluster" --wait 120s
i=0
until k --request-timeout=5s get namespace default >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -lt 60 ] || fail "the new cluster's API does not answer"
	sleep 2
done
kind load docker-image "$image" --name "$cluster" >/dev/null

step "the cluster has no runtime: the command lists the steps and changes nothing"
status=0
"$differently" cloud opensandbox --context "$context" --key-namespace differently >"$work/review" 2>&1 || status=$?
cat "$work/review"
[ "$status" -eq 3 ] || fail "a review exited $status, not 3"
grep -q "helm upgrade --install opensandbox-server" "$work/review" || fail "the review does not list the server install"
[ -z "$(k get namespace opensandbox-system --ignore-not-found -o name)" ] || fail "a review installed something"

step "install OpenSandbox and copy its key to namespace differently"
"$differently" cloud opensandbox --context "$context" --key-namespace differently --yes >"$work/installed"
cat "$work/installed"
grep -q "opensandbox.existingSecret=opensandbox-api-key" "$work/installed" || fail "the command does not say how the chart reads the key"
key=$(k -n opensandbox-system get secret opensandbox-api-key -o jsonpath='{.data.api-key}' | base64 -d)
[ ${#key} -ge 32 ] || fail "no generated key in opensandbox-system"
[ "$(k -n differently get secret opensandbox-api-key -o jsonpath='{.data.api-key}' | base64 -d)" = "$key" ] || fail "the key in namespace differently differs"
grep -qF "$key" "$work/review" "$work/installed" && fail "the key was printed"

step "a second run finds it and changes nothing"
"$differently" cloud opensandbox --context "$context" --key-namespace differently --yes >"$work/again" 2>&1 || fail "a second run failed"
cat "$work/again"
grep -q "left as it is" "$work/again" || fail "the second run did not leave the Secret alone"
grep -q "Installing" "$work/again" && fail "the second run installed again"

step "install Differently's chart from this checkout, with the pool the install wizard writes"
helm upgrade --install dly "$repo/deploy/helm/differently" --kube-context "$context" --namespace differently --wait --timeout 6m \
	--set server.image.registry= --set server.image.repository=differently-server --set server.image.tag=cluster-check \
	--set opensandbox.existingSecret=opensandbox-api-key --set opensandbox.lineEndings=kept \
	--set opensandbox.runtime=kubernetes --set opensandbox.isolation=container --set opensandbox.egress=none \
	--set 'opensandbox.features={exec,exec.stream,files}' >/dev/null
k -n differently get pods,pvc

step "the opensandbox pool is healthy"
k -n differently port-forward svc/dly-differently-server "$port:8080" >"$work/forward.log" 2>&1 &
forward_pid=$!
export DIFFERENTLY_URL="http://127.0.0.1:$port"
DIFFERENTLY_API_KEY=$(k -n differently get secret dly-differently-tokens -o jsonpath='{.data.bootstrap-token}' | base64 -d)
export DIFFERENTLY_API_KEY
i=0
until curl -fsS --max-time 3 "$DIFFERENTLY_URL/readyz" >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -lt 30 ] || fail "the server does not answer through the port-forward"
	sleep 1
done
pool=$(curl -fsS -H "Authorization: Bearer $DIFFERENTLY_API_KEY" "$DIFFERENTLY_URL/v1/admin/pools" |
	jq -r '.items[] | "\(.name) \(.adapter) \(.trust) \(.health.status)"')
echo "$pool"
[ "$pool" = "opensandbox opensandbox private healthy" ] || fail "expected one healthy private opensandbox pool"

step "differently run: a sandbox on the pool, and its output byte for byte"
"$differently" admin org create acme >"$work/org"
project=$(awk '$1 == "project" {print $2}' "$work/org")
[ -n "$project" ] || fail "no project: $(cat "$work/org")"
"$differently" run --project "$project" -- sh -c 'echo ok; printf no-newline' >"$work/run.out" 2>"$work/run.err" || fail "run failed: $(cat "$work/run.err")"
cat "$work/run.err"
grep -q "running on pool opensandbox (private)" "$work/run.err" || fail "the sandbox did not run on the private pool"
printf 'ok\nno-newline' >"$work/run.want"
cmp -s "$work/run.out" "$work/run.want" || fail "the output is not exact: $(od -c "$work/run.out")"
echo "exact output, with no newline added"

step "egress: none, so a sandbox opens no connection out"
"$differently" run --project "$project" -- sh -c 'timeout 8 bash -c "exec 3<>/dev/tcp/1.1.1.1/443" && echo OPEN || echo BLOCKED' >"$work/egress" 2>/dev/null || true
cat "$work/egress"
grep -qx BLOCKED "$work/egress" || fail "a sandbox reached 1.1.1.1:443"

step "a pod in another namespace, with a key for one project"
# No newline after the token: it goes into a request header as it is.
printf %s "$("$differently" key create app --key-project "$project" -o json | jq -r .token)" >"$work/token"
[ -s "$work/token" ] || fail "no project key"
k create namespace app >/dev/null
k -n app create secret generic app-sandboxes --from-file=key="$work/token" >/dev/null
rm -f "$work/token"
k -n app apply -f - >/dev/null <<'POD'
apiVersion: v1
kind: Pod
metadata: {name: caller}
spec:
  restartPolicy: Never
  containers:
    - name: caller
      image: curlimages/curl:8.11.1
      env:
        - {name: KEY, valueFrom: {secretKeyRef: {name: app-sandboxes, key: key}}}
        - {name: URL, value: "http://dly-differently-server.differently.svc:8080"}
      command: ["sh", "-c"]
      args:
        - |
          set -e
          ID=$(curl -fsS -X POST $URL/v1/sandboxes -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{"profile":"small"}' | sed 's/.*"id":"\([^"]*\)".*/\1/')
          curl -fsS "$URL/v1/sandboxes/$ID/wait?status=running&timeoutSeconds=120" -H "Authorization: Bearer $KEY" >/dev/null
          curl -fsS -X POST $URL/v1/sandboxes/$ID/exec -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{"args":["echo","from-a-pod"]}'; echo
          curl -fsS -X DELETE $URL/v1/sandboxes/$ID -H "Authorization: Bearer $KEY" >/dev/null
          echo "admin route: $(curl -s -o /dev/null -w '%{http_code}' $URL/v1/admin/pools -H "Authorization: Bearer $KEY")"
POD
k -n app wait --for=jsonpath='{.status.phase}'=Succeeded pod/caller --timeout=240s >/dev/null || fail "the pod did not finish: $(k -n app logs caller 2>&1 | tail -5)"
k -n app logs caller >"$work/pod"
cat "$work/pod"
grep -q '"stdout":"from-a-pod\\n"' "$work/pod" || fail "the pod's sandbox did not run the command"
grep -qx "admin route: 403" "$work/pod" || fail "the project key was not refused on an admin route"

step "no sandbox is left behind"
i=0
until [ -z "$(k -n opensandbox get batchsandboxes.sandbox.opensandbox.io -o name 2>/dev/null)" ]; do
	i=$((i + 1))
	[ $i -lt 30 ] || fail "sandboxes remain: $(k -n opensandbox get batchsandboxes.sandbox.opensandbox.io -o name)"
	sleep 2
done

printf '\nPASS: OpenSandbox, Differently and a sandbox ran in one cluster\n'
