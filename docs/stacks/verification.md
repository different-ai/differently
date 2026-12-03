# Verifying stacks on real accounts

| | |
|---|---|
| Status | Local kind, Helm, registry and provider-schema checks ran on December 3, 2026. Steps 4–8 still require a cloud account. |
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
| 3 | OpenWork's own chart on a local cluster | none | No (`diff` only, before pull secrets existed) |
| 4 | A cluster on each cloud, with its ingress controller and issuer | about $0.25 to $0.55 an hour | No |
| 5 | The in-cluster database on a cloud disk; the address and the certificate | the cluster's | No |
| 6 | A managed database, created by `apply` and reached by the application | about $0.05 to $0.10 an hour more | No |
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

The same as step 2, with `examples/stacks/openwork/differently.yaml`
changed to `context: kind-…` and `profile: evaluation`. The cache need is
optional there and is left out.

Success: `apply` ends without an error, `kubectl -n openwork get pods` shows
the web, API and inference pods ready and the migration Job completed, and
`kubectl -n openwork port-forward` to the web Service serves the sign-in
page.

Known before running: the published chart carries no `stack.yaml`, so the
example's `description: ./stack.yaml` stands in; it was written against
the chart's source at commit `cf47f55`, which is 57 commits after the newest
release (`0.18.75`, the version the example pins), and no published chart
was ever pulled, so `diff` may list contract gaps the page does not. The
`gateway` part turns the gateway on and routes nothing to it: the chart
creates no Ingress for the `models` address. The chart's images are
pinned by tag, which the check accepts with a note. Whether OpenWork's
client turns TLS on for a database that requires it is not known. Nothing in
the OpenWork repository is changed by this step.

## 4. A cluster on each cloud

Run the preflight first; it is where a first run fails for reasons that are
not Differently's.

| Cloud | Before | Sign-in |
|---|---|---|
| AWS | On-Demand Standard vCPU quota of at least 16 in the region (a new account has 5). An identity that may create EKS, VPC, IAM roles, RDS and S3. | `aws sts get-caller-identity` answers with the account. |
| Google Cloud | Billing linked; the APIs `container`, `compute`, `sqladmin`, `networkconnectivity`, `dns`, `secretmanager`, `serviceusage`, `cloudresourcemanager` enabled; 8 vCPU and 200 GB of SSD quota in the region; `gcloud components install gke-gcloud-auth-plugin`. | `gcloud auth login` and `gcloud auth application-default login`. |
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

Change the entry to `profile: small`. The cluster's network is read from the
cloud, so nothing about it goes in the file.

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

Untested, and the likeliest to fail:

- Reading the network of a Google Cloud or Azure cluster (`gcloud container
  clusters describe`, `az aks show`) has no test, not even against a fake.
- On AWS, that every node security group is found by the tag
  `kubernetes.io/cluster/<name>` on the instances.
- Whether the application's database client asks for TLS when the database
  requires it. The URL carries no TLS parameter; a chart reads the need's
  `tls` and `caCertificate` fields for that.
- On Azure, a first apply right after the role assignments may answer 403;
  run it again. Two stacks with a database in one resource group share the
  cluster's private DNS zone only when `differently cloud apply` created the
  cluster; on a cluster made some other way they still collide on it.
- Redis: only AWS has a recipe, and whether ElastiCache accepts its settings
  at create was never tried.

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

## What no step covers

- A pod calling a production sandbox installation. Step 1 uses the key
  issued to the worker to start a sandbox on the local development pool.
- OpenWork on a cloud with a managed database: steps 3 and 6 together, after
  both pass. Its chart has not been changed to carry its own `stack.yaml`.
- External Secrets Operator, removing a stack
  with `apply`, and changing a stack's ingress or registry sign-in from the
  console's Stacks page (both are edited in the file).
