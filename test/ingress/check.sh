#!/bin/sh
# Proves the ingress Differently installs, on a local kind cluster: the
# controller and the certificate issuer go in with `differently cloud
# ingress`, then a minimal application chart (test/ingress/chart) is
# installed with only what Differently sets on every cloud alike (the class,
# the issuer's annotation, the host and the TLS Secret) and is reached
# through the ingress over HTTP and HTTPS.
#
#   test/ingress/check.sh          create a kind cluster, check, delete it
#   KEEP=1 test/ingress/check.sh   leave the cluster for a look around
#
# Needs docker, kind, helm, kubectl, curl and go. It uses its own kubeconfig
# and never touches ~/.kube/config. What it cannot show: a cloud's load
# balancer and a Let's Encrypt certificate, which need a real cluster and DNS.
set -eu

repo=$(cd "$(dirname "$0")/../.." && pwd)
cluster=${CLUSTER:-differently-ingress}
http=${HTTP_PORT:-38080}
https=${HTTPS_PORT:-38443}
host=hello.differently.test
work=$(mktemp -d)
export KUBECONFIG="$work/kubeconfig"
context=kind-$cluster

step() { printf '\n== %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}
cleanup() {
	if [ -z "${KEEP:-}" ]; then
		kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
		rm -rf "$work"
	else
		echo "kept: KUBECONFIG=$KUBECONFIG kubectl --context $context get ingress -A"
	fi
}
trap cleanup EXIT

step "build differently"
(cd "$repo" && go build -o "$work/differently" ./cmd/differently)
differently="$work/differently"

step "create kind cluster $cluster (node ports 30080 and 30443 on localhost:$http and :$https)"
cat >"$work/kind.yaml" <<KIND
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraPortMappings:
      - {containerPort: 30080, hostPort: $http, listenAddress: "127.0.0.1"}
      - {containerPort: 30443, hostPort: $https, listenAddress: "127.0.0.1"}
KIND
kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
kind create cluster --name "$cluster" --config "$work/kind.yaml" --wait 120s

step "the cluster has no ingress: the command lists the steps and changes nothing"
"$differently" cloud ingress --context "$context" --certificates self-signed --node-ports | tee "$work/review"
grep -q "helm upgrade --install traefik" "$work/review" || fail "the review does not list the Traefik install"
[ -z "$(kubectl --context "$context" get ingressclass -o name)" ] || fail "a review installed something"

step "install the ingress"
"$differently" cloud ingress --context "$context" --certificates self-signed --node-ports --yes | tee "$work/installed"
grep -q "IngressClass differently, ClusterIssuer differently (self-signed)" "$work/installed" || fail "the command did not report the class and the issuer"

step "a second run finds it and does nothing"
"$differently" cloud ingress --context "$context" --certificates self-signed --node-ports | tee "$work/again"
grep -q "^Ingress: IngressClass differently, ClusterIssuer differently (self-signed), on every node's ports" "$work/again" || fail "the second run did not find the ingress"
grep -q "helm upgrade" "$work/again" && fail "the second run wants to install again"

step "a release at another chart version is a step again"
helm upgrade --install traefik traefik --repo https://traefik.github.io/charts --version 42.0.0 --set service.spec.type=NodePort \
	--kube-context "$context" --namespace differently-ingress --wait --timeout 5m >/dev/null
"$differently" cloud ingress --context "$context" --certificates self-signed --node-ports >"$work/stale" 2>&1
grep -q "helm upgrade --install traefik" "$work/stale" || fail "an older Traefik chart reads as done"
"$differently" cloud ingress --context "$context" --certificates self-signed --node-ports --yes >/dev/null
"$differently" cloud ingress --context "$context" --certificates self-signed --node-ports | grep -q "^Ingress: IngressClass differently" || fail "the pinned chart was not put back"
echo "an older chart is found and replaced by the pinned one"

step "install an application chart with no values that differ by cloud"
helm upgrade --install hello "$repo/test/ingress/chart" --kube-context "$context" --namespace hello --create-namespace --wait --timeout 5m \
	--set ingress.className=differently \
	--set-string 'ingress.annotations.cert-manager\.io/cluster-issuer=differently' \
	--set ingress.host="$host" \
	--set 'ingress.tls[0].secretName=hello-tls' --set "ingress.tls[0].hosts[0]=$host"

step "cert-manager issues the certificate the Ingress asks for"
kubectl --context "$context" -n hello wait certificate/hello-tls --for=condition=Ready --timeout=180s

step "the application answers through the ingress"
try() {
	i=0
	until out=$(curl -fsS --max-time 5 "$@" 2>&1); do
		i=$((i + 1))
		[ "$i" -lt 30 ] || fail "no answer: curl $* said: $out"
		sleep 2
	done
	printf '%s\n' "$out"
}
case $(try --resolve "$host:$http:127.0.0.1" "http://$host:$http/") in Hostname:\ hello-*) ;; *) fail "HTTP did not reach the application" ;; esac
echo "HTTP  http://$host/ reaches the application"
case $(try -k --resolve "$host:$https:127.0.0.1" "https://$host:$https/") in Hostname:\ hello-*) ;; *) fail "HTTPS did not reach the application" ;; esac
kubectl --context "$context" -n hello get secret hello-tls -o jsonpath='{.data.tls\.crt}' | base64 -d >"$work/crt.pem"
openssl x509 -in "$work/crt.pem" -noout -text | grep -q "DNS:$host" || fail "the certificate is not for $host"
served=$(openssl s_client -connect "127.0.0.1:$https" -servername "$host" </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256)
[ -n "$served" ] && [ "$served" = "$(openssl x509 -in "$work/crt.pem" -noout -fingerprint -sha256)" ] || fail "the ingress does not serve the certificate cert-manager issued"
echo "HTTPS https://$host/ reaches the application with cert-manager's certificate for $host"

step "a host no Ingress names is not served"
status=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 --resolve "other.differently.test:$http:127.0.0.1" "http://other.differently.test:$http/")
[ "$status" = 404 ] || fail "an unknown host answered $status, want 404"

printf '\nPASS: ingress and certificates work on %s with no values that differ by cloud.\n' "$context"
