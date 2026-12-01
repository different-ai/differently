# Project client verification on Azure and GCP

December 1, 2026. One Differently control plane ran on GCP with SQLite on a PVC, and placed the same small Python web application in two private OpenSandbox Kubernetes-container pools. The runtime reported Differently `0.1.0-client.958cdbe`, source `958cdbeac02439292da88dcaacb9d198e0a4acac`, and API `v1`. The control release reached Helm revision 2 with generated pool and template values. Kubernetes was k3s `v1.36.5+k3s1` on both workers, and OpenSandbox was pinned to `62a64f0b48cdd6b410f36e53c74dc7559c87719a`. Azure was connected through an authenticated private bridge. The trial had no public HTTP ingress. [Reproduce the runtime and Helm release](README.md#run-the-project-scoped-client)

## Application results

The final pass used one project-scoped key for project `prj_01m8sst38w4328m6cq2kyxfg8v` on installation `inst_01m8sskh8xws1jjgbe7b2eaehb`. The application received the API URL and the key. An independent operator credential managed routing, and the sandbox application had no control-plane credential. The `project-web` template mapped to the same pinned Python OCI image in each pool. Each request asked for one CPU, 512 MiB of memory, 1 GiB of disk, a 900-second lifetime, container isolation, controlled egress, exec, files, and port exposure.

| Test | GCP `us-central1` | Azure `eastus` |
| --- | --- | --- |
| Sandbox reported by Differently | `sbx_01m8sst5fjb1yp49v3v41z4crx` | `sbx_01m8sstjm4ttvwycntybdc0g8r` |
| Backend ID independently listed by OpenSandbox | `b2ddc703-af81-49b3-8deb-2b8d2884b55d` | `c385a3d0-5cb6-4189-aa35-79dad0881bd3` |
| Preview, create replay, running wait, file round trip, detached web process | Passed | Passed |
| Chrome rendered a 200 page with the matching pool, region and sandbox ID | Passed through the signed native route on `localhost:18183` | Passed through the signed native route on `localhost:18182` |
| HTTPS egress from the sandbox | Allowlisted fixture returned 200. Unlisted hostname failed to resolve and direct TCP to its known fixture IP timed out. The allowlisted endpoint still returned 200. | Same result |

Both fixtures returned 200 from control pods in each cluster before the sandbox probe. The client discovered the requested template, the `small`, `medium`, and `large` profiles, its effective quota, and both pools' reported capabilities. The three-CPU organization quota refused a four-CPU request with `quota_exceeded`. A microVM request returned `unsupported_capability` with a reason on both candidates. The same project key received HTTP 403 on the operator pool endpoint. A key from another project in the same organization received 404 when reading the GCP sandbox.

Before the final routing change, an unpinned preview chose Azure. The operator ran `differently admin pool use gcp`, which drained Azure for new requests. The next unpinned preview and sandbox selected GCP. The new sandbox was `sbx_01m8sstzyasyen7nmg5p4matvw`. Both existing sandboxes stayed running in their original pools and returned their original page markers through the same browser URLs after the switch.

Differently marked all six distinct sandboxes across both client passes terminated. OpenSandbox briefly reported a backend as `Stopping` after the control plane reported termination. A subsequent poll confirmed an empty authenticated backend listing for each of the six sandbox IDs. The final application's project keys were revoked, and both then returned 401.

**Cloud teardown verified December 1 at 2:05 PM PST.** The dedicated Azure group `dly-demo-app1201` and its resources were absent. GCP returned zero matching trial instances, disks, addresses, firewall rules, subnets and networks. The presenter forwards were stopped.

## Scope of the evidence

- The native routes in this trial ran through authenticated presenter-local forwards. The separate Cloudflare trial used two hostnames under one sandbox domain and a dedicated resolver credential. That trial verified cross-host grant denial, expiry, revocation and credential scope. The local gateway test covers reissuing on the same hostname after expiry. [Standalone gateway verification](../../gateway/README.md#verification-record)
- This trial verified live filesystem access and a detached process that outlived the exec call. The earlier cross-cloud rehearsal verified SQLite control-plane recovery and durable placement records across pod replacement. Persistent sandbox volumes, process recovery across a runtime restart, prepared artifacts across unlike adapters and microVM execution were outside the live project-client run. [SQLite and runtime rehearsal](VERIFICATION.md) · [Application capability contract](../../../docs/guides/project-client.md)

The live chart archive SHA-256 was `eb9d511906407d559a16765c83fc64abf1295adaa3f36603e2eb38d9802167e8`. The generated client values SHA-256 was `a7b827c190ba7fa28a2a2d1544f83f8e0f0f121031d1b0281a7497ff214f8214`. No credential values or bearer links appear in this record.

The pinned image and chart rebuilt locally. Strict Helm lint and render passed with the generated overlay. Chrome downloaded the same overlay through the local console, and its bytes matched the one used for the live CLI install. Focused API tests covered missing isolation, egress and browser capabilities and renewing an expired gateway grant. `make verify` passed, including 46 TypeScript and 47 Python SDK tests. All six Worker tests passed. Store conformance and server acceptance passed on temporary PostgreSQL 18.6.
