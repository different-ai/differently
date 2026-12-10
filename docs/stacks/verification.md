# Verifying stacks on real accounts

| | |
|---|---|
| Status | Local kind, Helm, registry and provider-schema checks ran on December 3, 2026. Steps 4 and 6, with a managed cache and sandboxes, ran on Google Cloud on December 4, 2026 ([the run](#run-on-google-cloud-december-4-2026)). OpenWork 0.18.79 and its update through the signed feed ran on Google Cloud on December 9, 2026 ([the run](#run-on-google-cloud-december-9-2026)). Updates and limited access ran on kind the same evening ([the run](#run-on-kind-updates-and-limited-access-december-9-2026), with the same cases on GKE, and the in-cluster updater with a Google identity). Dates are Los Angeles dates. Steps 5, 7 and 8, and every step on AWS and Azure, still require a cloud account. |
| Written | 2026-12-02. Costs are rough list prices, not read from a price page that day. |

This is the order to prove [deploying an application from its
chart](deploy.md) for real, cheapest first. Each step says what to run, what
success looks like, what it costs, and how to remove what it made. Stop at
the first step that fails: the later ones build on it.

Steps 4 to 8 create billable resources. Use an account, project or
subscription made for this, so that deleting it removes everything.

## Before any step

- `go`, `helm`, `kubectl`, and `tofu` or `terraform` 1.11.1 or
  later. `differently tools` says which are there.
- A control plane the CLI reaches: `differently run` starts one locally and
  signs the CLI in.
- Build the CLI outside the checkout, so no binary lands in it:

```bash
go build -o /tmp/differently ./cmd/differently
```

## What each step proves

| Step | Proves | Cost | Run so far |
|---|---|---|---|
| 1 | Install, repeat, value change, update, failed migration, refused update, existing database, a cache in a container that refuses a client without its password, a generated key replaced, on a real cluster | none | Yes: kind 1.37 and Helm 4.2.3 locally, and in CI on every pull request |
| 2 | A private registry: chart pull and image pull Secret | none | Partial. Real Helm signed in and pulled from a loopback registry. A pod pulling a private image is still unverified. |
| 3 | OpenWork's own chart on a local cluster | none | Yes. Published 0.18.75 Den release and images on kind, including first-admin sign-in and an unchanged second apply |
| 4 | A cluster on each cloud, with its ingress controller and issuer | about $0.25 to $0.55 an hour | Google Cloud only: GKE, Traefik, cert-manager and a Let's Encrypt certificate |
| 5 | The in-cluster database on a cloud disk; the address and the certificate | the cluster's | No |
| 6 | A managed database, created by `apply` and reached by the application | about $0.05 to $0.10 an hour more | Google Cloud only: Cloud SQL for MySQL and Memorystore for Valkey, reached by OpenWork 0.18.76, after the fixes the run found |
| 7 | A rotated password, an update with its snapshot, a failed migration, a snapshot before a size change, a refused step back | a snapshot's storage | No |
| 8 | A refused replacement, and removal | none | No |

## 1. A stack on a local cluster

```bash
make stacks-check
```

It creates a kind cluster, runs `differently diff` and `apply` on the chart
in `test/stacks/hello`, and deletes the cluster. Success is the last line,
`PASS: a stack was installed, changed, updated and refused on …`. On a
cluster you already have:

```bash
KUBE_CONTEXT=my-context make stacks-check
```

The stack test uses public images. `make ingress-check` separately deployed a
chart and a stack, reached each over HTTP and HTTPS and verified the served
certificate against the one issued locally by cert-manager. The packaged
console also deployed a stack to kind and agreed with CLI diff.

## 2. A private registry

Needs a chart in a private OCI registry whose description names
`pullSecrets.value`, and a cluster (kind is enough). For GitHub's registry
the token must be able to read packages:

```bash
gh auth status
```

```bash
gh auth refresh -s read:packages
```

The second opens a browser sign-in and is needed only when the first lists
no `read:packages` scope. Then, with the stack's `registry` naming the two
variables:

```bash
export REGISTRY_USERNAME=$(gh api user --jq .login) REGISTRY_TOKEN=$(gh auth token)
```

```bash
/tmp/differently diff -f differently.yaml
```

```bash
/tmp/differently apply -f differently.yaml
```

Success:

- `diff` pulls the chart (`Pulling oci://… VERSION`) and shows
  `image pull Secret <stack>-pull: made for ghcr.io …`. The token is in no
  line of output.
- `helm registry login` did not change your own Helm sign-ins:
  `helm registry logout ghcr.io` beforehand, and afterwards a plain
  `helm pull` of the same chart is still refused.
- After `apply`, `kubectl -n NAMESPACE get secret <stack>-pull -o jsonpath='{.type}'`
  prints `kubernetes.io/dockerconfigjson`, and every pod, the migration Job
  included, reaches `Running` or `Completed` with no `ImagePullBackOff`.
- A second `diff` shows nothing. With a new token in the variable, `diff`
  shows `the sign-in to ghcr.io changed`.

Authenticated chart pulls and switching between repositories at the same
version passed with a loopback registry and real Helm. The fixture used HTTP.
Registry TLS and a private pod image pull still need this check. Set
`registry.host` when the chart and its images use different registry hosts.

## 3. OpenWork's chart on a local cluster

Follow the [release-specific walkthrough](../../examples/stacks/openwork/install/local/README.md) with a disposable context and an empty MySQL database. The published chart needs its own Differently description. The older full-stack example includes Workbot options that OpenWork added after 0.18.75.

On December 3, 2026, `differently apply` deployed the official 0.18.75 chart and images. MySQL, Den API and Den Web all became ready. A disposable administrator completed first setup and signed in over loopback. A second diff and apply reported a match at Helm revision 1. The run used an authenticated Helm pull and preloaded images. Pod authentication to GHCR and cloud-managed MySQL with TLS remain unverified.

## Run on Google Cloud, December 4, 2026

OpenWork 0.18.76 from its published chart, on a GKE cluster that
`differently cloud apply` created in a project made for testing, with the
`small` profile (Cloud SQL for MySQL 8.4) and `needs.cache: {provider:
managed}` (Memorystore for Valkey 8.0). Addresses were `sslip.io` names of
the ingress load balancer's IP, so no DNS was set up.

Verified:

- `cloud apply` created the network, the node service account, the cluster
  (two `e2-standard-4`, Kubernetes 1.36) and OpenSandbox 1.2.0; a second
  run added `runtime.ingress` (Traefik 43.0.0, cert-manager v1.21.3,
  ClusterIssuer `differently`) and changed nothing else.
- `apply` created the database and the cache, each with a private endpoint
  in the cluster's subnet and no public address, wrote the Secret and
  installed the chart. The migration ran on Cloud SQL; `https://<address>`
  and `https://api.<address>` answered with Let's Encrypt certificates;
  den-api logged `redis cache configured` over `rediss` with no TLS error.
  A second `diff` showed nothing.
- The Differently chart from `v0.1.0-rc.4`, installed beside it with the
  OpenSandbox pool and an ingress host, answered over HTTPS with a trusted
  certificate. `differently run` through it started an Ubuntu 24.04
  sandbox and ran a command in 9 seconds.
- Adding OpenWork's `gateway`, `runner`, `workbot` and `computers` parts:
  `apply` created the project `openwork/workbot` and a key for it alone,
  wrote it into `openwork-computers` and restarted the five deployments.
  From inside the runner's pod, with only its own environment, that key
  created a sandbox from the template `workbot-computer`, ran a command in
  it and deleted it; the same key was refused (403) on an admin route.

Found and fixed during the run:

| What happened | Fix |
|---|---|
| `diff` of the managed database asked for `gcloud auth application-default login` though `cloud apply` had worked without it | Managed needs take the access token from the `gcloud` sign-in ([#328](https://github.com/different-ai/differently/pull/328)) |
| The first create failed with `accessNotConfigured` for `sqladmin.googleapis.com` | `apply` turns on the APIs the needs use first ([#328](https://github.com/different-ai/differently/pull/328)) |
| OpenWork's migration: `Access denied for user 'differently'`; Cloud SQL refuses connections without TLS that way | `tlsQuery` on the description's `DATABASE_URL` ([#329](https://github.com/different-ai/differently/pull/329)) |
| OpenWork refused Memorystore's certificate: `self-signed certificate in certificate chain` | The recipe hands over the instance's certificate authority; OpenWork's description mounts it with `customCa` ([#329](https://github.com/different-ai/differently/pull/329)) |
| `apply` reported Helm's first line, `Release "openwork" does not exist. Installing it now.`, instead of the error | The `Error:` line is reported ([#330](https://github.com/different-ai/differently/pull/330)) |
| Adding the runner part was refused: its new Secret was read as one that was gone with a never-replace key | A part's Secret the release never read is made ([#331](https://github.com/different-ai/differently/pull/331)) |

Not verified in this run:

- Workbot opening a computer. The runner's model alias and the OpenWork
  organization ID were placeholders: no model was connected in the gateway
  and nobody signed in to OpenWork. The template was plain Ubuntu, without
  OpenWork's desktop guest.
- The first administrator signing in, sign-in email, and the gateway's
  public address (the chart routes none).
- A pod pulling a private image: OpenWork's chart and images were public
  that day, so no registry sign-in was used.
- Steps 5, 7 and 8 on this cluster, and removal of the database and cache.
- Helm reused a refused `ghcr.io` sign-in saved on the machine for a public
  chart; the run used an empty `HELM_REGISTRY_CONFIG`. `diff` says only
  `403: denied` when that happens.

## Run on Google Cloud, December 9, 2026

The evening of December 9 in Los Angeles, after midnight UTC, the same
day as [the run on kind and GKE](#run-on-kind-updates-and-limited-access-december-9-2026).
Dates on this page are Los Angeles dates.

OpenWork 0.18.78 updated to 0.18.79 through OpenWork's signed update feed,
and a fresh 0.18.79 on Cloud SQL for MySQL and Memorystore for Valkey. Both
ran on a GKE cluster that `differently cloud apply` created in the same
test project, with Differently `v0.1.0-rc.9`. The chart and its images were
private that day. The stacks signed in with `registry` references, the pods
pulled through the image pull Secret `apply` wrote, and the in-cluster
updater pulled the chart with its own copy of that sign-in. Addresses were
`sslip.io` names of the ingress load balancer's IP.

Verified:

- `cloud apply` created the cluster (two `e2-standard-4`, Kubernetes 1.36)
  with `runtime.ingress` (Traefik 43.0.0, cert-manager v1.21.3, ClusterIssuer
  `differently`) in one run of 14 minutes. It ended with the load
  balancer's address not yet known, so the address was read with a second
  `diff`.
- **The feed.** OpenWork's release workflow published chart 0.18.79. Feed
  number 1, listing it on `stable`, was signed with `differently feed add`
  and `feed sign` outside CI (OpenWork's workflow had no signing key yet) and
  published as a release asset. `differently feed verify` against the served
  copy passed. The sha256 the feed lists equals the chart pulled from
  `ghcr.io`.
- **An update through the feed.** Stack `openwork`: the `evaluation`
  profile (MySQL in the cluster) and the `mail` part, installed at exactly
  0.18.78. Its file was then changed to `version: ^0.18.78` and
  `updates.auto: true`, with the feed and key in `updates`, since 0.18.78's
  chart names no feed.
  - The updater's CronJob, its image by digest, read the feed, accepted
    feed 1 and pulled 0.18.79 in the cluster. It refused the version,
    changing nothing: `inputs.mailHost: the chart asks for no such input`.
    0.18.79 takes mail as one `EMAIL_URL`.
  - With the file moved to `EMAIL_URL`, `diff` and `apply` refused the
    installed 0.18.78 and `differently update` crossed.
  - `update --check` listed the new key `EMAIL_URL`, the chart's new
    `customCa` values and `CA_CERTIFICATE`, an irreversible migration, and
    downtime (`rolling: false`).
  - `update --accept-downtime` ran the migration and moved the stack to
    0.18.79. The application stayed ready through the five-minute watch,
    and the record says it was taken by a person.
  - Requests to the API failed for about five seconds at the migration and
    about five more when `update` restarted the deployments to read the new
    Secret.
  - After the next `apply`, the updater reported the stack up to date, and
    a second `diff` showed nothing.
- **A fresh install on managed services.** Stack `openwork-managed`:
  0.18.79, `small` profile, `needs.cache: {provider: managed}`.
  - `apply` created Cloud SQL for MySQL 8.4 and Memorystore for Valkey 8.0,
    each with a private endpoint and no public address, in 8 minutes.
  - The migration ran: 281 tables. `https://<address>` and
    `https://api.<address>` answered with Let's Encrypt certificates, and
    den-api logged `redis cache configured` over `rediss` with `tls: true`.
  - A second `diff` showed nothing.
- **Verified TLS**, from inside the cluster:
  - `DATABASE_URL` names the instance's DNS name, with `sslaccept=strict`;
    the private zone answers that name with the endpoint's address.
  - `CA_CERTIFICATE` holds the Cloud SQL server authorities and
    Memorystore's CAS root.
  - Without that bundle, OpenWork's MySQL client refused the server
    (`self-signed certificate in certificate chain`).
  - Memorystore's certificate names the instance's IPs, in DNS and IP form,
    so the `rediss://<ip>` URL verifies; checked against another IP, it is
    refused.
  - The Cloud SQL certificate names only the DNS name, written with a final
    dot. With host-name checking on (mysql2's `verifyIdentity`), the name
    connects and the IP is refused.
- **A first create with the fix below.** Stack `openwork-fresh`: 0.18.79,
  `small`, deletion protection off. It created the instance, the endpoint,
  the zone and its record, migrated and answered over HTTPS.
  - Lifting deletion protection on `openwork-managed`, created before the
    fix, planned two in-place changes and no change to its zone.
  - A second `diff` of all three stacks showed nothing.

Found and fixed during the run:

| What happened | Fix |
|---|---|
| The first `diff` of a managed MySQL on Google Cloud failed: `ow-e2e-gcp-openwork-managed-database not found`. The recipe read the instance's DNS name through a data source named by the instance, which the first plan reads before the instance exists | The zone takes the name from the instance the module returns ([#427](https://github.com/different-ai/differently/pull/427)) |
| The first fix, `depends_on` on that data source, made every later change to the instance replace the private zone and its record: lifting deletion protection planned `-/+` for both | Replaced before merging by the same pull request, and checked on both stacks |

Found and not fixed in `v0.1.0-rc.9`, with the pull request that
fixes each where there is one, each merged for rc.10:

- After 0.18.79 moved mail to `EMAIL_URL`, SMTP_HOST, SMTP_PORT,
  SMTP_USER, SMTP_SECURE and SMTP_PASS stayed in the stack's Secret.
  Differently didn't remove keys a chart stops reading.
  [#437](https://github.com/different-ai/differently/pull/437) takes them
  out.
- `update` restarts the deployments after a Helm upgrade that has already
  rolled them. That second restart was the second outage above.
  [#438](https://github.com/different-ai/differently/pull/438) drops it.
- The in-cluster updater keeps the setup file `apply` gave it, so after
  the file changed it refused with the old inputs until the next `apply`.
  #438 reports that the updater's copy of the file is older than the one
  applied.
- One `apply` stopped at Helm on a transient error from the cluster's API
  (`tls: bad record MAC`). Running it again finished, as its message said.
- OpenWork's CI adds a version to the feed once its chart is published,
  before its images are. Differently refused the version until every
  image could be pulled.
- OpenWork's MySQL client checks the server's certificate chain but not its
  name: with `sslaccept=strict` it also connected by the endpoint's IP.
  The URL Differently writes names the instance, so OpenWork can turn on
  host-name checking.
- There is no command to remove a stack.
  [#436](https://github.com/different-ai/differently/pull/436) adds
  `differently remove`. Deleting a `small` Cloud SQL instance keeps a final
  backup for 30 days, unless the instance's final backup is turned off
  first (`gcloud sql instances patch --no-final-backup`).

Not verified in this run:

- An update the updater takes on its own. Every OpenWork update needs
  downtime, so the updater only refused or waited for a person. [The run
  on kind and GKE](#run-on-kind-updates-and-limited-access-december-9-2026)
  covers it, with a test chart.
- A snapshot before an update, and a rollback. The updated stack kept
  MySQL in the cluster. The run on kind covers a rollback; no snapshot
  before an update has been taken on a real account.
- Sending email. `EMAIL_URL` named a test server that receives nothing.
- The first administrator signing in, and the `gateway`, `runner`,
  `workbot` and `computers` parts.
- Feed signing in OpenWork's CI. Feed 1 expires on 2027-01-09 unless it is
  signed again.

## 4. A cluster on each cloud

Run the preflight first; it is where a first run fails for reasons that are
not Differently's.

| Cloud | Before | Sign-in |
|---|---|---|
| AWS | On-Demand Standard vCPU quota of at least 16 in the region (a new account has 5). An identity that may create EKS, VPC, IAM roles, RDS and S3. | `aws sts get-caller-identity` answers with the account. |
| Google Cloud | Billing linked; `serviceusage` on, so that `cloud apply` and `apply` can turn on the other APIs they use (`container`, `compute`, `iam`, `cloudresourcemanager` for the cluster; `sqladmin`, `secretmanager`, `memorystore`, `networkconnectivity`, `serviceconsumermanagement` for managed needs); 8 vCPU and 200 GB of SSD quota in the region; `gcloud components install gke-gcloud-auth-plugin`. | `gcloud auth login`. Terraform gets an access token from it, for clusters and managed needs alike. |
| Azure | vCPU quota of at least 16 in the region (a new subscription has 10); the providers `Microsoft.ContainerService`, `Microsoft.DBforMySQL`, `Microsoft.KeyVault`, `Microsoft.Network`, `Microsoft.Storage` registered; Owner, or Contributor with User Access Administrator, on the resource group. | `az login`, with multi-factor sign-in where the tenant asks for it; `az account show` names the subscription. |

The full lists are in the three readiness reviews
([AWS](https://github.com/different-ai/differently/pull/251),
[Google Cloud](https://github.com/different-ai/differently/pull/253),
[Azure](https://github.com/different-ai/differently/pull/252)).

With a scratch setup file that has one target:

```bash
/tmp/differently cloud diff -f differently.yaml --target NAME
```

```bash
/tmp/differently cloud apply -f differently.yaml --target NAME --yes
```

Success: `diff` creates nothing and names the state bucket that comes
first; `apply` takes 15 to 20 minutes, connects kubectl, and a second
`cloud diff` is empty. Then, for stacks:

```bash
kubectl --context CONTEXT get nodes
```

```bash
kubectl --context CONTEXT get storageclass
```

```bash
kubectl --context CONTEXT get ingressclass differently
```

```bash
kubectl --context CONTEXT get clusterissuer differently
```

Two ready nodes, one StorageClass marked `(default)`, the IngressClass and
the ClusterIssuer. The last two come with the ingress work
([different-ai/differently#264](https://github.com/different-ai/differently/pull/264));
without it, a stack with an address is refused by `diff`, which is the
intended answer.

Cost while it exists: AWS about $0.55 an hour (control plane, two
`m6i.xlarge`, one NAT gateway), Google Cloud about $0.40, Azure about $0.45,
plus the ingress controller's load balancer at about $0.03.

## 5. A stack on that cluster, database in a container

Use the example chart, `examples/stacks/notes`, with images you can pull
(its own image name is made up), or the test chart with an `ingress` block
added. Entry: `target: NAME`, `profile: evaluation`, `inputs.address` a name
whose DNS you control.

```bash
/tmp/differently diff -f differently.yaml
```

```bash
/tmp/differently apply -f differently.yaml
```

Success:

- The database pod starts. On a cloud disk this is the check of the
  `subPath` fix: `kubectl -n NAMESPACE logs statefulset/<stack>-database`
  shows `ready for connections`, not `the data directory has files in it`.
- `apply` ends with `Reached at ADDRESS: point the DNS of NAME there`.
- A DNS entry that names the stack, in the zone of NAME, writes the
  records: `differently cloud dns diff ENTRY -f differently.yaml` lists an A
  record (and AAAA) to ADDRESS, `apply ENTRY --review VALUE` writes them,
  and a second `diff` says `Every record matches`. `dig +short NAME`
  against a public resolver answers ADDRESS.
- After the DNS record exists, `kubectl -n NAMESPACE get certificate` shows
  `<stack>-tls` ready within a few minutes, and `curl -sI https://NAME`
  answers with a certificate for that name.
- From a pod in another namespace, the database's port does not answer
  (`kubectl -n default run probe --rm -it --image=busybox --restart=Never --
  nc -zv -w 3 <stack>-database.NAMESPACE.svc.cluster.local 3306` times
  out). This holds only where the cluster enforces NetworkPolicy: Amazon
  EKS, Google Cloud's GKE and Azure's AKS each need it switched on, and
  whether the clusters Differently creates have it on is not checked.
- A second `diff` shows nothing.

Untested: all of it on a cloud. On a cluster with no default StorageClass,
`apply` must refuse before it starts the database; `kubectl patch` the
default annotation off one class to see it.

## 6. A managed database

Change the entry to `profile: small`. For a cluster created with
`differently cloud apply`, the managed need uses the cluster's recorded network
outputs. For an existing cluster, the cloud CLI discovers its network.

```bash
/tmp/differently diff -f differently.yaml
```

Success, and nothing is created: the lines `needs.database: + …` name the
database first, then what joins it to the cluster's network; on AWS one
ingress rule for each security group the nodes carry; the `before you
apply:` lines; and `state: apply first creates the bucket …`. The cloud's
console shows no new bucket and no database.

```bash
/tmp/differently apply -f differently.yaml
```

About 15 minutes. Success:

| Check | AWS | Google Cloud | Azure |
|---|---|---|---|
| No public address | `aws rds describe-db-instances --query 'DBInstances[0].PubliclyAccessible'` is `false` | `gcloud sql instances describe NAME --format='value(settings.ipConfiguration.pscConfig.pscEnabled)'` is `True` | `az mysql flexible-server show --query network.publicNetworkAccess` is `Disabled` |
| The password is where the cloud keeps it, and not in the state | Secrets Manager; `grep -c` of the password in a downloaded state object is 0 | Secret Manager, one version | Key Vault secret `password` |
| The application connects | the migration Job completes and the pods are ready | the same | the same |

and, on every cloud: `kubectl -n NAMESPACE get secret <stack> -o
jsonpath='{.data.DATABASE_URL}' | base64 -d` is a URL at the database's
private address; the password appears in no line `apply` printed; a second
`diff` shows nothing and a second `apply` runs no tool apply.

Cost while it exists, on top of the cluster: AWS about $0.07 an hour
(`db.t4g.medium`, 20 GiB) and $0.40 a month for the secret; Google Cloud
about $0.06 (`db-custom-1-3840` and a forwarding rule); Azure about $0.08
(`B_Standard_B2s` and a private endpoint).

Checks that still need a real cloud account include the following.

- Verify network discovery for an existing Google Cloud or Azure cluster.
  Local tests cover reading the recorded GKE and AKS network outputs.
- On AWS, that every node security group is found by the tag
  `kubernetes.io/cluster/<name>` on the instances.
- Verified TLS end to end, on each cloud: the application connects with the
  URL's `sslmode=verify-full` or `sslaccept=strict` and the authorities
  `apply` fetched, and is refused with a wrong name (connect to the private
  address in place of the name). Cloud SQL by its DNS name in the private
  zone the recipe makes, with `GOOGLE_MANAGED_CAS_CA`; Memorystore, whose
  certificate is not documented to name the address the application uses;
  Azure Managed Redis, whose root is not named in its documentation. The run
  of December 4 predates verified TLS: it encrypted without checking.
- Protection against deletion: deleting the database from the cloud's
  console or CLI is refused in the small profile (RDS, Cloud SQL, the Azure
  lock, Memorystore, the Azure Managed Redis lock), and allowed after
  `deletionProtection: false` and an apply, which `diff` says lifts it.
- On Azure, a MySQL server in a subnet delegated to
  `Microsoft.DBforMySQL/flexibleServers`, with its own private DNS zone.
  Only the rendered files are validated.
- On Azure, a first apply right after the role assignments may answer 403;
  run it again. Two stacks with a database in one resource group share the
  cluster's private DNS zone only when `differently cloud apply` created the
  cluster; on a cluster made some other way they still collide on it.
- Create the Redis recipe on AWS and Azure and connect from the
  application. The recipes target ElastiCache and Azure Managed Redis.
  Memorystore for Valkey on Google Cloud ran on December 4, 2026.

## 7. Rotation, an update, a failed migration

**A rotated password.** Rotate it where the cloud keeps it (on AWS, `aws
secretsmanager rotate-secret --secret-id ARN`), then:

```bash
/tmp/differently diff -f differently.yaml
```

Success: `secret keys: DATABASE_URL changed where they come from`, with no
value shown. `apply` then writes the Secret and restarts the release's
Deployments and StatefulSets by name; the pods come back ready.

Know this before a real deployment: nothing runs `differently apply` when
the cloud rotates a password by itself. Until someone does, pods that
restart keep the old one.

**An update.** Publish the chart at a new version, change `version`, apply.
Success: `Taking a snapshot of the database before anything changes`, then
`Snapshot NAME is complete`, both before `Updating … with Helm`; the
snapshot exists in the cloud's console; the migration Job completes; the
new version serves.

**A failed migration.** Use a chart version whose migration exits non-zero.
Success: `apply` fails and names the snapshot; the old pods are still ready
and serving; `diff` shows `last update: to X, failed; Y is still running`.

**A generated value.** Take a `rotate: restart` key out of the Secret (the
`kubectl patch` line in [the guide](deploy.md#replacing-a-generated-value))
and apply. Success: a new value, and the pods restart. Then take out a
`rotate: never` key. Success: `diff` marks the stack as one that cannot be
applied and names the key; `apply` changes nothing; putting the old value
back clears it.

**A size change.** With the version as it is, change the database's size
(the `production` profile, or a larger `needs.database` size) and apply.
Success: the same snapshot lines come before the tool's own apply, and the
database restarts at the new size.

**A step back.** Put the older version back in the file after an update
that succeeded. Success with a chart that says `reversible: false`: `diff`
marks the stack as one that cannot be applied and says the older version
would run on a database the newer one changed; `apply` does not run Helm.

Cost: a snapshot's storage, a few cents a month until deleted.

## 8. A refused replacement, and removal

Change a setting that cannot be changed in place (on AWS, lower
`needs.database.storageGiB`). Success: `diff` marks the stack as one that
cannot be applied and says the change would delete the database; `apply`
changes nothing.

Removal is by hand; Differently removes nothing:

```bash
helm --kube-context CONTEXT -n NAMESPACE uninstall STACK
```

```bash
kubectl --context CONTEXT delete namespace NAMESPACE
```

The database's generated files are in
`~/.differently/cache/<project>/rendered/<target>/stacks/<stack>`. In that
folder, with the tool that wrote the state:

```bash
tofu destroy -var differently_tool=tofu
```

Deletion protection, where the profile set it, must be turned off in the
entry and applied first. Then the cluster, the same way from the folder
`differently cloud render` prints, and last the state bucket, which is
versioned: delete its versions too. Snapshots taken before updates are not
in the state and stay until deleted in the cloud's console.

## Run on kind: updates and limited access, December 9, 2026

The test chart from `test/stacks/hello` was published at versions 0.9.0 to
2.0.0. Some versions changed it: a new Secret key, a new input, a migration
that is not rolling, one that never becomes ready, and one that fails its
health watch. They went to a local OCI registry, with a signed update feed
served from the cluster. The cluster was kind 1.37 with Helm 4.2.3. The feed
was signed with a key made for the run. The CLI was built from
`pre-release` at 227ab96. The cases that name #439 used builds of that pull
request's branch made before its first commit, 2aad6d8; the GKE cases used
the last of them. Each person was a kubectl context that
impersonates a user (`as`, `as-groups`), with the built-in `edit`, `admin`
or `view` role bound in one namespace. What each command needs is on [its
own page](../guides/permissions.md).

Verified:

- Ranges:
  - `^1.0.0` took 1.1.0 and said "2.0.0: outside the range ^1.0.0";
  - `~1.0.0` took 1.0.1;
  - an exact version said there was nothing to choose;
  - `>=1.0.0` warned that it also takes 2.0.0.
- The window:
  - run early, the updater said "outside its window (Thu, 03:50 for 1 hour, UTC); it next opens at Thu 10 Dec 03:50 UTC";
  - `update --due` on a laptop left the stack to the cluster's updater;
  - the CronJob started at 03:50:00 and updated 1.0.0 to 1.1.0 "by the updater in the cluster".
- Downtime:
  - a version whose migration is not rolling was held with its reason;
  - `--accept-downtime` took it;
  - `--due --accept-downtime` was refused.
- The feed. A feed that was badly signed, signed with another key, expired, or older by sequence was refused. A version whose archive did not match its digest was refused, and the older signed version was taken. A feed whose newest version was lower than the one installed did not downgrade.
- A failed update:
  - one that failed its health watch was rolled back and held;
  - one that never became ready stopped at Helm's progress deadline, said nothing was rolled back, and held the version;
  - the old pod kept serving.
- Limited access, with the fixes below. A person with `edit` in a namespace a cluster admin made ran `diff`, `apply`, `status` and `update --check`: for the test chart with a container database, and for one with an Ingress. A person with `view` was refused before any change.
- The updater's rights. With the built-in `admin` role in place of its own, the updater still updated the stack. Without Secrets, the run failed in its Job's log and left the update record as it was.

Found and fixed during the run:

| What happened | Fix |
|---|---|
| `apply` by a person with `edit` or `admin` in one namespace was refused. It patched the Namespace that was there, read the IngressClass and listed storage classes, and all three belong to no namespace. | The namespace is created only when missing, and an RBAC refusal of either read is said and passed ([#439](https://github.com/different-ai/differently/pull/439)) |
| Installing the updater without the rights to grant its roles said only "exit status 1": the output was dropped because the input held a Secret | The cluster's refusal is printed, with why a cluster admin applies once or `runner: external` ([#439](https://github.com/different-ai/differently/pull/439)) |
| After a rollback, `diff` showed "chart source: (previous source unrecorded) → …" and one change to apply, and called the held version the one `differently update` takes | The source is read from the revision the rollback went back to, and the version line says the version is held ([#441](https://github.com/different-ai/differently/pull/441)) |
| When the updater's install was refused after Helm had installed the stack, `apply` said "applied 0 of 1 … the rest is unchanged" | `apply` says what was done before the step failed. Once the updater is there, it gives the updater its rights again only when they change, so a person with `edit` is not refused after Helm runs, and `diff` dry-runs them on the server first ([#439](https://github.com/different-ai/differently/pull/439); the second part is tested against a fake cluster only) |
| A deleted or changed updater Role or binding left `diff` saying the stack matched | `diff` compares them and `apply` puts them back ([#442](https://github.com/different-ai/differently/pull/442), tested against a fake cluster only) |

Found and not fixed here. Each is passed to the work on held updates or on
narrow access:

- `update --check -o json` printed text.
- `status` showed only replicas: no version, last update or held version. It said "healthy" during a pending upgrade and after a failed release.
- `--check` said "up to date" while versions were held, and for `^0.9.0` with 1.1.0 installed.
- A badly signed feed and one signed with another key gave the same message.
- A held version's reason was cut to its first line. A missing input was described by the input's own description, not by the problem.
- A Secret key given in the setup file was still asked for.
- The local console said the window "next opens" on Friday while it was open, and it shows no installed version or held versions.
- A person with `view` cannot run `status`, because Helm keeps releases in Secrets and `view` excludes them. No refusal named the role to ask for. [#433](https://github.com/different-ai/differently/pull/433) prints the binding a cluster admin makes.
- A chart that renders a ClusterRole is refused by Helm for a person with `edit`, after the stack's Secrets were written. `diff` did not warn. With #433, `diff` asks the cluster about each such object first.
- `differently cloud ingress` for a person with `edit` cut the refusal at 100 characters. #433 keeps it whole.
- Helm 4 needs `--plain-http` for a registry on `localhost`, which Differently treats as plain HTTP but does not pass. The run used a wrapper.

What #433 changes here is tested against a fake cluster, with the
refusals this run captured; it has not run against a real one.

The same cases on GKE, on December 9, 2026. The cluster was `dly-e2e`,
Kubernetes 1.36.4, with Traefik and cert-manager installed by `cloud apply`.
The narrow account was a Google service account made for the run and
deleted after it, with no key:

- A person with `edit` in `acc-alice`, impersonated by a user name, ran the
  build of #439: `diff`, `apply` and `status` worked. The Ingress got a
  Let's Encrypt certificate (`https://…sslip.io` answered 200 with a
  verified certificate). The database's disk was bound on GKE's default
  class, `standard-rwo`. With the `pre-release` CLI, `diff` was refused
  reading the IngressClass, as on kind.
- A person with `view` could not run `status` (Secrets), and
  `differently cloud ingress` as the `edit` person was cut at 100
  characters, as on kind.
- The Google service account with only `roles/container.developer` may
  create namespaces, Secrets, workloads and Ingresses in any namespace, and
  read ingress and storage classes. It may not create Roles, RoleBindings
  or ClusterRoles. GKE's refusal names the permission:
  `requires one of ["container.roles.create"] permission(s) in Cloud IAM or a Kubernetes RBAC role`.
  #433 keeps that line and adds that GKE also allows it through Cloud IAM
  with that permission on the project.
  With it, the `pre-release` CLI applied a stack into a new namespace and
  `status` read it.
- With only that role, `cloud diff` and the managed needs in `diff` stopped
  at the state bucket. They said: "The state bucket … exists and this
  sign-in may not use it, or it belongs to another account. Sign in to the
  account that owns it, or remove it if it is not yours to keep". That
  names no permission, and it suggests removing a bucket that only cannot
  be read. [#433](https://github.com/different-ai/differently/pull/433)
  names the account and the permission it lacks (`storage.buckets.get`),
  says the bucket stays because it holds the target's OpenTofu state, and
  gives the commands that grant `roles/storage.objectUser` and
  `roles/storage.legacyBucketReader` on it.
- `differently cloud inventory` said only "GCP No accessible scopes
  returned". #433 says the account can see no project, that
  `roles/browser` gives `resourcemanager.projects.get`, the command a
  project's owner runs, and that searching needs `roles/cloudasset.viewer`
  too.

The in-cluster updater with a Google identity, on the same cluster, with
the CLI and the published updater image of v0.1.0-rc.9 (`0.1.0-rc.9-gcp`
by digest). The stack had one managed bucket and auto updates from a
signed feed. A registry in the stack's namespace served its chart over
HTTPS, read-only. Everything below was made for the run and deleted after
it, with the user's OK:

- `diff` planned exactly the stack identity and its bucket grants, the
  bucket, the updater identity, its Workload Identity binding, and a grant
  on the state bucket conditioned on the stack's own state object. `apply`
  made them, the HMAC key, the stack's Secret and the CronJob. The updater's
  Kubernetes service account carried `iam.gke.io/gcp-service-account`.
- The updater with nothing new said "up to date: 1.0.0 is the newest
  version it may take" and called no Google API. With 1.1.0 in the feed it
  read the needs' state as its Google identity, checked the HMAC key against
  the bucket, and said "updated 1.0.0 → 1.1.0, and it stayed healthy for
  5m0s". The pod held no other credential.
- With the Workload Identity binding removed, a run a minute later still
  updated: IAM had not propagated. Seven minutes later the run left 1.1.1
  in place and recorded gcloud's own words: "1.1.2: needs: gcloud: ERROR:
  gcloud crashed (MetadataServerException): The request is rejected.
  Please check if the metadata server is concealed." That says neither
  that the identity was refused nor which binding is missing, the Job
  ended as complete, and `status` said healthy. `diff` showed "updater: +
  google_service_account_iam_member" and one change to apply, without
  naming the binding. `apply` put it back, and the next run updated.
  #433 records instead that the updater could not take its Google service
  account through Workload Identity, that the usual cause is a removed
  `roles/iam.workloadIdentityUser` binding, and that `differently diff`
  shows it and `differently apply` puts it back. It also names that
  binding in `diff` by role and member. That is checked against fakes
  with the error captured here, not on a cluster.
  [#438](https://github.com/different-ai/differently/pull/438) turns such
  a version into a refused hold that `status`, `status -o json` and the
  console show. For an updater in the cluster it adds that the updater's
  identity may lack a right or its binding, and that `differently apply
  --stack STACK` gives it again. The Job still exits 0, because a version
  that cannot be read may be the chart's fault.
- With the HMAC key deactivated, the run said "Cloud Storage refuses the
  HMAC key in Secret updwi, and the updater in the cluster makes no new
  one. Run `differently apply` to replace it. 1.1.3 is held", and the Job
  failed. `diff` said "the access key in the Secret is no longer one its
  user has; apply makes a new one and the services restart to read it".
  The key was reactivated instead, so no second key was made.

Not verified in this run:

- EKS and AKS, and a cloud's own registry.
- The updater identity snapshotting a database or reading its password:
  the stack had only a bucket.
- What `cloud diff` and the managed needs need beyond the state bucket,
  and what Cloud Asset Inventory needs: the narrow account stopped at the
  first refusal, and was given nothing more.
- The local console's update view with a person who has `edit` or `view`.

## What no step covers

- A pod calling a sandbox installation on AWS or Azure. Step 1 uses the key
  issued to the worker to start a sandbox on the local development pool. On
  Google Cloud a stack's pod did it once, on a GKE cluster with OpenSandbox
  ([December 4](#run-on-google-cloud-december-4-2026)); the cluster of the
  December 9 run had no OpenSandbox and no Differently server.
- OpenWork on a cloud with a managed database: steps 3 and 6 together, after
  both pass. Its chart has not been changed to carry its own `stack.yaml`.
- External Secrets Operator, removing a stack
  with `apply`, and changing a stack's ingress or registry sign-in from the
  console (both are edited in the file).
