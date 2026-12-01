# Differently sandbox browser gateway

A single Cloudflare Worker serves `https://<route-id>.<sandbox-domain>`. Each sandbox port has its own hostname and browser origin. The management console runs on the presenter's laptop and uses the operator's existing Differently API credentials. The control plane continues to place sandboxes and own provider credentials. The Worker can resolve a specific route only with its dedicated credential **and** a valid browser grant.

## Connect and deploy

1. Build the CLI and server from a gateway-enabled commit. Use one Differently Helm control plane with a durable store and private OpenSandbox Kubernetes pools named `azure` and `gcp`. In each OpenSandbox chart, set `gatewayRouteMode: uri`, configure `secureAccess.existingSecret`, and advertise the corresponding ingress Service address. Configure each Differently pool with `trust: private`, a credential reference, and that pool's authenticated lifecycle `apiURL` and `ports: signed`. Keep both lifecycle connections running independently of the local console for sandbox actions and endpoint signing. [OpenSandbox Helm deployment](https://github.com/opensandbox-group/OpenSandbox/blob/release-1.2.0/manifests/HELM-DEPLOYMENT.md)
2. Connect `cloudflared` inside the private networks. Register three **HTTP Workers VPC Services**, one targeting `differently-server.differently.svc:8080`, and one in each network targeting that cluster's `opensandbox-ingress-gateway.opensandbox-system.svc:80`. Configure the ingress addresses advertised by OpenSandbox to use the corresponding URI-mode service origins for this trial and keep `ports: signed` in each pool. `portScheme: http` is appropriate for an HTTP service over the encrypted tunnel. The Worker uses fixed per-pool bindings and the control plane supplies the signed ingress path on every request. The connector must reach each Service under Kubernetes network policy. The trial registered each Service by ClusterIP with its corresponding tunnel ID. The control-plane API can alternatively be at an existing HTTPS origin by omitting `--control-service`. [Workers VPC services and role requirements](https://developers.cloudflare.com/workers-vpc/configuration/vpc-services/)
3. In the chosen Cloudflare zone, arrange proxied wildcard DNS for `*.<sandbox-domain>` and an active edge certificate covering that name. With no origin for the wildcard, Cloudflare documents using a proxied AAAA pointed at `100::`. A hostname like `<route-id>.sandboxes.example.com` needs deeper wildcard coverage than Universal SSL on the `example.com` zone provides. Confirm the certificate before the demo. Use a dedicated sandbox domain since the apps in sandboxes can serve their own content. [Worker Routes](https://developers.cloudflare.com/workers/configuration/routing/routes/) · [Universal SSL coverage](https://developers.cloudflare.com/ssl/edge-certificates/universal-ssl/limitations/)
4. Generate a high-entropy credential, for example with `openssl rand -hex 32`. Store it in the existing secret manager and set the server environment through Helm. Supply the same credential securely to deployment as `DIFFERENTLY_GATEWAY_CREDENTIAL`. The Helm values contain the Secret reference.

   ```yaml
   server:
     extraEnv:
       # Retain existing runtime API key entries when combining Helm values.
       - name: DIFFERENTLY_GATEWAY_DOMAIN
         value: sandboxes.example.com
       - name: DIFFERENTLY_GATEWAY_CREDENTIAL
         valueFrom:
           secretKeyRef:
             name: sandbox-gateway
             key: resolver-credential
   ```

5. Install Wrangler on PATH. Review the plan, then run it with `--apply` once approved. For a local interactive login append `--login` to the apply command. Use the same account, Worker name and zone for updates. Wrangler handles the Worker and route. DNS, certificates, tunnels, and VPC Services are prerequisites managed separately.

   ```bash
   gateway_args=(
     --account "$CLOUDFLARE_ACCOUNT_ID"
     --name differently-sandbox-gateway
     --domain "$SANDBOX_DOMAIN" --zone "$CLOUDFLARE_ZONE"
     --control-origin http://differently-server.differently.svc:8080
     --control-service "$CONTROL_VPC_SERVICE_ID"
     --pool-service "azure=$AZURE_VPC_SERVICE_ID"
     --pool-service "gcp=$GCP_VPC_SERVICE_ID"
   )
   differently gateway deploy "${gateway_args[@]}"
   differently gateway deploy "${gateway_args[@]}" --dry-run
   differently gateway deploy "${gateway_args[@]}" --apply
   ```

   For an account already authenticated with Cloudflare's `cf` CLI, export the same Worker and configuration and deploy it through `cf`. The exported directory is new and contains only source and non-secret configuration.

   ```bash
   differently gateway deploy "${gateway_args[@]}" --export-dir ./sandbox-worker
   (
     cd ./sandbox-worker
     npm init -y
     npm pkg set type=module
     npm install --save-dev --save-exact cf@1.0.0-rc.4 wrangler@4.170.0
     cf migrate wrangler.json --no-install --bundler wrangler
     cf deploy --dry-run --provision=false
     umask 077
     secret=$(mktemp)
     trap 'rm "$secret"' EXIT
     jq -n '{ROUTE_CREDENTIAL: env.DIFFERENTLY_GATEWAY_CREDENTIAL}' > "$secret"
     cf deploy --provision=false --secrets-file "$secret"
   )
   ```

   In GitHub Actions, install a pinned Wrangler version and run the same apply command with a pre-provisioned `CLOUDFLARE_API_TOKEN` and the dedicated resolver secret in the step environment. The Cloudflare principal needs access to the target Worker and zone route and permission to bind the existing VPC Services. The CLI sends the resolver secret through Wrangler's secrets file upload inside a private temporary directory and removes the directory after deployment. Keep shell tracing and full request-URL logging disabled for the trial. Initial access URLs are bearer credentials. [Wrangler upload and auth flags](https://developers.cloudflare.com/workers/wrangler/commands/workers/)

## Present and record

Run against the one control plane with an operator key and a demo project. Keep `differently console` open on your laptop while you launch the sandboxes. Select Launch and choose each pool, or use the equivalent commands below. The Python fixture requires a Python-based sandbox image like the one in the Helm trial.

```bash
differently console
```

In a second terminal with the same CLI settings and project, from the repository root:

```bash
umask 077
session=$(mktemp -d)
app="$PWD/deploy/gateway/demo-app.py"
start_app() {
  differently sandbox files put "$2" "$app" /tmp/dly-gateway-demo.py
  differently sandbox exec "$2" -- python -c \
    'import subprocess,sys; subprocess.Popen(["python","/tmp/dly-gateway-demo.py",*sys.argv[1:]],stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,start_new_session=True)' \
    "$1" "$2"
}
for pool in azure gcp; do
  sb=$(differently sandbox create --pool "$pool" --profile small --ttl 1800 \
    --capability ports.expose --wait -o json | jq -er --arg pool "$pool" 'select(.pool == $pool) | .id')
  printf '%s\n' "$sb" > "$session/$pool.id"
  start_app "$pool" "$sb"
  differently sandbox port "$sb" 8080 -o json > "$session/$pool.route"
done
```

- Compare each running record from `differently sandbox get ID` with the authenticated OpenSandbox list on each cluster, filtered by the `differently-sandbox-id` metadata field. Confirm the expected cloud, sandbox ID, pool and backend ID.
- Open each route file's `url` privately. Confirm the two hosts end in the same chosen sandbox domain, differ from each other, and display the expected cloud and sandbox ID. The first HTTP visit redeems the bearer link for an expiring host-only cookie and redirects to a clean URL. The same URL payload can be requested again while its grant is active. Use `--mode native` for the provider address when needed. Confirm a clean hostname in a fresh profile returns **404** from the Worker, and that moving one grant to the other hostname returns **404**. Keep bearer URLs and cookies out of recordings and artifacts.
- Close the local console and reload both app pages. To switch placement, run `differently admin pool use azure`, then create one further sandbox without `--pool`. Assert Azure in the record and provider list, start the app, and open its gateway URL. Reload both original pages again.
- Test expiry independently by exposing a different port with `--ttl 10` and verifying the link fails after ten seconds. Start an HTTP listener on that port as well if you want to show HTTP 200 before the deadline. Test revocation with `differently sandbox port ID 8080 --revoke` and reload the previously authorized tab. Delete all demo sandboxes with `differently sandbox delete ID...` and confirm routes still active before deletion now return **404**. Expiry and revocation apply on new requests and new upgrade handshakes. Existing HTTP streams and upgraded sessions may continue until they end. For a WebSocket trial, use a WebSocket-capable app and record the handshake and a round trip over the private ingress. The shipped presenter fixture is HTTP-only.
- Run the Helm demo's egress probe separately and record allowed and denied results independently of browser routing. Archive only statuses, hostnames, sandbox and backend IDs, and redacted screenshots.

## Move or remove

To move the control plane, migrate its durable store, installation identity and provider credential configuration, preserve the sandbox domain, and configure the gateway credential on the destination. Connect both runtime APIs, then repoint the control VPC Service or redeploy the same Worker and route with the new control service and origin. Existing port grant state moves with the sandbox records. Changing the preferred execution pool only changes new placement and requires no gateway deployment.

To end the trial, delete the demo sandboxes and check both backend lists. Delete the Worker or remove its wildcard route, clear the gateway environment and remove the dedicated credential from its secret stores. Remove the trial's wildcard DNS and certificate if dedicated, then remove trial-only VPC Services, stop the tunnel connectors and delete their tunnels. Delete the dedicated Azure resource group. In GCP delete the trial instance and boot disk, then delete its SSH firewall rule, subnet, network, and any reserved address. Verify both provider inventories. Shared zones, certificates and connectors may serve other traffic, so check ownership before removal.

## Verification record

The December 1, 2026 trial ran Differently `0.1.0-gateway.1566dc5` on GCP with a single SQLite-backed Helm control plane. The two private OpenSandbox 1.2.0 pools ran on k3s in Azure East US and GCP us-central1-a. A service on the GCP VM held a host-key-verified SSH bridge for the private Azure lifecycle API. Cloudflare `cf` 1.0.0-rc.4 migrated the generated Wrangler config and deployed one Worker, one wildcard route, and three private VPC bindings. Chrome rendered the console on `127.0.0.1`. Sandboxes were created through the laptop CLI against the same control plane.

| Sandbox | Provider-confirmed pool | Chrome on the shared domain |
| --- | --- | --- |
| `sbx_01m8sq4jcdkb3g09pfvh0yhe7p` | Azure, East US | 200 at `01m8sq4jcdkb3g09pfvh0yhe7p-8080.sandboxes.openworklabs.com` |
| `sbx_01m8sq9644b2sgbr4kjpv3bb02` | GCP, us-central1-a | 200 at `01m8sq9644b2sgbr4kjpv3bb02-8080.sandboxes.openworklabs.com` |
| `sbx_01m8sqa3y1jcaw68fqpd1cd4c0` | Azure after preference switch | 200 at `01m8sqa3y1jcaw68fqpd1cd4c0-8080.sandboxes.openworklabs.com` |

- Both original browser routes still returned 200 after the loopback console stopped and after the Azure preference switch. Each page displayed the expected cloud and sandbox ID. The initial URL redirected to its clean hostname after setting a host-only cookie.
- Anonymous requests, borrowed tokens for another sandbox or port, the expired 15-second link, and the revoked link and cookie returned 404. The resolver credential returned 401 for sandbox creation and deletion, policy writes, and provider secret access. All three demo sandboxes terminated and disappeared from both authenticated provider lists. Previously active routes returned 404.
- The Azure protocol probe received two HTTP chunks two seconds apart and completed a WebSocket 101 handshake and echo through the Worker and private ingress.
- In the separate sandbox egress probes, each cloud returned HTTPS 200 for the allowed fixture, denied DNS for the disallowed hostname, denied direct TCP to its known IP, and returned 200 again for the allowed fixture.
- Cloudflare's existing Browser Integrity Check rejected the first Python HTTP probe with error 1010. Chrome and the HTTP assertions using a browser user agent passed. The zone's Browser Integrity Check configuration was preserved.
- Local checks passed for `make verify`, 6 Worker tests, the CLI's credential-free bundle export, and the Postgres conformance and server acceptance suites against a temporary PostgreSQL 18.6 instance. Docker registry DNS prevented pulling the local PostgreSQL 17 image. Wrangler 4.170.0 and the `cf` migration path both compiled the three-binding configuration in dry runs. The follow-up review added the bundle export and preserved application query escaping after the hosted trial. Focused tests cover both changes.

## Other gateway targets and providers

| Target | Current result |
| --- | --- |
| OpenSandbox | Signed URI ingress worked live on Azure and GCP. Every request resolves against the sandbox record and gets a current signed ingress path. |
| Daytona | The native adapter requests a signed preview URL with a one-hour lifetime. Gateway integration still needs to validate the URL layout, required headers, refresh, and subpath forwarding with a Daytona sandbox. |
| Freestyle | The native adapter creates public TLS access. A future gateway grant would restrict the Differently hostname while the public provider hostname could remain reachable directly. Gateway integration and live verification are pending. |
| Vercel | Vercel supports wildcard TLS with its nameservers, HTTP streaming, and WebSocket upgrades in Functions. A prototype would need authenticated private routing into Azure and GCP, such as a Secure Compute network with private connectivity, and must verify connection lifetimes against Function duration limits. This was a documentation review. |

[OpenSandbox signed URI contract](https://github.com/opensandbox-group/OpenSandbox/blob/main/oseps/0011-secure-access-endpoint.md) · [Vercel wildcard DNS](https://vercel.com/docs/domains/working-with-domains) · [Vercel streaming](https://vercel.com/docs/functions/streaming-functions) · [Vercel WebSockets](https://vercel.com/changelog/websocket-support-is-now-generally-available) · [Vercel private connectivity](https://vercel.com/kb/guide/hosting-backend-apis)
