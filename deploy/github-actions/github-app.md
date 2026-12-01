# Optional Differently GitHub App proposal

1. An administrator installs the App on selected repositories. A repository
   maintainer chooses a repository and a base branch, provides secret-free
   values from local setup, and selects a runner/cloud recipe and release.
2. The App previews the proposed files and opens one draft PR containing
   those values, the workflow and helper files. The PR lists the GitHub
   Environment, OIDC trust and credential references the team configures.
   Edit or regenerate the same PR until it is ready to merge.
3. GitHub Actions publishes its native plan and deployment conclusions,
   with the redacted result in the Actions job summary. The repository owner
   controls plan triggers, required reviews, the deploy dispatch and
   Environment approvals. The runner uses the owner's cloud identity.

| Repository permission | Reason |
| --- | --- |
| Metadata read | GitHub’s required repository metadata permission |
| Contents write | Read base and commit generated files to an App branch |
| Workflows write | Write the generated file under `.github/workflows/` |
| Pull requests write | Open or update the onboarding PR |

Use a small hosted web service with an installation callback, GitHub
authorization for the maintainer, and a PR-generation endpoint. Verify the
maintainer can write to the selected repository and mint a short-lived
installation token scoped to that repository. Store the App private key in
the host’s secret manager. Keep the installation/repository and onboarding
PR IDs for updates. Retain neither credentials nor a separate copy of values
after PR generation. A self-hosted instance can use the same service with a
team-owned registration.

The first version can ship selection, PR preview/update, version pinning
and links into native Actions checks. It needs no Actions, Checks or
Deployments write permission. A later opt-in feature could mirror approved
run outcomes on a PR with Actions read and a signed workflow-run webhook.
Cloud provisioning, secret management and workflow dispatch can stay with
the repository owner. App registration and publication are separate decisions
after reviewing this proposal.
