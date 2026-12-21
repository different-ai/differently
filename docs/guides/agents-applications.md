# Deploy applications with a coding agent

For an agent whose person asked to deploy a whole application, not only
sandboxes. An application arrives as a Helm chart, and Differently deploys it
into the person's own AWS, Google Cloud or Azure account, on a Kubernetes
cluster or on the cloud's container service, with the database, cache and
buckets it needs. Such an application is a **stack**.

If the person needs only sandboxes, none of this applies: go back to
[Use Differently with a coding agent](agents.md). Its
[rules](agents.md#rules) hold here too: ask before anything that costs money
or changes a cloud, keep credentials as references, and read a command's
`--help` first. Install the CLI with
[Task A](agents.md#task-a-install-differently-and-run-a-first-sandbox).

This page is served as plain text at
<https://different-ai.github.io/differently/agents-applications.txt>.

## Choose the task

Rows combine: a stack can have a DNS entry, and either automatic updates or
GitHub Actions.

| The person wants to | Option | Task |
|---|---|---|
| Deploy an application from its Helm chart into their cloud account | A stack, on the target's cluster or, with no cluster, on ECS on Fargate, Cloud Run or Container Apps | [E](#task-e-deploy-an-application-from-its-chart) |
| Have new releases of that application install themselves | Automatic updates from the chart's signed update feed, inside a window | [F](#task-f-keep-a-stack-up-to-date-automatically) |
| Reach the application at their own domain | A DNS entry that names the stack | [G](#task-g-point-a-domain-at-a-stack) |
| Review each change on a pull request and deploy it on merge | The GitHub Actions workflow `differently setup ci github` writes | [H](#task-h-deploy-stacks-from-github-actions) |
| Take a trial or a test install down: a stack, then the target's cluster and network | `differently remove`, then `differently cloud destroy`, each one reviewed step | [I](#task-i-take-a-stack-or-a-target-down) |

- **A cluster or not, for a stack?** A stack runs on a cluster when the
  target has one, when the installation runs OpenSandbox there
  (`runtime.opensandbox`), when it has `egress` rules, or when its chart
  holds objects only Kubernetes runs, such as a StatefulSet
  (`differently chart check` says). Otherwise it can run on the cloud's
  container service, with no cluster to operate. When the person does not
  want a cluster, write `runsOn: ecs`, `cloud-run` or `container-apps` in
  the stack: a stack whose chart cannot run there is then refused with the
  reason, instead of getting a cluster planned for it.
- **Updates or GitHub Actions, for a stack?** Automatic updates install the
  chart author's new releases inside a window, with no pull request. GitHub
  Actions changes the stack only when a change to the setup file merges. A
  stack has one or the other, never both.

## What each option needs from the person

| Option | Accounts and tools | Credentials, as references |
|---|---|---|
| A stack (E) | The cloud's CLI signed in (`aws`, `gcloud` or `az`), `helm`, `tofu` or `terraform` 1.11.1 or later, and `kubectl` for a cluster. Rights to create what `differently diff` lists ([what each command needs](permissions.md)). | A private registry's sign-in, a database you already run, and the chart's `secrets:`, each as `env:NAME` or `file:/path`. |
| Automatic updates (F) | A chart whose author publishes a signed update feed. With no cluster, a schedule of the person's own that runs `differently update --due` with the same access as `apply`. | Nothing new: the keys that sign the feed come with the chart, or from `updates.keys`. |
| A DNS entry (G) | A zone at Cloudflare, Vercel, Route 53, Cloud DNS or Azure DNS | Cloudflare: `CLOUDFLARE_API_TOKEN`. Vercel: `VERCEL_TOKEN`. Route 53, Cloud DNS and Azure DNS: the `aws`, `gcloud` or `az` sign-in. |
| GitHub Actions (H) | The setup file in a GitHub repository, `gh` signed in, and rights to create identities in each target's cloud | No cloud key: each job signs in with GitHub's OIDC token. A repository secret of the same name for each `env:` reference, set with `gh secret set NAME`. |

## What costs money

These only read, or write only on this machine: `differently tools`,
`discover`, `init`, `open`, `chart check`, `diff`, `diff --offline`,
`cloud diff`, `cloud estimate`, `render`, `status`, `wait`,
`update --check`, `cloud dns diff`, `remove` and `cloud destroy` without
`--review`, and `cloud bootstrap`, which creates nothing until someone
approves the link it writes. Ask first for each of these:

| Command | What it does |
|---|---|
| `differently cloud apply --yes` | Creates or changes each target's network, NAT gateway, state bucket and, when one is needed, a cluster with its nodes. Billable. Show `differently cloud diff` first, and `differently cloud estimate`, which prices what each target gets: a cluster's nodes, or without one the NAT gateway on AWS and each stack's services and load balancer. |
| `differently apply` | Deploys each stack: load balancers, running services, managed databases, caches and buckets, and on a container service the health job. Billable. Taking a stack out of the file removes nothing: `differently remove` does. It also writes the stack's secrets into the cloud's secret store, and changes the server's pools, policy and templates when the file names them. Show `differently diff` first. |
| `differently remove STACK --review VALUE` | Deletes a stack: its deployment, its Secrets and the generated keys in them, its managed databases, caches and buckets after a snapshot of each the recipe can take, and the needs it runs as containers. What a database gets after its snapshot, and everything in a need with no snapshot, is lost. Show the plan `differently remove STACK` prints first, with what it says is lost. |
| `differently cloud destroy TARGET --review VALUE` | Destroys a target's cluster with everything on it, its network, what the stacks shared, what `remove` kept on ECS, and the state bucket. It cannot be undone. Show the plan `differently cloud destroy TARGET` prints first. |
| `differently update` | Moves a stack to a newer version: a database snapshot, the migration, then the new version. |
| `differently cloud dns apply NAME --review VALUE` | Writes public DNS records in the person's zone. |
| `differently setup ci github --create` | Creates identities in each target's cloud (IAM roles, a workload identity pool and service accounts, managed identities). Not billed, but it changes who may sign in to the account. |

`differently setup ci github` without `--create` changes no cloud: it
writes files into the repository. Show what it wrote, and commit or push
only when the person says so. A workflow's runs count against the
repository's GitHub Actions minutes.

## Wait and read JSON instead of loops and words

Do not poll in a loop with `sleep`, and do not read the words a command
prints for a person. Run one command that blocks, and read its JSON.

`differently wait` blocks until a condition holds, then exits 0:

```bash
differently wait cluster prod             # the target's cluster answers kubectl
differently wait healthy notes            # every service of the stack is ready
differently wait version notes 1.5.0      # the stack runs that version
differently wait address notes.acme.com   # HTTPS answers with a valid certificate
differently wait update notes --since 10m # the updater ran since then, and did not fail
```

It exits 1 when the condition cannot hold without a person, such as an
update that failed, and 2 when `--timeout` passed first: waiting again may
still see it hold. `apply`, `update`, `cloud apply`, `cloud ingress`,
`cloud opensandbox` and `setup install prepare` exit 3 when they stopped before changing anything
because they need a yes: `--yes`, or `--accept-downtime` for a change that
needs downtime. Exit 0 always means it was done. Each condition has a default timeout of 15 to 30
minutes. It prints a line on standard error when the reading changes, and
the reason it stopped as its last line there. `differently wait --help`
lists each condition's states. A session that may not poll
can still run it, because it is one command.

With `-o json`, `wait`, `status`, `diff`, `apply`, `chart check`,
`doctor`, `cloud diff`, `cloud apply` and `cloud estimate` print one JSON
document on standard output, with the words on standard error. Beside its
own fields each answer has:

| Field | What it holds |
|---|---|
| `ok` | true exactly when `exit` is 0 |
| `exit` | the status the command exits with |
| `reasons` | `{code, text, subject}`: a code that stays the same between releases, the words, and the stack, target, item or tool it is about |
| `next` | the commands to run next, ready to paste |

`status` and `cloud estimate` print an array, so each element has `ok`,
`reasons` and `next`, and the exit status is the whole command's. In
`status`, each newer version that waits for a person is a reason with the
code `update -o json` gives it, such as `downtime-not-accepted`, and the
commands that take it are in `next`; the stack stays `ok` while the version
it runs is healthy. `doctor` lists the setup file's sign-ins in `signIns`,
and each one that fails is a `sign-in-failed` reason, with the commands
that fix it in `next` when the caller runs them, not a cluster admin.
When no server answers on this machine, `next` holds
`differently-server --dev`. That command keeps running, so start it in the
background. It opens no window.
`differently version -o json` gives the CLI's version and commit. A
command in `next` that costs money, such as `differently cloud apply --yes`,
still needs the person's yes first. In a checkout of the repository,
`scripts/e2e/gcp-stack.sh PROJECT REGION` runs Task E on Google Cloud the
same way and asks before each billable step (`aws-stack.sh` and
`azure-stack.sh` too).

To check or change one stack, name it: `differently diff --stack NAME`
and `differently apply --stack NAME` read that stack's chart and plan that
stack's managed needs only, and leave the server's pools and policy alone.
Without `--stack`, each run pulls every stack's chart again and plans every
stack's managed needs with `tofu`, which takes minutes once there are
several.

## Task E: deploy an application from its chart

Ask first: the chart (an `oci://` address and a version, or a folder), and
whether its registry needs a sign-in; the cloud (AWS, Google Cloud or
Azure), the account or project and the region; whether a Kubernetes cluster
runs there already, or whether they want none; the address people will
reach the application at, and the DNS provider of its zone (Task G), or, to
try it on a cluster with no domain yet, a trial address; the
profile (`evaluation` to try it, `small`, or `production`); and for each
database or cache whether the cloud should run it or one they run already
should be used.

What the profile means for needs: with `small` and `production`, each
database, cache and bucket the chart needs is the cloud's own managed
service. With `evaluation`, a cluster runs MySQL or Redis in a container
beside the application, and a container service gets the managed service at
its smallest size. A need written `existing: env:NAME` uses one the person
runs, and creates nothing.

Say plainly before you start: on a cluster, a stack has run on Google Cloud
(GKE, on 2026-12-04 and 2026-12-09) and on local kind clusters, and nothing has run on AWS
or Azure. ECS on Fargate, Cloud Run and Container Apps are tested against
fakes of each cloud's tools and have not deployed a stack in a real cloud
account. `differently cloud apply --yes` and `differently apply` create
billable resources.

1. Check the tools and the sign-in:

   ```bash
   differently tools
   differently discover
   ```

   Check: `tools` prints `[ok  ]` for `helm` and for `tofu` or `terraform`.
   `discover` names the signed-in account and, for a stack with no cluster,
   says the cloud's container service can be used. For a missing tool,
   `differently tools install helm` shows the official install command;
   run it with `--yes` only after the person agrees. For a cloud CLI that
   is not signed in, ask the person to sign in themselves, for example with
   `aws sso login`, `gcloud auth login` or `az login`.

2. Check the chart. For an `oci://` chart, fetch it first:

   ```bash
   helm pull oci://registry.example.com/charts/notes --version 1.4.2 --untar --untardir charts
   differently chart check charts/notes
   ```

   Check: it exits 0, and under "Where it can run" the platform the person
   wants says `can run`. When an item is not met, the chart's author must
   change the chart ([the chart contract](../stacks/chart-contract.md)):
   report what `chart check` says, and do not edit the chart.

3. Write the setup file in a folder of its own, to keep in version control.
   With no cluster, it holds only the target and the stack:

   ```yaml
   version: 2
   installation: acme
   targets:
     prod:
       cloud: aws                 # aws, gcp or azure
       account: "123456789012"    # the AWS account, Google Cloud project or Azure subscription
       location: us-east-1
       # resourceGroup: acme-prod # required on Azure
   stacks:
     notes:
       release: oci://registry.example.com/charts/notes
       version: 1.4.2             # or a range such as ^1.4.0 (Task F)
       target: prod
       runsOn: ecs                # ecs on aws, cloud-run on gcp, container-apps on azure
       profile: small             # evaluation, small or production
       inputs:
         address: notes.acme.com  # or trial, on a cluster: see below
       # needs:
       #   database: {existing: env:NOTES_DATABASE_URL}
       # secrets:
       #   SMTP_PASSWORD: env:NOTES_SMTP_PASSWORD
   ```

   A chart in a private registry also needs the stack's `registry`, with
   its sign-in as references
   ([a private registry](../stacks/deploy.md#a-private-registry)).

   With no domain yet, a stack on a cluster may say `address: trial`: `diff`
   names it `<stack>.<ingress address>.sslip.io` from the cluster's ingress
   controller, every address and its certificate included, with no DNS
   ([a trial address](../stacks/deploy.md#a-trial-address-with-no-dns)).
   Tell the person it is for a trial only: sslip.io is a public DNS service
   run by a third party. ECS, Cloud Run and Container Apps refuse it.

   For a cluster Differently creates, start with
   `differently init DIR --no-discover --target prod=aws:123456789012:us-east-1`
   and add the `stacks` entry. Its file has `cluster` and
   `runtime.opensandbox`, which give the target a cluster, so leave both
   out for a stack with no cluster, and write `runsOn: cluster` for a stack
   that must run on the cluster. For a cluster that runs already, give the
   stack `context: KUBECTL_CONTEXT` instead of `target`. Left out, `runsOn`
   is chosen by rules and `diff` prints which one; GitHub Actions diffs pull
   requests only for stacks whose `runsOn` names a container service
   (Task H).

   Check: `differently open DIR` reports no problem.

4. Give the target what it needs (skip this for a stack with `context`):

   ```bash
   differently cloud diff
   ```

   Show the plan: a network, a NAT gateway and a state bucket, and a
   cluster only when something needs one. `differently cloud estimate`
   prices what the target gets at public reference rates and says whether
   it gets a cluster: a cluster's nodes, or without one the NAT gateway on
   AWS and the stack's services and load balancer. It leaves out the
   stack's managed needs, which the local console's **Costs** tab on a
   project prices. After a yes:

   ```bash
   differently cloud apply --yes
   ```

   Check: it ends without an error, and a second `differently cloud diff`
   says `Nothing to do.` for the target. When the target gets a cluster,
   `differently wait cluster prod` exits 0 once kubectl reaches it.

5. Deploy the stack:

   ```bash
   differently diff --stack notes
   ```

   Name the stack with `--stack` whenever the file has more than one: only
   that stack is read, and `apply --stack` changes only what was shown.
   Report the `runs on:` line and its rule, each need and how it is met,
   each `downtime:` line, and on a container service the health job and the
   rights its identity gets. After a yes:

   ```bash
   differently apply --stack notes
   ```

   Without a terminal, `apply` refuses a change that needs downtime unless
   it has `--accept-downtime`, and exits 3 having changed nothing: add the
   flag only when the person accepts that downtime. On ECS on Fargate, `apply` waits up to 40 minutes for ACM to
   issue the certificate, until its validation record exists: run it in the
   background or in a second terminal, and while it waits write the records
   (Task G, or by hand from the lines `apply` prints). Each record it waits
   for is printed before the wait.

   Check: `apply` ends with `Next for stack NAME:`, the stack's addresses
   with the first that answers marked `← open this`, and the chart's
   first-run steps ([after apply](../stacks/deploy.md#after-apply)). Give
   the person the URL and each step. A step that reads a Secret key, such
   as a first administrator's code, comes with the command that reads it:
   give the person that command to run themselves, and do not run it and
   paste the value into the conversation. `apply -o json` has the same by
   stack in `open`. Then these exit 0:

   ```bash
   differently wait healthy notes
   differently status
   ```

   `wait healthy` reads the services where they run, as `update` does after
   an update. `differently status -o json` has the addresses and steps in
   each stack's `open` field, with each address's `state` and `first`, and
   a `problem` when what is deployed differs from the setup file. `self-signed` means the cluster's
   issuer signs its own certificates: the address is the one to open, and
   the person's browser warns first. `untrusted` means the certificate may
   still be on its way: the address's `text` has the `kubectl … get
   certificate -o wide` command that shows why. `not-ready` means it
   answered 5xx; `no-answer` means nothing answered. On a container
   service, `status` reads what the health job writes every 15 minutes, so
   the first reading comes after its first run.

6. Point the address at it: the records `apply` prints, or a DNS entry
   ([Task G](#task-g-point-a-domain-at-a-stack)). On Container Apps, run
   `differently apply` again once the records exist, to add the host with
   its certificate. A trial address needs none of this.

   Check: `differently wait address notes.acme.com` exits 0 once the
   address answers over HTTPS with a valid certificate.

The same steps are in the local console: open a project, then
**Configuration**. After `apply`, show the person what runs with
`differently console show deployments PROJECT`. Details: [deploy with no
cluster](../stacks/without-a-cluster.md), [deploy an application from its
chart](../stacks/deploy.md), [where a stack runs](../stacks/platforms.md),
and [render](../stacks/render.md) for a folder of what `apply` would do.

## Task F: keep a stack up to date automatically

Ask first: which versions to accept (a range: the console writes `^` of the
installed version), when updates may start (days, start time, hours and
time zone), and, for a stack with no cluster, what will run the updater on a
schedule.

`updates.auto` needs a version range and a chart whose author publishes a
signed update feed. A stack that has `ci` cannot have it (Task H).

1. Edit the stack's entry:

   ```yaml
   stacks:
     notes:
       version: "^1.4.0"
       updates:
         auto: true
         window: {days: [sat, sun], start: "02:00", hours: 3, timeZone: Europe/Paris}
         # runner: external   # required for a stack with no cluster
   ```

   On a cluster, the updater runs there by default (`runner: cluster`). With
   no cluster, add `runner: external`: Differently runs no updater in the
   account, so a schedule of the person's own runs `differently update --due`
   with the same setup file and the same cloud access as `apply`
   ([on a machine of yours](../stacks/updates.md#on-a-machine-of-yours)).
   `differently setup ci github` does not write that schedule. The job
   needs the CLI, `helm`, `tofu` or `terraform`, the setup file, a sign-in
   to the target's cloud with the rights `apply` uses, and every `env:`
   value the stack references. `--due` does nothing outside the window, so
   running it every 15 minutes is fine. Building that job is the person's
   choice; help them write it for the scheduler they already run.

2. Review and apply:

   ```bash
   differently diff
   differently apply
   ```

   `diff` shows the stack's `deploys:` line and, on a cluster, the updater
   it installs (a CronJob, its service account and a Role in the stack's
   namespace), or the reason `auto` is refused. Apply after a yes.

3. Check:

   ```bash
   differently update --check -o json
   ```

   It says what the updater would do now, what the last update did and why
   it skips each newer version. Under `waiting` is each newer version that
   waits for a person: its `reason`, `why`, the steps in `do` and the
   `command` that takes it. `differently status -o json` reads the same from
   the stack's update record. To wait for the updater's next run inside the
   window instead of checking again and again, run
   `differently wait update notes --since 1m`. It exits 1 when that update
   failed or was rolled back, and `differently wait version notes 1.5.0`
   waits for one version.

What waits for a person: a version whose `stack.yaml` changed the settings
the stack's entry gives (`reason: settings`, with the setup file's change
in `edit`), a version that asks for something new (a need, an input or a
Secret key), a version that needs downtime, and a version that failed.
`differently update STACK` takes such a version once the file gives what it
asks for, `--accept-downtime` takes the downtime, and `--retry` tries a
failed version again. Downtime is the person's yes: `--accept-downtime
--in-window` records it for the updater to take inside the window, and
changes nothing now. A range without `auto` is also useful: a person runs
`differently update` when they want the newest version it allows.

A chart's author signs the feed with `differently feed keygen`, `add`,
`sign`, `verify` and `yank`
([what the chart's author ships](../stacks/updates.md#what-the-charts-author-ships)).
Details: [automatic updates](../stacks/updates.md).

## Task G: point a domain at a stack

Ask first: the zone and its DNS provider, and the hosts to point (the
stack's `inputs.address`, or `host` for one). Writing DNS records is
public: show the review and confirm before `apply`.

1. The person sets the provider's credentials in their own shell:

   | `provider` | In the entry | Credentials |
   |---|---|---|
   | `cloudflare` | `zoneId` | `CLOUDFLARE_API_TOKEN`, with Zone Read and DNS Read for diff, and DNS Edit for apply, on this zone only |
   | `vercel` | `teamId` | `VERCEL_TOKEN`, scoped to the team |
   | `route53` | `zoneId`, optional `profile` | The AWS CLI's sign-in: `route53:GetHostedZone` and `route53:ListResourceRecordSets`, and `route53:ChangeResourceRecordSets` for apply |
   | `google` | `project`, `managedZone` | The `gcloud` sign-in, which can read the managed zone and, for apply, change its record sets |
   | `azure` | `subscription`, `resourceGroup` | The `az` sign-in, which can list and write the zone's record sets |

2. Add the entry to the setup file. Cloudflare shows the zone ID on the
   zone's Overview page; Route 53 shows the hosted zone ID in its list of
   hosted zones.

   ```yaml
   dns:
     acme:
       provider: cloudflare
       zoneId: 023e105f4ecef8ad9ca31a8372d0c353
       zone: acme.com
       stack: notes
   ```

3. Read the records and the review value, then write them after a yes:

   ```bash
   differently cloud dns diff acme
   differently cloud dns apply acme --review VALUE
   ```

   Report each record: its owner, type, current and new value, and why it is
   needed. `diff` lists a record it cannot write yet, such as one for a load
   balancer `apply` has not made, under `not written`, with the reason.

   Check: `differently cloud dns diff acme` says `Every record matches`.
   Then `dig +short notes.acme.com` and `curl https://notes.acme.com/`
   once the certificate is issued.

The commands never delete a record. A record that exists with another
value changes only when the entry's `replace` lists that value: `diff`
prints the list to paste, and each value in it must be read first, since a
value nobody expected is a record someone else made. `differently status`
and the local console say whether each entry's records still match. The
GitHub Actions diff job reads only Route 53, Cloud DNS and Azure DNS zones
in the target's own account, project or resource group, never Cloudflare or
Vercel: never put a DNS token in a repository secret. No test has written to
a public zone yet. Details: [point a domain at an
application](dns.md).

## Task H: deploy stacks from GitHub Actions

Use it when the setup file is in a GitHub repository and the team wants
each pull request to show what would change and each merge to apply it.
Do not use it for a stack that should take new releases by itself (Task F),
for a setup file outside GitHub, or for a stack that runs on a kubectl
`context`, which a GitHub job does not have. GitHub Actions is the only CI
system.

Ask first: the repository (`OWNER/NAME`, read from git's `origin` by
default), the branch whose merges deploy (`main` by default), which stacks,
and who creates the cloud identities: the person, from the commands
printed, or this command with `--create` as the person is signed in.

What the person must provide:

- The setup file inside the repository, with every credential reference in
  a deployed stack written as `env:NAME`. `file:` and `secret:` references
  are refused, because a job has neither.
- In each target's cloud, rights to create two identities: an IAM OIDC
  provider and two roles on AWS, a workload identity pool, a provider and
  two service accounts on Google Cloud, or two user-assigned managed
  identities with federated credentials in the target's resource group on
  Azure. Then rights to grant each one what its job does.
- One repository secret for each `env:` reference, set with
  `gh secret set NAME --repo OWNER/NAME`, which asks for the value. On
  Google Cloud and Azure, repository variables too, printed as
  `gh variable set` commands.
- A ruleset or branch protection on the branch that requires a review:
  anyone who can push to it deploys.
- For a diff on each pull request, each stack's `runsOn` naming a container
  service (`ecs`, `cloud-run` or `container-apps`). A target with a stack
  that may run on its cluster, which includes one with `runsOn` left out,
  gets an apply job and no diff job.

Before the workflow's first apply, do Task E once from a terminal: the
workflow applies stacks, never targets, so `differently cloud apply --yes`
must have given each target its network and state bucket. Its plain
`differently apply` also makes the health job, which the workflow's
`apply --stack` leaves as it is, so `differently status` has something to
read.

1. From the repository:

   ```bash
   differently setup ci github
   ```

   Add `--stack NAME` (repeatable), `--branch NAME` or
   `--repository OWNER/NAME` when the defaults are wrong. It adds `ci` to
   each stack in the setup file, writes
   `.github/workflows/differently-stacks.yml`,
   `deploy/github-actions/sign-in/action.yml` and
   `deploy/github-actions/fetch-release.sh`, and prints for each target the
   commands that create the trust, the `gh variable set` and
   `gh secret set` commands, the rights to grant and which DNS entries the
   diff job reads.

   Check: `git status` shows those files, and the output names one diff
   identity and one apply identity for each target (only the apply identity
   for a target whose stacks may run on its cluster).

2. Create the trust: the person runs the printed commands, or, after their
   yes, `differently setup ci github --create` creates it with the cloud's
   CLI. It grants no rights, is not billed, and is safe to run again.

3. The person grants the rights the output lists, as narrowly as they
   know how. With nothing narrower:

   | Cloud | apply identity | diff identity |
   |---|---|---|
   | AWS | `AdministratorAccess`; on a cluster, an EKS access entry with `AmazonEKSClusterAdminPolicy` | `ReadOnlyAccess` |
   | Google Cloud | `roles/editor` and `roles/resourcemanager.projectIamAdmin` | `roles/viewer`, and `roles/storage.objectViewer` on the state bucket |
   | Azure | Contributor and Role Based Access Control Administrator on the resource group, Storage Blob Data Contributor on the state account; on a cluster, Azure Kubernetes Service RBAC Cluster Admin | Reader on the resource group, and Storage Blob Data Reader on the state account |

   The diff identity is never given a right to read a secret value or write
   the state. None of these rights has been checked against a real account
   yet.

4. The person sets the repository variables and secrets with the printed
   `gh` commands.

5. Commit the files and open a pull request, when the person says so.

   Check: the pull request gets a comment per target with the diff.

What runs when:

| Event | Job | Signs in as the identity that trusts | Runs |
|---|---|---|---|
| A pull request into the branch, not from a fork | diff, per target whose stacks all run on a container service | `repo:OWNER/NAME:pull_request` | `differently diff --stack NAME --no-state-lock`, and `cloud dns diff` for each DNS entry its identity can read. Posts one comment per target and edits it on each push. Writes nothing. |
| A push to the branch, such as a merge | apply, per target | `repo:OWNER/NAME:ref:refs/heads/BRANCH` | `differently cloud connect`, then `differently apply --stack NAME`. Never takes downtime, never writes DNS. |
| **Run workflow** on the branch, with **accept downtime** ticked | apply | the same | `differently apply --stack NAME --accept-downtime` |

What to review on each pull request's comment: the `runs on:` line, each
`downtime:` line (a merge applies nothing that needs downtime), versions and
images, new needs, the `deploys:` line, and the DNS entries' state. A line
saying a stack's secrets were not compared is expected: the diff identity
may not read them, and the apply job compares them. In a public repository
the comment is public.

Run `differently setup ci github` again after adding a stack or a target, or
renaming a credential. A stack the updater keeps is refused; `--move` takes
`updates.auto` out of the setup file and hands the stack to CI. The
workflow is checked with golden files and actionlint; it has not run on
GitHub or signed in to a real cloud account yet. Details: [deploy stacks
from GitHub Actions](../stacks/ci.md).

## Task I: take a stack or a target down

Use it to clean up a trial or a test install. Ask first: which stacks, and
whether the target's cluster and network go too. Everything here deletes
things that cannot be brought back: show each plan and wait for a clear yes
for it.

1. Read what removing each stack deletes, loses and keeps, with its review
   value:

   ```bash
   differently remove notes
   ```

   The `read:` lines say what was checked: the deployment, the namespace
   on a cluster, and the needs and updater identity states with how many
   resources each holds. A stack with nothing left says so, with no
   review value, and needs no registry sign-in. Report the snapshots it
   takes, each `~` line (what it changes first,
   such as a Cloud SQL instance set to keep its backups), each `data lost:`
   line, each `kept:` line (volumes billed until deleted, the namespace, a
   Cloud SQL final backup kept 30 days, an RDS final snapshot kept until
   deleted) and each `dns:` line. On Azure no snapshot outlives the
   server, so the plan says the database is lost: say so plainly before
   any yes. A line starting with `!` is a refusal: deletion protection on
   a managed need, as `small` and `production` set it. Lifting it is the
   person's decision: they set `deletionProtection: false` under
   `stacks.notes.needs.ROLE`, then `differently apply`, then the plan
   again. Keeping Cloud SQL's final backup is the default; ask before
   planning with `--no-final-backup`, which drops it. An error that says
   the kubectl context does not point at the target's cluster means
   another cluster answers to that name: run `differently cloud connect
   --target TARGET`, then plan again.

2. After a yes for that plan:

   ```bash
   differently remove notes --review VALUE
   ```

   A value from an older plan is refused: plan again. When a step fails it
   says what was done; the next plan lists only what is left. An error that
   names a `tofu ... state rm`, `force-unlock` or `state push` command
   gives it filled in: show it to the person and run it only on a yes,
   since it changes the state. Then take
   `stacks.notes` out of the setup file, or the next `apply` deploys it
   again, and delete the records each `dns:` line names with the DNS
   provider's own tools.

3. Once no stack is left on the target, read what destroying it deletes:

   ```bash
   differently cloud destroy aws
   ```

   It refuses while a stack is deployed there, and names it: go back to
   step 1. It also refuses a cluster it cannot read, or one whose kubectl
   context points at another cluster: run `differently cloud connect
   --target aws`, then plan again. On Google Cloud it refuses a file that
   differs from the state, since turning off the cluster's deletion
   protection would change more: report the lines it names; the person
   decides whether to put the file back or run `differently cloud apply`.
   Before the cluster it deletes its volumes' disks and its load
   balancers, listed as data lost; `--keep-state-bucket` keeps the state
   bucket. After a yes for the plan:

   ```bash
   differently cloud destroy aws --review VALUE
   ```

   It waits until the cluster and the network are gone, which can take
   many minutes: run it in the background. It prints its steps and what
   each took away, not the tool's plans; a step that fails prints what
   the tool said with the error, and `--verbose` prints it all. It takes
   the target's kubectl context out of the kubeconfig once the cluster is
   gone; the plan lists that step. Check: `differently cloud destroy aws`
   again says `Nothing to destroy`. A `kept:` line names what stays, such
   as the Azure resource group.

`-o json` prints each plan with `deletes`, `dataLost`, `kept`, `refused`
and `review`, and `read` and `changes` for `remove`, `notes` for `cloud destroy`. Neither command changes the setup file. Both are tested
against fakes only. Details: [remove a stack](../stacks/deploy.md#remove-a-stack)
and [destroy a target](infrastructure-file.md#destroy-a-target).
