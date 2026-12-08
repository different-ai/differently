#!/bin/sh
# Proves the S3 gateway of a managed bucket on Azure against Azurite, the
# Azure Storage emulator: Versity Gateway at the image Differently pins
# (internal/buckets), started with the arguments and variables
# internal/needs gives it (needs.Gateway), in front of a container that
# exists before it, as Terraform makes it.
#
# Checked through the gateway, with curl's own AWS Signature Version 4:
# HeadBucket, PutObject, GetObject, ListObjectsV2, a multipart upload,
# DeleteObject, and that an unsigned request and a wrong secret are
# refused. Checked on the storage side, with the Blob service's own REST
# API: each object is a plain blob of the same name in the container, the
# gateway leaves nothing else there, and it never creates a container.
#
# What it cannot see: signing in. Azurite takes no Microsoft Entra token
# over plain HTTP, so here the gateway signs in with Azurite's published
# development key (AZ_ACCESS_KEY), which is public and opens nothing but
# the emulator. On Azure the gateway is given no key: it signs in as the
# stack identity through Microsoft Entra Workload ID, and the storage
# account refuses keys. Nor does it see the role: Storage Blob Data
# Contributor on the container is what Azure checks, and Azurite checks
# nothing.
#
#   test/buckets/azure-gateway.sh
#
# Needs Docker, curl 7.75 or later and openssl. AZURITE_PORT and
# GATEWAY_PORT choose the local ports (default 10010 and 17070), and NAME
# the prefix of the containers and network (default differently-azgw): set
# them when two runs share a machine.
set -eu

repo=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
name=${NAME:-differently-azgw}
azurite_port=${AZURITE_PORT:-10010}
gateway_port=${GATEWAY_PORT:-17070}

# Azure Storage emulator, MIT, pinned by version and by the digest of its
# multi-architecture manifest.
azurite_image="mcr.microsoft.com/azure-storage/azurite:3.38.0@sha256:c26024d62bf4a5b88a40968afd217234c00e1fc9a4790dc6105d1ca7979f6eec"
# The gateway's image, arguments and variables, as Differently runs it.
gateway_image=$(sed -n 's/^[[:space:]]*GatewayImage = "\(.*\)"$/\1/p' "$repo/internal/buckets/buckets.go")
[ -n "$gateway_image" ] || { echo "FAIL: no GatewayImage in internal/buckets/buckets.go" >&2; exit 1; }

# Azurite's published development account and key: the emulator's only
# account, documented by Microsoft, never a real one.
account=devstoreaccount1
dev_key="Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw=="
container=files
access=notes-files
secret=$(openssl rand -hex 24)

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
	if [ $status -ne 0 ]; then
		printf '\n-- gateway log --\n' >&2
		docker logs "$name-gateway" 2>&1 | tail -30 >&2 || true
	fi
	docker rm -f "$name-gateway" "$name-azurite" >/dev/null 2>&1 || true
	docker network rm "$name" >/dev/null 2>&1 || true
	rm -rf "$work"
	exit $status
}
trap cleanup EXIT
trap 'exit 130' INT

# blob calls the Blob service's REST API as the development account, signed
# with its Shared Key. path is the container and blob; query is the
# request's query string, and canon the same as the signature lists it.
hexkey=$(printf %s "$dev_key" | openssl base64 -d -A | od -An -tx1 | tr -d ' \n')
blob() {
	verb=$1 path=$2 query=$3 canon=$4
	date=$(LC_ALL=C TZ=GMT date '+%a, %d %b %Y %H:%M:%S GMT')
	version=2021-12-02
	# The emulator's address carries the account, so the signed resource
	# names it twice.
	sts=$(printf '%s\n\n\n\n\n\n\n\n\n\n\n\nx-ms-date:%s\nx-ms-version:%s\n/%s/%s/%s%s' "$verb" "$date" "$version" "$account" "$account" "$path" "$canon")
	sig=$(printf '%s' "$sts" | openssl dgst -sha256 -mac HMAC -macopt "hexkey:$hexkey" -binary | openssl base64 -A)
	curl -sS -X "$verb" -H "x-ms-date: $date" -H "x-ms-version: $version" -H "Content-Length: 0" \
		-H "Authorization: SharedKey $account:$sig" -w '\n%{http_code}' "http://127.0.0.1:$azurite_port/$account/$path$query"
}
blobs() {
	out=$(blob GET "$container" '?restype=container&comp=list' "$(printf '\ncomp:list\nrestype:container')")
	[ "$(printf '%s\n' "$out" | tail -1)" = 200 ] || fail "listing the container's blobs: $out"
	printf '%s\n' "$out" | sed '$d' | tr '<' '\n' | sed -n 's/^Name>//p'
}
containers() {
	out=$(blob GET "" '?comp=list' "$(printf '\ncomp:list')")
	[ "$(printf '%s\n' "$out" | tail -1)" = 200 ] || fail "listing the containers: $out"
	printf '%s\n' "$out" | sed '$d' | tr '<' '\n' | sed -n 's/^Name>//p'
}

# s3 calls the gateway as the application does: path-style, signed with
# the gateway's access key for region us-east-1.
s3() {
	curl -sS --aws-sigv4 "aws:amz:us-east-1:s3" --user "$access:$secret" -w '\n%{http_code}' "$@"
}
code() { printf '%s\n' "$1" | tail -1; }
body() { printf '%s\n' "$1" | sed '$d'; }

step "Azurite and the container, as Terraform makes it"
docker network create "$name" >/dev/null
docker run -d --name "$name-azurite" --network "$name" -p "127.0.0.1:$azurite_port:10000" "$azurite_image" \
	azurite-blob --blobHost 0.0.0.0 --blobPort 10000 --skipApiVersionCheck --loose >/dev/null
for _ in $(seq 60); do
	curl -s -o /dev/null "http://127.0.0.1:$azurite_port/" && break
	sleep 1
done
made=$(blob PUT "$container" '?restype=container' "$(printf '\nrestype:container')")
[ "$(code "$made")" = 201 ] || fail "creating the container: $made"

step "The gateway, with the arguments and variables Differently gives it"
# As the pod runs it: no root, a read-only file system, no capabilities.
docker run -d --name "$name-gateway" --network "$name" -p "127.0.0.1:$gateway_port:7070" \
	--user 65532:65532 --read-only --cap-drop ALL --security-opt no-new-privileges \
	-e ROOT_ACCESS_KEY="$access" -e ROOT_SECRET_KEY="$secret" \
	-e AZ_ACCOUNT_NAME="$account" -e AZ_ENDPOINT="http://$name-azurite:10000/$account" -e AZ_ACCESS_KEY="$dev_key" \
	"$gateway_image" --health /health azure >/dev/null
for _ in $(seq 60); do
	[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$gateway_port/health")" = 200 ] && break
	sleep 1
done
[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$gateway_port/health")" = 200 ] || fail "the gateway never answered on /health"

base="http://127.0.0.1:$gateway_port/$container"

step "HeadBucket: the container is the bucket"
out=$(s3 -I "$base")
[ "$(code "$out")" = 200 ] || fail "HeadBucket: $out"

step "PutObject, GetObject, ListObjectsV2"
printf 'attachment of a note\n' >"$work/hello.txt"
out=$(s3 -X PUT --data-binary "@$work/hello.txt" -H 'Content-Type: text/plain' "$base/notes/1/hello.txt")
[ "$(code "$out")" = 200 ] || fail "PutObject: $out"
out=$(s3 "$base/notes/1/hello.txt")
[ "$(code "$out")" = 200 ] && [ "$(body "$out")" = "attachment of a note" ] || fail "GetObject: $out"
out=$(s3 "$base?list-type=2&prefix=notes/")
[ "$(code "$out")" = 200 ] || fail "ListObjectsV2: $out"
has "$(body "$out")" "<Key>notes/1/hello.txt</Key>"

step "A request without the key, and one with a wrong secret, are refused"
out=$(curl -sS -o /dev/null -w '%{http_code}' "$base/notes/1/hello.txt")
[ "$out" = 403 ] || fail "an unsigned GetObject answered $out"
out=$(curl -sS -o /dev/null -w '%{http_code}' --aws-sigv4 "aws:amz:us-east-1:s3" --user "$access:wrong$secret" "$base/notes/1/hello.txt")
[ "$out" = 403 ] || fail "a GetObject with a wrong secret answered $out"

step "A multipart upload"
out=$(s3 -X POST "$base/uploads/big.bin?uploads")
[ "$(code "$out")" = 200 ] || fail "CreateMultipartUpload: $out"
upload=$(body "$out" | tr '<' '\n' | sed -n 's/^UploadId>//p')
[ -n "$upload" ] || fail "no UploadId in: $out"
head -c 6291456 /dev/zero | tr '\0' 'a' >"$work/part1"
printf 'the last part\n' >"$work/part2"
etags=""
for n in 1 2; do
	out=$(s3 -X PUT --data-binary "@$work/part$n" -D "$work/headers$n" "$base/uploads/big.bin?partNumber=$n&uploadId=$upload")
	[ "$(code "$out")" = 200 ] || fail "UploadPart $n: $out"
	etag=$(tr -d '\r' <"$work/headers$n" | sed -n 's/^[Ee][Tt][Aa][Gg]: *//p')
	[ -n "$etag" ] || fail "UploadPart $n gave no ETag"
	etags="$etags<Part><PartNumber>$n</PartNumber><ETag>$etag</ETag></Part>"
done
out=$(s3 -X POST --data-binary "<CompleteMultipartUpload>$etags</CompleteMultipartUpload>" "$base/uploads/big.bin?uploadId=$upload")
[ "$(code "$out")" = 200 ] || fail "CompleteMultipartUpload: $out"
out=$(s3 -I "$base/uploads/big.bin")
[ "$(code "$out")" = 200 ] || fail "HeadObject after the upload: $out"
has "$(printf '%s\n' "$out" | tr -d '\r' | tr 'A-Z' 'a-z')" "content-length: 6291470"

step "Each object is a plain blob of the same name, and nothing else is there"
names=$(blobs)
has "$names" "notes/1/hello.txt"
has "$names" "uploads/big.bin"
[ "$(printf '%s\n' "$names" | grep -c .)" = 2 ] || fail "the container holds more than the two objects:
$names"
[ "$(containers)" = "$container" ] || fail "the gateway made a container: $(containers)"

step "DeleteObject"
out=$(s3 -X DELETE "$base/notes/1/hello.txt")
[ "$(code "$out")" = 204 ] || fail "DeleteObject: $out"
hasnot "$(blobs)" "notes/1/hello.txt"

printf '\nThe S3 gateway serves an Azure container as Differently runs it (against Azurite; signing in as the stack identity is not covered here).\n'
