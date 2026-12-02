#!/usr/bin/env bash
set -euo pipefail

target=${1:?Expected web, blender, or doom}
image=${2:?Expected an image reference}
container=
cleanup() {
  if [[ -n "$container" ]]; then docker rm -f "$container" >/dev/null; fi
}
trap cleanup EXIT

case "$target" in
  web)
    container=$(docker run -d -p 127.0.0.1::8080 "$image" sleep 300)
    docker exec "$container" /opt/gallery/start 'smoke<pool>' 'smoke-region' 'smoke-sandbox'
    url="http://$(docker port "$container" 8080/tcp)"
    curl -fsS --max-time 5 --retry 15 --retry-delay 1 --retry-all-errors "$url/ready" | grep -Fx ready
    curl -fsS "$url/" | grep -F '<dd>smoke&lt;pool&gt;</dd><dt>Region</dt><dd>smoke-region</dd><dt>Sandbox ID</dt><dd>smoke-sandbox</dd>'
    ;;
  blender)
    docker run --rm "$image" sh -ec '
      /opt/gallery/start
      test "$(od -An -N8 -tx1 /tmp/gallery-render.png | tr -d " \n")" = 89504e470d0a1a0a
      test "$(wc -c </tmp/gallery-render.png)" -gt 1000
    '
    ;;
  doom)
    container=$(docker run -d -p 127.0.0.1::6080 "$image" sleep 300)
    docker exec "$container" /opt/gallery/start
    endpoint=$(docker port "$container" 6080/tcp)
    curl -fsS --max-time 5 --retry 15 --retry-delay 1 --retry-all-errors "http://$endpoint/viewer.html" | grep -F 'new RFB'
    curl -fsS "http://$endpoint/core/rfb.js" -o /dev/null
    docker exec "$container" sh -ec '
      for attempt in $(seq 1 20); do
        if DISPLAY=:91 xwininfo -root -tree | grep -Ei "chocolate doom|freedoom"; then exit 0; fi
        sleep 1
      done
      cat /tmp/gallery-doom.log
      exit 1
    '
    python3 - "$endpoint" <<'PYTHON'
import base64
import http.client
import os
import sys

connection = http.client.HTTPConnection(sys.argv[1], timeout=10)
connection.request("GET", "/websockify", headers={
    "Connection": "Upgrade",
    "Upgrade": "websocket",
    "Sec-WebSocket-Key": base64.b64encode(os.urandom(16)).decode(),
    "Sec-WebSocket-Version": "13",
    "Sec-WebSocket-Protocol": "binary",
})
response = connection.getresponse()
assert response.status == 101, response.status
connection.close()
PYTHON
    ;;
  *) echo "Unsupported smoke target: $target" >&2; exit 2 ;;
esac
