# Differently sandbox browser gateway

A single Cloudflare Worker serves `https://<route-id>.<sandbox-domain>`. Each sandbox port has its own hostname and browser origin. The management console runs on the presenter's laptop and uses the operator's existing Differently API credentials. The control plane continues to place sandboxes and own provider credentials. The Worker can resolve a specific route only with its dedicated credential **and** a valid browser grant.

## Connect and deploy

1. Use one Differently control plane with a durable store and two private OpenSandbox Kubernetes pools named `azure` and `gcp`. The December 1 Helm demo used one GCP control plane, an OpenSandbox 1.2 URI-mode Secure Access ingress in each cluster, and the existing Azure/GCP pool configuration. Deploy the candidate CLI and server on top of that contract. Keep an authenticated runtime API connection from the control plane to both pools for lifecycle actions and endpoint signing. For a persistent trial, that connection must live with the infrastructure. The earlier demo's SSH bridge depended on the presenter session.
2. Connect `cloudflared` inside the private networks. Register three **HTTP Workers VPC Services**, one targeting `differently-server.differently.svc:8080`, and one in each network targeting that cluster's `opensandbox-ingress-gateway.opensandbox-system.svc:80`. Configure the ingress addresses advertised by OpenSandbox to use the corresponding URI-mode service origins for this trial and keep `ports: signed` in each pool. `portScheme: http` is appropriate for an HTTP service over the encrypted tunnel. The Worker uses fixed per-pool bindings and the control plane supplies the signed ingress path on every request. The connector must reach each Service under Kubernetes network policy. The control-plane API can alternatively be at an existing HTTPS origin by omitting `--control-service`. [Workers VPC services and role requirements](https://developers.cloudflare.com/workers-vpc/configuration/vpc-services/)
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

   In GitHub Actions, install a pinned Wrangler version and run the same apply command with a pre-provisioned `CLOUDFLARE_API_TOKEN` and the dedicated resolver secret in the step environment. The Cloudflare principal needs access to the target Worker and zone route and permission to bind the existing VPC Services. The CLI sends the resolver secret through Wrangler's secrets file upload inside a private temporary directory and removes the directory after deployment. Keep shell tracing and full request-URL logging disabled for the trial. Initial access URLs are bearer credentials. [Wrangler upload and auth flags](https://developers.cloudflare.com/workers/wrangler/commands/workers/)

## Present and record

Run against the one control plane with an operator key and a demo project. Keep `differently console` open on your laptop while you launch the sandboxes. Select Launch and choose each pool, or use the equivalent commands below. The Python fixture requires a Python-based sandbox image like the one in the Helm trial.

```bash
umask 077
session=$(mktemp -d)
app="$PWD/deploy/gateway/demo-app.py"
differently console
# In a second terminal with the same CLI settings and session path:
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
- Open each route file's `url` privately. Confirm the two hosts end in the same chosen sandbox domain, differ from each other, and display the expected cloud and sandbox ID. The first HTTP visit redeems the bearer link for an expiring host-only cookie and redirects to a clean URL. The same URL payload can be requested again while its grant is active. Use `--mode native` for the provider address when needed. Confirm a clean hostname in a fresh profile returns **404**, and that moving one grant to the other hostname returns **404**. Keep bearer URLs and cookies out of recordings and artifacts.
- Close the local console and reload both app pages. To switch placement, run `differently admin pool use azure`, then create one further sandbox without `--pool`. Assert Azure in the record and provider list, start the app, and open its gateway URL. Reload both original pages again.
- Test expiry independently by exposing a different port with `--ttl 10` and verifying the link fails after ten seconds. Start an HTTP listener on that port as well if you want to show HTTP 200 before the deadline. Test revocation with `differently sandbox port ID 8080 --revoke` and reload the previously authorized tab. Delete all demo sandboxes with `differently sandbox delete ID...` and confirm routes still active before deletion now return **404**. Expiry and revocation apply on new requests and new upgrade handshakes. Existing HTTP streams and upgraded sessions may continue until they end. For a WebSocket trial, use a WebSocket-capable app and record the handshake and a round trip over the private ingress. The shipped presenter fixture is HTTP-only.
- Run the Helm demo's egress probe separately and record allowed and denied results independently of browser routing. Archive only statuses, hostnames, sandbox and backend IDs, and redacted screenshots.

## Move or remove

To move the control plane, migrate its durable store, installation identity and provider credential configuration, preserve the sandbox domain, and configure the gateway credential on the destination. Connect both runtime APIs, then repoint the control VPC Service or redeploy the same Worker and route with the new control service and origin. Existing port grant state moves with the sandbox records. Changing the preferred execution pool only changes new placement and requires no gateway deployment.

To end the trial, delete the demo sandboxes and check both backend lists. Delete the Worker or remove its wildcard route, clear the gateway environment and remove the dedicated credential from its secret stores. Remove the trial's wildcard DNS and certificate if dedicated, then remove trial-only VPC Services, tunnel connectors and tunnels. Tear down the trial cloud resources using the Azure/GCP Helm demo teardown and verify both inventories. Shared zones, certificates and connectors may serve other traffic, so check ownership before removal.

## Verification record

| Scope | Result |
| --- | --- |
| Azure/GCP Helm baseline, December 1, 2026 | Prior run verified one GCP control plane, two OpenSandbox pools, both signed native URLs through laptop-local forwards, Azure placement after switching the preferred pool, independent egress checks, and teardown. Evidence is in `deploy/demo/cross-cloud/VERIFICATION.md` at Differently commit `17dcef8` on the Helm demo branch. |
| Control plane | Automated fixtures exercised placement on both named pools, distinct sandbox and port hostnames, token isolation, expiry, revocation, deletion, native exposure, and credential denials for sandbox creation and deletion, policy writes, and secret access. |
| Worker | Local tests exercised link redemption, HTTP forwarding to the right binding, streaming bodies, header and cookie handling, redirect rewriting, and forwarding an upgrade request. Wrangler 4.170.0 compiled the generated Worker and its three VPC bindings with `--dry-run`. |
| Hosted trial | Pending an approved Cloudflare account and wildcard domain and restored Azure/GCP infrastructure. Hosted TLS, private tunnel reachability, browser independence, provider placement switch via the gateway, and a real WebSocket round trip are unverified. |

The gateway implements signed OpenSandbox URI ingress. Daytona's current adapter requests a signed preview URL with a one-hour lifetime. Its signed URL layout, upstream header behavior and refresh need a provider-specific integration and live test. Freestyle's adapter opens public TLS access. Its public upstream can remain reachable directly even when a future Differently gateway link is protected. Both retain their existing native port flow. Vercel evaluation follows the live Cloudflare trial. [OpenSandbox signed URL contract](https://github.com/opensandbox-group/OpenSandbox/blob/main/oseps/0011-secure-access-endpoint.md) · [Cloudflare Worker WebSocket handling](https://developers.cloudflare.com/workers/runtime-apis/response/)
