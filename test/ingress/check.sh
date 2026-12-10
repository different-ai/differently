#!/bin/sh
# Proves the ingress Differently installs, on a local kind cluster: the
# controller and the certificate issuer go in with `differently cloud
# ingress`, then a minimal application chart (test/ingress/chart) is
# installed with only what Differently sets on every cloud alike (the class,
# the issuer's annotation, the host and the TLS Secret) and is reached
# through the ingress over HTTP and HTTPS. Then the other half: a stack
# deployed with `differently apply`, whose chart only describes its ingress
# values, gets the same class, issuer and certificate and is reached the
# same way.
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
stackhost=stack.differently.test
port=${PORT:-18932}
server_pid=
work=$(mktemp -d)
export KUBECONFIG="$work/kubeconfig"
context=kind-$cluster

step() { printf '\n== %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}
# review runs cloud ingress without --yes when a step is pending: it lists the
# step, installs nothing and exits 3. Any other status fails, 0 included,
# because 0 would mean it was done. Its output goes to the file $1.
review() {
	review_file=$1
	shift
	review_status=0
	"$differently" cloud ingress "$@" >"$review_file" 2>&1 || review_status=$?
	cat "$review_file"
	[ "$review_status" -eq 3 ] || fail "cloud ingress $* exited $review_status, not 3: a review with a step pending changes nothing and exits 3"
}
cleanup() {
	[ -z "$server_pid" ] || kill "$server_pid" 2>/dev/null || true
	if [ -z "${KEEP:-}" ]; then
		kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
		rm -rf "$work"
	else
		echo "kept: KUBECONFIG=$KUBECONFIG kubectl --context $context get ingress -A"
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

step "build differently"
(cd "$repo" && go build -o "$work/differently" ./cmd/differently && go build -o "$work/differently-server" ./cmd/differently-server)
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
# A new cluster's API can answer slowly at first, and the command below gives
# each read ten seconds: wait until a read comes back.
i=0
until kubectl --context "$context" --request-timeout=5s get ingressclass >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -lt 60 ] || fail "the new cluster's API does not answer"
	sleep 2
done

step "the cluster has no ingress: the command lists the steps and changes nothing"
review "$work/review" --context "$context" --certificates self-signed --node-ports
grep -q "helm upgrade --install traefik" "$work/review" || fail "the review does not list the Traefik install"
[ -z "$(kubectl --context "$context" get ingressclass -o name)" ] || fail "a review installed something"

step "install the ingress"
"$differently" cloud ingress --context "$context" --certificates self-signed --node-ports --yes | tee "$work/installed"
grep -q "IngressClass differently, ClusterIssuer differently (self-signed)" "$work/installed" || fail "the command did not report the class and the issuer"

step "a second run finds it and does nothing"
"$differently" cloud ingress --context "$context" --certificates self-signed --node-ports >"$work/again" || fail "a run with nothing to install did not exit 0"
cat "$work/again"
grep -q "^Ingress: IngressClass differently, ClusterIssuer differently (self-signed), on every node's ports" "$work/again" || fail "the second run did not find the ingress"
grep -q "helm upgrade" "$work/again" && fail "the second run wants to install again"

step "a release at another chart version is a step again"
helm upgrade --install traefik traefik --repo https://traefik.github.io/charts --version 42.0.0 --set service.spec.type=NodePort \
	--kube-context "$context" --namespace differently-ingress --wait --timeout 5m >/dev/null
review "$work/stale" --context "$context" --certificates self-signed --node-ports >/dev/null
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

# The other half. The chart is test/stacks/hello with an Ingress whose
# class, annotations and TLS are chart values, and a description that names
# those values. Nothing in the setup file says a class or an issuer.
step "a stack's chart describes its ingress values"
cp -R "$repo/test/stacks/hello" "$work/stackchart"
cp "$repo/test/ingress/stack/ingress.yaml" "$work/stackchart/templates/ingress.yaml"
printf '\ningress:\n  className: ""\n  annotations: {}\n  tls: []\n  host: ""\n' >>"$work/stackchart/values.yaml"
awk '{print} /^  publicUrl: \{address: web\}$/ {print "  ingress.host: {address: web, field: host}"}' "$repo/test/stacks/hello/stack.yaml" >"$work/stackchart/stack.yaml"
grep -q "ingress.host" "$work/stackchart/stack.yaml" || fail "the test chart's description no longer has the line the ingress host goes after"
printf '\ningress:\n  class: ingress.className\n  annotations: ingress.annotations\n  tls: ingress.tls\n' >>"$work/stackchart/stack.yaml"
"$differently" chart check "$work/stackchart" | tail -3

step "start a local control plane"
if curl -fsS -o /dev/null --max-time 2 "http://127.0.0.1:$port/healthz" 2>/dev/null; then
	fail "something already answers on 127.0.0.1:$port: set PORT to a free port"
fi
"$work/differently-server" --dev --data-dir "$work/data" --listen "127.0.0.1:$port" >"$work/server.log" 2>&1 &
server_pid=$!
i=0
until [ -s "$work/data/token" ] && curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2>/dev/null; do
	i=$((i + 1))
	[ $i -lt 240 ] || fail "the control plane did not start"
	kill -0 "$server_pid" 2>/dev/null || fail "the control plane stopped"
	sleep 0.5
done
export DIFFERENTLY_URL=http://127.0.0.1:$port
DIFFERENTLY_API_KEY=$(cat "$work/data/token")
export DIFFERENTLY_API_KEY

file=$work/differently.yaml
# stackfile [extra lines of the stack]
stackfile() {
	{
		printf 'version: 2\ninstallation: ingresscheck\nstacks:\n  hellostack:\n    context: %s\n    release: %s\n    profile: evaluation\n    inputs: {address: %s}\n' "$context" "$work/stackchart" "$stackhost"
		for line in "$@"; do printf '    %s\n' "$line"; done
	} >"$file"
}

step "a class the cluster does not have is refused before anything is installed"
stackfile "ingress: {class: no-such-class}"
out=$("$differently" diff -f "$file" 2>&1 || true)
printf '%s\n' "$out"
case $out in *"the cluster has no IngressClass no-such-class"*) ;; *) fail "diff did not refuse a class the cluster lacks" ;; esac
[ -z "$(kubectl --context "$context" get namespace hellostack --ignore-not-found -o name)" ] || fail "diff created the namespace"

step "differently apply deploys the stack with the cluster's class and issuer"
stackfile
"$differently" diff -f "$file"
"$differently" apply -f "$file" >"$work/applied" 2>&1 || { cat "$work/applied"; fail "apply failed"; }
cat "$work/applied"
grep -q "listens on its nodes' ports 30080 and 30443" "$work/applied" || fail "apply did not say where the application is reached"
ingress() { kubectl --context "$context" -n hellostack get ingress hellostack-web -o "jsonpath=$1"; }
[ "$(ingress '{.spec.ingressClassName}')" = differently ] || fail "the stack's Ingress does not name class differently"
[ "$(ingress '{.metadata.annotations.cert-manager\.io/cluster-issuer}')" = differently ] || fail "the stack's Ingress does not ask the issuer differently"
[ "$(ingress '{.spec.tls[0].secretName}')" = hellostack-tls ] || fail "the stack's Ingress names no TLS Secret"
[ "$(ingress '{.spec.tls[0].hosts[0]}')" = "$stackhost" ] || fail "the stack's certificate is not asked for $stackhost"
kubectl --context "$context" -n hellostack wait certificate/hellostack-tls --for=condition=Ready --timeout=180s

step "the stack answers through the ingress"
case $(try --resolve "$stackhost:$http:127.0.0.1" "http://$stackhost:$http/") in *"Welcome to nginx"*) ;; *) fail "HTTP did not reach the stack" ;; esac
case $(try -k --resolve "$stackhost:$https:127.0.0.1" "https://$stackhost:$https/") in *"Welcome to nginx"*) ;; *) fail "HTTPS did not reach the stack" ;; esac
kubectl --context "$context" -n hellostack get secret hellostack-tls -o jsonpath='{.data.tls\.crt}' | base64 -d >"$work/stack.pem"
openssl x509 -in "$work/stack.pem" -noout -text | grep -q "DNS:$stackhost" || fail "the stack's certificate is not for $stackhost"
served=$(openssl s_client -connect "127.0.0.1:$https" -servername "$stackhost" </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256)
[ -n "$served" ] && [ "$served" = "$(openssl x509 -in "$work/stack.pem" -noout -fingerprint -sha256)" ] || fail "the ingress does not serve the stack's certificate"
echo "https://$stackhost/ reaches the stack with cert-manager's certificate"

step "the same file again changes nothing"
case $("$differently" diff -f "$file") in *matches*) ;; *) fail "a second diff still shows the stack" ;; esac

printf '\nPASS: ingress and certificates work on %s with no values that differ by cloud, for a chart and for a stack.\n' "$context"
