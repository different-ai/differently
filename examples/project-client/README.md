# Project-scoped application sample

The client calls Differently through the Python SDK. Its only connection inputs are `DIFFERENTLY_URL` and `DIFFERENTLY_API_KEY`. Supply a project-scoped key with `sandboxes:read`, `sandboxes:write`, `sandboxes:exec`, and `usage:read`. The sample verifies the actual pool, region, browser route, idempotent replay, files, detached execution and termination.

[Versioned client contract and operator setup](../../docs/guides/project-client.md)

Use `--pool` twice for the two-cloud demo. Open the dashboard and both sandbox gateway forwards using the [cross-cloud bring-up](../../deploy/demo/cross-cloud/README.md). Install [client-template.yaml](../../deploy/demo/cross-cloud/client-template.yaml) as a Helm override when using the standard demo values. If using generated Helm values, the portable `project-web` template is already included. Both methods assume the demo's runtime releases, PVC, bridge and Secrets.

Use the following options inside the controlled egress demo to test the HTTPS policy from each sandbox.

```bash
python3 examples/project-client/run.py --pool gcp --pool azure \
  --require isolation.container --require network.egress-control --mode native \
  --egress-probe deploy/demo/cross-cloud/egress-probe.py --fixture-ca "$session/fixture.crt" \
  --denied-ip "gcp=$(kubectl --context demo-gcp -n demo-egress get svc denied -o jsonpath='{.spec.clusterIP}')" \
  --denied-ip "azure=$(kubectl --context demo-azure -n demo-egress get svc denied -o jsonpath='{.spec.clusterIP}')" \
  --chrome "$CHROME_EXECUTABLE" --next-pool azure
```

Confirm the fixtures both return HTTPS 200 from a control pod before running the sample. Press Enter only after the operator changes routing. The optional browser check prints the route origin and result. Full bearer URLs stay out of the report. Use `--mode gateway` for an installation with a configured standalone gateway; the browser must be able to reach its wildcard domain.

## Requirements and workspace open

The requirements sample uses the same two connection inputs and a project-scoped key. A plain launch uses operator defaults and cleans up the sandbox after checking the recorded runtime.

```bash
python3 examples/project-client/requirements.py launch
python3 examples/project-client/requirements.py launch --template portable-python \
  --require workspace.restore --prefer lifecycle.pause-resume
python3 examples/project-client/requirements.py launch --pool gcp \
  --require isolation.microvm --expect-refusal unsupported_capability
python3 examples/project-client/requirements.py --request-id edit-session-1 open WORKSPACE_ID \
  --expect-action reused --check-file /tmp/workspace/README.md
```

Give the workspace a seed and checkpoint before running the recovery exercise. Use a fresh request ID for each intentional open, and retain it across retries of that open. The script leaves the workspace writer intact. After the operator stops the sandbox, expect `resumed` or `restarted` according to the pool's native lifecycle. After the operator confirms source loss and limits new work to the compatible destination, expect `restored` and check the file hash. The [workspace guide](../../docs/guides/workspaces.md#open-or-recover-a-workspace) explains which state survives.
