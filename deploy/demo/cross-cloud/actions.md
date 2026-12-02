# Run GitHub Actions against the cross-cloud demo

The workflow deploys the `differently` Helm release on GCP k3s. Its smoke
test creates one sandbox in each of the GCP and Azure OpenSandbox pools.

| Verified December 1, 2026 | Helm revision | GCP and Azure |
| --- | ---: | --- |
| [First dispatch](https://github.com/different-ai/differently-demo-actions/actions/runs/46750828907) | 2 | Both sandboxes executed a command and terminated. |
| [Repeat dispatch](https://github.com/different-ai/differently-demo-actions/actions/runs/46751399590) | 3 | Two new sandboxes executed and terminated. The server Deployment UID, generation, and spec stayed the same. |

Both runs used the same Git commit, chart archive, and ordered values. The
links require access to the private demo repository.

## Prepare the deployment repository

1. Follow the [demo bring-up](README.md#bring-up) in the approved cloud
   window. Keep the Azure OpenSandbox port-forward and the GCP reverse SSH
   tunnel running throughout both dispatches. Check that both pools are
   healthy and accepting work. Use a fresh installation before the presenter
   demo's placement switch drains GCP.
2. In a private repository with access limited to the demo team and fork
   workflows disabled, copy the [workflow and helpers](../../github-actions/README.md).
   Commit `control.yaml`, the **current session's** `bridge-values.yaml`,
   and the chart archive used for bring-up. Set the workflow's `VALUES`
   and `VALUES_OVERRIDES` to those two files in that order. Set
   `CHART_PATH`, `CHART_VERSION`, and `CHART_SHA` for the archive. Get
   the version with `helm show chart "$chart"` and the digest with
   `shasum -a 256 "$chart"`. Use release and namespace `differently`,
   and context `differently-deploy`. Keep the preloaded image, bridge,
   PVC and Secrets from bring-up in place.
3. Commit the workflow on the default branch so it can be dispatched. Create
   the `differently-private-kubernetes` GitHub Environment and apply the
   repository owner's deployment branch and review rules. Set the shell
   variables below in the operator terminal used for bring-up.

```bash
repo=OWNER/PRIVATE-REPOSITORY
ref=main
environment=differently-private-kubernetes
export KUBECONFIG="$session/kubeconfig"
gh api -X PUT "repos/$repo/environments/$environment" --silent
```

## Create the project-scoped smoke key

Use the operator URL and credentials from [bring-up](README.md#connect-and-install)
in this terminal. Verify the operator endpoint first with `differently console -o json`.

```bash
(
  set -euo pipefail
  umask 077
  project=$(differently admin org create github-actions-demo \
    --default-project workflow-smoke -o json | jq -er .project.id)
  key_file=$(mktemp "$session/smoke-key.XXXXXX")
  trap 'unlink "$key_file"' EXIT
  differently key create workflow-smoke --key-project "$project" \
    --scope sandboxes:read,sandboxes:write,sandboxes:exec --ttl-hours 2 -o json > "$key_file"
  jq -er .id "$key_file" > "$session/smoke-key-id"
  jq -er .token "$key_file" | gh secret set DIFFERENTLY_SMOKE_KEY -R "$repo" -e "$environment"
  gh variable set DIFFERENTLY_PROJECT -R "$repo" -e "$environment" -b "$project"
  gh variable set DIFFERENTLY_URL -R "$repo" -e "$environment" \
    -b http://differently-server.differently.svc:8080
  gh variable set DIFFERENTLY_SMOKE_POOLS -R "$repo" -e "$environment" -b 'gcp azure'
)
```

## Register a single-job runner and dispatch

Apply the [runner RBAC](actions-runner-rbac.yaml) once. The RoleBinding grants
the service account in `differently-ci` access to Helm's release namespace.
The [runner Pod](actions-runner-pod.yaml) uses its projected identity, checks
that it can patch Deployments and cannot list Secrets in `opensandbox-system`,
and checks the internal Differently API before registering. Its label is
`differently-deploy-private-kubernetes`.

```bash
kubectl --context demo-gcp create -f "$demo/actions-runner-rbac.yaml"

start_runner() (
  set -euo pipefail
  umask 077
  runner=$1
  token_file=$(mktemp "$session/runner-token.XXXXXX")
  trap 'unlink "$token_file"' EXIT
  gh api -X POST "repos/$repo/actions/runners/registration-token" --jq .token > "$token_file"
  kubectl --context demo-gcp -n differently-ci create secret generic "$runner" \
    --from-file="token=$token_file"
  sed -e "s|DEMO_REPOSITORY|$repo|g" -e "s|RUNNER_NAME|$runner|g" \
    "$demo/actions-runner-pod.yaml" | kubectl --context demo-gcp create -f -
)

start_runner dly-actions-1
gh api "repos/$repo/actions/runners" --jq '.runners[] | {name, status, busy}'
```

Wait for the runner to report `online`. The first container image pull can
take a few minutes. Check `kubectl --context demo-gcp -n differently-ci logs
dly-actions-1` if it fails to register.

```bash
dispatch() {
  gh workflow run -R "$repo" differently.yml --ref "$ref" \
    -f cloud=private-kubernetes -f rollout=true -f rollback=false
}
record_workload() {
  kubectl --context demo-gcp -n differently get deployment differently-server -o json |
    jq -S '{uid: .metadata.uid, generation: .metadata.generation, spec: .spec}'
}
dispatch
```

Open the returned run URL, or find it with `gh run list -R "$repo" --workflow
differently.yml`. Wait for the plan and deploy jobs to complete successfully.
In the run summary, check the Helm revision and both `gcp` and `azure`
sandbox results. Each must show `executed: true` and `terminated: true`.
Capture the server workload state, and register a fresh runner for the repeat.

```bash
record_workload > "$session/run-1-deployment.json"
start_runner dly-actions-2
gh api "repos/$repo/actions/runners" --jq '.runners[] | {name, status, busy}'
```

Wait for `dly-actions-2` to report `online`. Call `dispatch` again on the
same ref without changing its commit or inputs. Verify the second run
summary against the first. The chart version and ordered values digests
should match, the Helm revision should advance, and both pools should show
fresh sandbox IDs with successful execution and termination.

```bash
record_workload > "$session/run-2-deployment.json"
cmp "$session/run-1-deployment.json" "$session/run-2-deployment.json"
```

## Revoke access and tear down

Once both jobs finish, revoke the key before shutting down the control plane.
If the first rollout replaced the control-plane pod, restart the local
`svc/differently-server` port-forward before revoking the key. The temporary
runner namespace contains the Pods, service account and registration Secrets.

```bash
differently key revoke "$(cat "$session/smoke-key-id")"
gh secret delete DIFFERENTLY_SMOKE_KEY -R "$repo" -e "$environment"
kubectl --context demo-gcp -n differently delete rolebinding,role github-demo-helm
kubectl --context demo-gcp delete namespace differently-ci --timeout=60s
gh api "repos/$repo/actions/runners" --jq '.runners[] | {id, name, status}'
gh secret list -R "$repo" -e "$environment"
```

Completed single-job runners deregister automatically. If an aborted demo
left a runner registration, identify it by name and remove that entry with
`gh api -X DELETE "repos/$repo/actions/runners/RUNNER_ID"`. Confirm the smoke
secret and demo runners are absent. Then follow the [cloud teardown](README.md#teardown)
and verify the dedicated trial resources are gone. Keep the two workflow
links as evidence.
