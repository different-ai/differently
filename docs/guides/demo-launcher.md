# Try a sandbox

Open **Try a sandbox** from installation readiness or the local console. You can also run `differently console --demos`. The launcher recommends one eligible demo and keeps the other cards in **Browse more demos**. A demo uses normal sandbox placement and project limits. Stop deletes the sandbox and confirms termination. The configured TTL covers sessions that close before cleanup.

## Configure the gallery

Set `demoGallery` in `config.yaml`, or `config.demoGallery` in a Helm values overlay. Use the [values example](../../examples/demo-launcher/values.yaml) with your normal installation values. [The gallery workloads](../../examples/gallery/README.md) hold the full six-demo catalog, the published images and each demo's acceptance check. The gallery uses the version 1 workload manifest with `version`, `demos` and optional `verification`. A demo has a stable ID, a display title, and a `kind` of `sandbox` or `integration`. Set `enabled` to opt in, `hidden` to remove a card, and `recommended` to prefer an eligible card. Disabled entries show Coming soon. Unconfigured cards for the sample web app, Android, Omarchy, DOOM, Blender and OpenWork are disabled.

For a sandbox demo, select a logical template with explicit per-pool image or snapshot mappings. Set the required API `capabilities`, a resource `profile` or explicit `resources`, and `ttlSeconds` between 60 and 1800. Use `requirements` for conditions you verified in the target environment, such as protected browser access or KVM in the emulator container. Record an entry at `verification.<demo-id>.<pool>` with the exact mapped `image`, the observed `requirements`, and an optional evidence reference. Renew verification when the image or runtime setup changes. The launcher intersects these records with the current template before running placement preview. A second pool appears only if placement ranks it eligible with capacity.

Choose one result for a sandbox demo.

| Result | Configuration |
| --- | --- |
| Browser app | Set `port.number` and optionally an absolute viewer path in `port.path`. The launcher prefers pools that advertise `ports.local`. Install the [sandbox browser gateway](../../deploy/gateway/README.md) only to offer explicit sharing. |
| Artifact | Set an absolute guest `output.path` and optional `output.mediaType`. The launcher downloads the file from that sandbox. |
| OpenWork handoff | Use `kind: integration` and a credential-free HTTPS `handoff.url`. Add `handoff.instructions` and the `handoff.required` settings to display. Use a project-scoped credential reference through OpenWork's secret store. |

Use `command` for an optional argument vector to run once after the sandbox boots. It may contain the whole-argument placeholders `{pool}`, `{region}`, and `{sandboxId}`. An image or snapshot that starts the workload at boot can omit it. An optional `actionLabel` names the user's next action. Display text is rendered as text. The integration handoff creates no sandbox.

## Run from a terminal

Set the normal Differently API URL and operator credential. Use the configured project or pass `--project PROJECT_ID`.

```sh
differently demos list
differently demos launch sample-web
differently demos status SANDBOX_ID
differently demos open SANDBOX_ID
differently demos stop SANDBOX_ID
```

Use `--pool POOL` to select a currently eligible pool. `--no-wait` returns the ID as soon as a launch is accepted. Use `differently demos artifact SANDBOX_ID > render.png` for an artifact demo. `differently demos launch openwork` returns handoff instructions. `GET /v1/admin/demos` reads the installation's configuration and browser gateway status with an operator key. The CLI and browser use the same placement and sandbox operations.

**Open locally** uses your authenticated Differently connection and a listener on `127.0.0.1`. Launch, status and local access create no browser grant, provider preview URL or ingress. Use `differently sandbox open SANDBOX_ID PORT` for an arbitrary sandbox app. Add `--no-open` to print the local address for another browser or client. Keep the command or console open while using it. The forward carries HTTP and WebSocket traffic. This demo path strips cookies and accepts same-origin requests. OpenSandbox pools using the authenticated lifecycle server proxy can advertise `ports.local`. The proxy was checked with OpenSandbox 1.2.0. Upstream maintains this proxy for bug and security fixes. [OpenSandbox server configuration](https://github.com/opensandbox-group/OpenSandbox/blob/main/server/configuration.md) When an execution pool lacks it, the launcher explains that local access is unavailable.

**Publish link** is an explicit choice for a pool served by the Differently browser gateway. Anyone holding the link can open it until expiry or revocation. Use `differently demos publish SANDBOX_ID` to create the link and see its expiry. Use `differently demos revoke SANDBOX_ID` to invalidate it before expiry. Publishing uses the gateway and never generates a provider-native preview link.
