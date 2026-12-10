# Give your agent a browser

Run headless Chromium inside a Differently sandbox and bring a screenshot
back to your agent. The built-in page needs no network access. This example
uses a container pool that advertises exec and file transfer. VM pools may
need a prepared native template.

## Prepare the template

From the repository root, build for the runtime's architecture. Push the image
to a registry the runtime can pull from, then use the published image digest.

```sh
docker build -t REGISTRY/agent-browser:TAG examples/agent-browser
docker push REGISTRY/agent-browser:TAG
differently admin template set agent-browser --image POOL=REGISTRY/agent-browser@sha256:DIGEST
```

Replace `REGISTRY`, `TAG`, `POOL`, and `DIGEST` with the actual values. The
recipe pins the Debian base image. Its package build takes the Chromium
security update available from Debian at build time. Pin the published image
digest when registering the template.

## Capture a screenshot

Connect the CLI using a project key. Run the following as one shell script
with `jq` installed.
If your command times out before it prints an ID, the TTL is a cleanup
backstop.

```sh
set -eu
id=$(differently sandbox create --template agent-browser --capability exec,files --ttl 300 -o json | jq -er .id)
trap 'differently sandbox delete "$id" >&2' EXIT
differently sandbox wait "$id"
differently sandbox exec "$id" -- differently-browser
differently sandbox files get "$id" /tmp/agent-browser.png ./agent-browser.png
differently sandbox get "$id"
differently sandbox delete "$id"
trap - EXIT
```

The title should be **Hello from a Differently browser**, and
`agent-browser.png` should show the sample page. Check the sandbox record to
see its pool, and verify the sandbox becomes terminated after deletion.

The fixture contains trusted local content and runs without Chromium's own
sandbox. To capture an external page you are authorized to test, pass an HTTPS
URL to `differently-browser`. That path requires Chromium sandbox support in
the runtime and outbound access to the page. If either is unavailable, use
the fixture to check that browser capture itself works. The command returns
an error on a failed capture. It uses no network debug port or desktop viewer.
