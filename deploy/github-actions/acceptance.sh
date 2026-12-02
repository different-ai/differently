#!/usr/bin/env bash
# Disposable Linux Docker host. Exercises the same helper as the cloud job.
set -euo pipefail
umask 077
tmp=$(mktemp -d)
cluster="dly-actions-$(basename "$tmp" | tr '[:upper:]' '[:lower:]' | tr -cd a-z0-9)"
export KUBECONFIG="$tmp/kubeconfig"
export XDG_CONFIG_HOME="$tmp/config"

cleanup() {
  if [[ -n "${forward:-}" ]]; then kill "$forward" 2>/dev/null || true; fi
  docker rm -f "$cluster-runtime" >/dev/null 2>&1 || true
  kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT
kind create cluster --name "$cluster" --wait 120s
context="kind-$cluster"
sandbox_image=debian:bookworm-slim
docker pull -q "$sandbox_image"
docker pull -q opensandbox/execd:release-1.2.0
# Share Docker's default network with the sandboxes so the runtime proxy
# can reach execd directly. Its separate kind network is the lifecycle path.
sed 's/^resolve_internal = false/resolve_internal = true/' test/opensandbox/config.toml > "$tmp/runtime.toml"
docker run -d --name "$cluster-runtime" --network bridge \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$tmp/runtime.toml:/etc/opensandbox/config.toml:ro" \
  -e SANDBOX_CONFIG_PATH=/etc/opensandbox/config.toml opensandbox/server:release-1.2.0 >/dev/null
docker network connect kind "$cluster-runtime"
runtime_ip=$(docker inspect --format '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$cluster-runtime")
for _ in $(seq 30); do
  if docker exec "$cluster-runtime" python -c 'import urllib.request; urllib.request.urlopen("http://localhost:8090/health", timeout=2)' >/dev/null 2>&1; then break; fi
  sleep 2
done
docker exec "$cluster-runtime" python -c 'import urllib.request; urllib.request.urlopen("http://localhost:8090/health", timeout=2)'

export CHART_VERSION=0.1.0-rc.1
export CHART_SHA=41aeb065067a86a03e42a2c72dc60567bae6ebe9a679d386d118c7787e92b971
export CLI_VERSION="$CHART_VERSION"
export CLI_SHA=07c08edd4cb2720e9328452dd1ec099a33fe0d59f72166fa4799675e5568482f
RUNNER_TEMP="$tmp" bash deploy/github-actions/fetch-release.sh chart cli
kubectl --context "$context" create namespace differently
bootstrap="dly_boot$(openssl rand -hex 5)_$(openssl rand -hex 20)"
kubectl --context "$context" -n differently create secret generic smoke-bootstrap \
  --from-literal=bootstrap-token="$bootstrap" >/dev/null
kubectl --context "$context" -n differently create secret generic smoke-runtime \
  --from-literal=api-key=osb-live-test-key-0123456789 >/dev/null
cat > "$tmp/values.yaml" <<YAML
auth:
  existingSecret: smoke-bootstrap
opensandbox:
  apiURL: http://$runtime_ip:8090/v1
  existingSecret: smoke-runtime
  image: $sandbox_image
  useServerProxy: true
  lineEndings: kept
networkPolicy:
  server:
    egress:
      opensandbox:
        namespaceSelector: null
        podSelector: null
        cidrs: [$runtime_ip/32]
        port: 8090
config:
  policy:
    external: never
test:
  enabled: false
YAML

target=(--context "$context" --namespace differently --release differently --chart "$tmp/differently.tgz"
        --chart-version "$CHART_VERSION" --chart-sha256 "$CHART_SHA" --values "$tmp/values.yaml")
python3 deploy/github-actions/deploy.py plan "${target[@]}"
python3 deploy/github-actions/deploy.py deploy "${target[@]}"

state() {
  kubectl --context "$context" -n differently get deployment -o json | jq -ecS '
    .items | if length == 1 then .[0] else error("expected one deployment") end |
    {uid: .metadata.uid, generation: .metadata.generation, ready: .status.readyReplicas}'
}
original=$(state)
kubectl --context "$context" -n differently port-forward svc/differently-server :8080 >"$tmp/forward.log" 2>&1 &
forward=$!
for _ in $(seq 20); do
  if grep -q '^Forwarding from 127.0.0.1:' "$tmp/forward.log"; then break; fi
  sleep 1
done
port=$(sed -n 's/^Forwarding from 127.0.0.1:\([0-9]*\) .*/\1/p' "$tmp/forward.log")
export DIFFERENTLY_URL="http://127.0.0.1:${port:?Port-forward did not start}"
curl --fail --silent --retry 30 --retry-all-errors --retry-delay 2 "$DIFFERENTLY_URL/version" >/dev/null
export DIFFERENTLY_API_KEY="$bootstrap"
DIFFERENTLY_PROJECT=$("$tmp/differently" -o json admin org create ci | jq -er '.project.id')
export DIFFERENTLY_PROJECT
echo 'Waiting for the OpenSandbox pool to become healthy'
for _ in $(seq 15); do
  if "$tmp/differently" summary -o json | jq -e '.pools[] | select(.pool == "opensandbox") | .health == "healthy"' >/dev/null; then
    break
  fi
  sleep 2
done
"$tmp/differently" summary -o json | jq -e '
  .pools[] | select(.pool == "opensandbox") | {pool, health}
' | tee "$tmp/pool.json"
jq -e '.health == "healthy"' "$tmp/pool.json" >/dev/null
# The chart owns the opensandbox pool and the starting policy; the setup file
# owns templates and tenants. Apply it twice: the second finds nothing to do.
cat > "$tmp/differently.yaml" <<YAML
templates:
  - name: debian
    images:
      opensandbox: $sandbox_image
organizations:
  - name: ci-setup
    projects:
      - name: web
YAML
for _ in 1 2; do
  python3 deploy/github-actions/deploy.py setup --cli "$tmp/differently" --file "$tmp/differently.yaml" |
    tee "$tmp/setup.json"
  jq -e '.ok and .toApply == 0 and .blocked == 0' "$tmp/setup.json" >/dev/null
done
DIFFERENTLY_API_KEY=$("$tmp/differently" -o json key create ci --key-project "$DIFFERENTLY_PROJECT" \
  --ttl-hours 1 | jq -er '.token')
verify() {
  python3 deploy/github-actions/deploy.py verify --cli "$tmp/differently" --pool opensandbox
}
verify
python3 deploy/github-actions/deploy.py deploy "${target[@]}"
[[ "$(state)" == "$original" ]]
echo '{"converged":true}'
verify
