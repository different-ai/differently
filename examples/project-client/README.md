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
