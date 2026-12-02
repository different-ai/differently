# Differently deployment handoff

## Install and operate

Use Helm for the control plane and runtime releases. Keep reviewed values and ordered overrides in version control. Store credentials in Kubernetes Secrets or the Differently secret store and put only references in the deployment files. Keep pools, templates and tenants in `differently.yaml`; [which file owns what](../docs/guides/setup-file.md#which-file-owns-what). Use `differently summary` to inspect the installation and `differently cloud inventory` to discover tagged cloud resources. [Kubernetes installation](../docs/deploy/kubernetes.md) · [Azure and GCP demo](demo/cross-cloud/README.md)

| Capability | Adoption path | Evidence |
| --- | --- | --- |
| Project client on Azure and GCP | Generate Helm values in the CLI or local console. Configure a portable template and give the application its API URL and project key. [Integration guide](../docs/guides/project-client.md) | One control plane launched the same web workload in each cloud. Placement, browser access, egress, routing changes and cleanup passed. [Project client verification](demo/cross-cloud/PROJECT-CLIENT-VERIFICATION.md) |
| Azure and GCP demo | Install the pinned releases, one SQLite control plane, and two private OpenSandbox pools. | Browser access through signed, presenter-local forwards, per-cloud egress allow and deny, placement switch, SQLite restart, and teardown passed. [Verification](demo/cross-cloud/VERIFICATION.md) |
| Hosted sandbox gateway | Deploy the standalone Cloudflare Worker for access through a shared wildcard domain. | A separate live Azure and GCP trial verified browser access, route authorization, streaming and WebSockets. [Gateway runbook](gateway/README.md) |
| External pools | Run `differently setup connect freestyle` or `differently setup connect daytona` from a compatible build. Use the unattended credential options for automation. | Guided onboarding and recovery fixes landed. The full live Freestyle credential-to-sandbox flow and Daytona valid-key end-to-end onboarding remain open. [Provider onboarding guide](../docs/guides/keys-and-providers.md) |
| CLI distribution | Install the tagged release through the Differently Homebrew tap. | Both binaries and the formula test passed on Apple Silicon for `v0.1.0-rc.1`. [Tap](https://github.com/different-ai/homebrew-tap) |
| GitHub Actions | Validate reviewed inputs on pull requests. Dispatch a rollout from a protected Environment with a runner that can reach Kubernetes and Differently. The rollout applies the setup file (`differently.yaml`) after Helm. | GitHub-hosted acceptance applied and reapplied Helm on disposable Kubernetes, then created, executed in, and terminated a real OpenSandbox sandbox after each rollout. [Acceptance run](https://github.com/different-ai/differently/actions/runs/46741792384) |

## Run GitHub Actions against the cross-cloud demo

The two clouds host sandbox pools. The only Helm deployment target for this demo is its GCP k3s control plane. Use the `private-kubernetes` workflow option, with `DIFFERENTLY_SMOKE_POOLS=gcp azure`. For managed Kubernetes, the separate AKS and GKE OIDC paths still need live acceptance. [Workflow adoption guide](github-actions/README.md)

Follow the [private runner setup, two dispatches, and cleanup](demo/cross-cloud/actions.md) to reproduce the live run.

| Successful live dispatch | Helm revision | Sandbox checks |
| --- | ---: | --- |
| [First dispatch](https://github.com/different-ai/differently-demo-actions/actions/runs/46750828907) | 2 | GCP and Azure each executed a command and reached `terminated`. |
| [Repeat dispatch](https://github.com/different-ai/differently-demo-actions/actions/runs/46751399590) | 3 | Both pools passed again. The server Deployment UID, generation, and spec stayed the same. |

The links require access to the private demo repository. Both runs on December 1, 2026 used the same commit, chart archive, and ordered Helm values.

The optional GitHub App is a design proposal for creating adoption PRs. [App proposal](github-actions/github-app.md)
