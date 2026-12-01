# Live demo verification

Verified December 1, 2026 on two freshly provisioned Ubuntu 24.04 amd64 VMs, each with k3s `v1.36.5+k3s1`. The running Differently server reported `0.1.0-demo.c872150` from commit `c872150230d1b139c31f5bb3d2cc66e87522f2e9`. The Differently chart was packaged from that commit as `differently-0.1.0-demo.c872150.tgz`. OpenSandbox charts came from the pinned `release-1.2.0` commit listed in the runbook. The sandbox application, runtime and gateway image digests are pinned in the values.

| Check | GCP | Azure |
|---|---|---|
| Worker | `e2-standard-2`, `us-central1-a` | `Standard_D2s_v6`, East US |
| Helm runtime | OpenSandbox 1.2.0 Kubernetes container mode | Same |
| Preview and create | Preview accepted one on `gcp`. The running record and authenticated OpenSandbox metadata agreed on placement. | Preview accepted one on `azure`. The running record and authenticated OpenSandbox metadata agreed on placement. |
| Browser | Chrome rendered **Differently sandbox · GCP · us-central1** at `localhost:18183` after HTTP 200. | Chrome rendered **Differently sandbox · Azure · eastus** at `localhost:18182` after HTTP 200. |
| Signed gateway | 900-second link. Altering the signature produced HTTP 401. | Same |
| HTTPS fixture control | Both fixture hostnames resolved to distinct Services and returned HTTP 200 with TLS verification. | Same |
| Inside the sandbox | Allowlisted HTTPS returned 200. Denied hostname failed DNS. The denied Service IP timed out over TCP. A second request to the allowed endpoint returned 200. | Same |
| Worker probe | `/dev/kvm` absent on the selected E2 worker. | `/dev/kvm` present. Standalone Firecracker 1.14.1 booted a guest kernel and emitted the guest userspace marker. |

- **Routing.** `differently admin pool use azure` drained GCP. A third request with no pool constraint ran in Azure, and both original sandboxes stayed running on their original pools. The backend lists confirmed the placement.
- **SQLite.** Recreating the GCP control-plane pod preserved the installation ID, authentication, all three running records, the GCP drain, and audit verification.
- **Cleanup.** All three sandboxes in the final run reached `terminated`, disappeared from both authenticated backend lists, and left zero BatchSandbox workloads and pods in both runtime namespaces. Both retired browser routes returned HTTP 404.
- **Inventory.** The Differently CLI matched the tagged Azure group and six resources inside it. The GCP instance and disk were labeled with the same installation ID. Direct provider commands supplied GCP infrastructure details. GCP Cloud Asset Inventory coverage was unavailable.
- **Scheduling adjustment.** The first placement-switch attempt found that two sandbox CPU requests of one core, plus cluster overhead, could not fit on the two-core Azure worker. A demo-scoped Kubernetes admission policy changed the CPU request to 250m and preserved the one-core limit. A complete second pass verified both browser links, both egress tests and the placement switch with that policy in effect.
- **Fast Sandbox scope.** The Azure standalone guest boot verifies worker capability. This run exercised the Kubernetes container Helm profile on both clouds. The complete OpenSandbox Fast Sandbox Helm preset, its template lifecycle, and equivalent browser and egress behavior are unverified.

**Cloud teardown verified December 01 at 12:51 PM PST.** The dedicated Azure group and all six of its resources were absent. GCP returned zero matching trial instances, disks, firewall rules, subnets, networks and addresses. The tested browser URLs were retired.

[Presenter and rebuild instructions](README.md)
