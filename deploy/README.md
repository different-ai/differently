# Differently deployment handoff

## Install and operate

Use Helm for the control plane and runtime releases. Keep reviewed values and ordered overrides in version control. Store credentials in Kubernetes Secrets or the Differently secret store and put only references in the deployment files. Use `differently summary` to inspect the installation and `differently cloud inventory` to discover tagged cloud resources. [Kubernetes installation](../docs/deploy/kubernetes.md) · [Azure and GCP demo](demo/cross-cloud/README.md)

| Capability | Adoption path | Evidence |
| --- | --- | --- |
| Azure and GCP demo | Install the pinned releases, one SQLite control plane, and two private OpenSandbox pools. | Browser access through signed, presenter-local forwards, per-cloud egress allow and deny, placement switch, SQLite restart, and teardown passed. [Verification](demo/cross-cloud/VERIFICATION.md) |
| Hosted sandbox gateway | Deploy the standalone Cloudflare Worker for access through a shared wildcard domain. | A separate live Azure and GCP trial verified browser access, route authorization, streaming and WebSockets. [Gateway runbook](gateway/README.md) |
| External pools | Run `differently setup connect freestyle` or `differently setup connect daytona` from a compatible build. Use the unattended credential options for automation. | Guided onboarding and recovery fixes landed. The full live Freestyle credential-to-sandbox flow and Daytona valid-key end-to-end onboarding remain open. [Provider onboarding guide](../docs/guides/keys-and-providers.md) |
| CLI distribution | Install the tagged release through the Differently Homebrew tap. | Both binaries and the formula test passed on Apple Silicon for `v0.1.0-rc.1`. [Tap](https://github.com/different-ai/homebrew-tap) |
| GitHub Actions | Validate reviewed inputs on pull requests. Dispatch a rollout from a protected Environment with a runner that can reach Kubernetes and Differently. | GitHub-hosted acceptance applied and reapplied Helm on disposable Kubernetes, then created, executed in, and terminated a real OpenSandbox sandbox after each rollout. [Acceptance run](https://github.com/different-ai/differently/actions/runs/46741792384) |

## Run GitHub Actions against the cross-cloud demo

The two clouds host sandbox pools. The only Helm deployment target for this demo is its GCP k3s control plane. Use the `private-kubernetes` workflow option, with `DIFFERENTLY_SMOKE_POOLS=gcp azure`. For managed Kubernetes, the separate AKS and GKE OIDC paths still need live acceptance. [Workflow adoption guide](github-actions/README.md)

1. Recreate the [demo](demo/cross-cloud/README.md#bring-up) in an approved cloud window. Start with both pools healthy and accepting work. The previous live environments were torn down.
2. In the private deployment repository, pin the chart archive from the demo build and its SHA-256. Use `control.yaml` as the base and the **new session’s** `bridge-values.yaml` as the override. The bridge points to the current GCP node and must match its EndpointSlice. Keep the runtime releases, PVC, Secrets, bridge and preloaded image in place throughout both runs.
3. Use the `differently-private-kubernetes` Environment and a private Linux runner with a namespace-scoped kubeconfig. Set the smoke URL and project there and use a short-lived project key. Check that the runner can reach both APIs before dispatch.
4. Dispatch once with rollout enabled. Record the GitHub run URL, chart and values digests, Helm revision and per-pool cleanup. Dispatch again on the same reviewed ref and inputs. Confirm the second run preserves the workload configuration and verifies both pools again.
5. Remove the temporary runner and smoke credentials, then run the [cloud teardown](demo/cross-cloud/README.md#teardown).

On December 1, 2026, two private GitHub Actions dispatches used the same reviewed commit, pinned demo chart, base values and bridge override. They advanced Helm from revision 1 to 2 to 3. Each run created, executed in, and confirmed termination of a distinct sandbox in each cloud. The server Deployment UID, generation and pod template stayed stable between the two runs. Cleanup revoked the smoke key and removed the temporary runners and their namespace access. Operators with access to the private deployment repository can open the run receipts. [First dispatch](https://github.com/different-ai/differently-demo-actions/actions/runs/46750828907) · [Repeat dispatch](https://github.com/different-ai/differently-demo-actions/actions/runs/46751399590)

The optional GitHub App is a design proposal for creating adoption PRs. [App proposal](github-actions/github-app.md)
