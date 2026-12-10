# Install OpenWork Den on an existing Kubernetes context

This evaluation installs OpenWork EE **0.18.75** from its private release, runs its database migration against a fresh MySQL 8.4 instance, and brings up Den Web and Den API. The browser and API use loopback port forwards. A default StorageClass, Helm, kubectl, and read access to the chart and both images are required. The MySQL volume has no backups.

## Install and sign in

1. Copy this directory to your project. In `differently.yaml`, set `context` to the exact name shown by `kubectl config get-contexts -o name` and change `adminEmail`. Use a fresh namespace for this evaluation. Set `OPENWORK_REGISTRY_USERNAME` and `OPENWORK_REGISTRY_TOKEN` in the shell from your secret store. Use a package-read credential appropriate for the cluster. Differently uses it to pull the chart and writes an image pull Secret in the stack namespace.

2. From that directory, run the product CLI. The first diff lists the chart, MySQL, the credential Secret, and the image pull Secret. Apply waits for the database, the migration, and the app. The next diff should report a match.

   ```sh
   differently diff -f differently.yaml
   differently apply -f differently.yaml
   differently diff -f differently.yaml
   ```

3. In two terminals, forward each service from the **same context and namespace** as the stack. Replace `kind-openwork` if you chose a different context.

   ```sh
   kubectl --context kind-openwork -n openwork-eval port-forward --address 127.0.0.1 svc/openwork-den-web 18480:3005
   ```

   ```sh
   kubectl --context kind-openwork -n openwork-eval port-forward --address 127.0.0.1 svc/openwork-den-api 18481:8788
   ```

4. Check readiness and first-admin availability, then open [administrator setup](http://127.0.0.1:18480/setup). Use the nominated email and the one-time code from `openwork-eval/openwork`, key `DEN_INITIAL_ADMIN_BOOTSTRAP_CODE`. `differently apply` ends with the `kubectl` command that reads that key with your own access, and `differently status` says it again; Differently never prints the code itself. After account creation the status changes from `available` to `complete`.

   ```sh
   curl -fsS http://127.0.0.1:18480/api/ready
   curl -fsS http://127.0.0.1:18481/ready
   curl -fsS http://127.0.0.1:18481/v1/auth/bootstrap/status
   ```

An existing **EKS** context uses the same stack entry. The install wizard offers GKE and AKS. For EKS, set `context` explicitly, verify the identity and cluster with kubectl, and use the commands above. An EKS cluster needs a working default StorageClass and volume provisioner, or supply `needs.database.existing: env:OPENWORK_DATABASE_URL` for a reachable MySQL database. Use an empty database for first install. The acceptance cluster ran locally. An AWS EKS run is still outstanding.

## What runs a sandbox

The Den evaluation uses OpenWork's stub worker provisioner. OpenWork 0.18.75 includes the Differently sandbox provider package. Its published chart and runner predate the `workbotDifferently` feature and the runner's `HEADLESS_DIFFERENTLY_*` configuration. Installing Den here gives you a functioning organization control plane. A Workbot conversation requires a compatible runner build, the organization feature, a model, an approved template, and a project-scoped Differently key. See the [runner configuration](../../../../../docs/guides/openwork.md#3-turn-it-on-in-openwork).

## Acceptance on 2026-12-03

| Check | Observation |
|---|---|
| Release identity | OpenWork v0.18.75, source tag `b13ee8e453018d6220db33db57f95085dd18a796`. Published Helm chart digest `sha256:0f89c1bdf2bd06dbd4b33a9005cc338e495d51b35f8ec557890f91256b19bbd9`. Den Web and API were the release's Linux arm64 images. |
| Product install | The six `differently chart check` items passed. `differently diff` showed one create. `differently apply` completed on kind v0.33.0 (Kubernetes v1.37.0) with three ready pods, zero restarts and zero Ingress resources. Repeat diff and apply both reported a match, with Helm still at revision 1. For this run the official chart was pulled with Helm and the two official images preloaded into the disposable node. The setup file used that chart directory and omitted the registry block. |
| Actual sign-in | API `/health`, `/ready` and `/v1/auth/bootstrap/status`, and Web `/api/health`, `/api/ready`, `/setup` and `/install` all returned HTTP 200. The API allowed the configured web origin. A disposable local administrator verified the code, registered through Den Web's auth proxy, and signed in with a fresh session. Bootstrap then reported `complete`. |
| OpenWork provider → Differently → OpenSandbox | OpenWork's release-matching `@openwork/sandbox-differently` live suite passed 13/13 using a one-hour project key on a local Differently server and a real OpenSandbox Docker pool. The suite exercised idempotency, command results, files, pause/resume, snapshots and destruction. Port exposure was disabled and storage volumes were unadvertised. Their conditional cases did no live port or volume I/O. |
| Vendor contracts | OpenSandbox server and execd release-1.2.0 passed all seven live level-0 checks. Five OpenSandbox HTTP recordings replayed. Daytona and Freestyle each passed all seven level-0 assertions against their API fakes. The run used no external vendor account, model turn, public DNS, cloud cluster or Workbot desktop image. |

To repeat the pool checks with a disposable OpenSandbox Docker runtime configured for the repository's live tests:

```sh
OPENSANDBOX_URL=http://127.0.0.1:38191/v1 OPENSANDBOX_SUITE=acid-level-0 \
  go test -tags live -count=1 -run '^TestLiveOpenSandbox$' ./internal/adapters/opensandbox
go test -count=1 -run 'TestReplayRecordings|TestAcidAgainstFake|TestAcidAgainstFreestyleFake' \
  ./internal/adapters/opensandbox ./internal/adapters/daytona ./internal/adapters/freestyle
```

For the application-side contract use an authorized OpenWork checkout with dependencies installed. Set `DIFFERENTLY_URL` and `DIFFERENTLY_API_KEY` to a disposable Differently installation and its project key. Select the pool's actual image or template. From the OpenWork root run:

```sh
DIFFERENTLY_TEMPLATE=debian:bookworm-slim DIFFERENTLY_ENDPOINTS=false \
  NODE_OPTIONS=--conditions=development pnpm --dir packages/sandbox-differently test:live
```
