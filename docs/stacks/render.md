# Render a stack, and apply what you rendered

| | |
|---|---|
| Status | Built: `differently render STACK --out DIR` writes what `differently apply` would do for one stack, on each platform (its target's Kubernetes cluster, ECS on Fargate, Cloud Run, Container Apps), and `differently apply --from DIR` applies that folder, edited or not, with the same order and checks. |
| Checked on | On December 8, 2026, against the fakes of the cloud CLIs, OpenTofu and the registry that the stack tests use, with the real Helm 4.2.3 rendering the example chart. There is a committed render per platform, and a render that is edited and applied. Nothing has been rendered from a real account or applied from a rendered folder to one. |

`differently apply` decides the steps for a stack and takes them. Some teams
need to see those steps before they run: to review them in a pull request,
to change a setting Differently does not expose, or to keep a copy they can
run without Differently. `render` writes them down:

```text
$ differently render notes --out deploy/notes
Rendered stack notes on Amazon ECS on AWS Fargate into deploy/notes: 9 files.
terraform/ecs hold a stand-in for what an earlier step makes; apply fills it in.
```

It reads what [`diff`](deploy.md) reads (the chart, the cloud, the
registry, the state of each configuration) and changes nothing. The same
stack renders the same bytes, sorted and without dates, so the folder can
be committed and the next render read as a diff.

To have each pull request show `differently diff` and each merge apply it,
see [deploy stacks from GitHub Actions](ci.md). That workflow posts the diff
and neither writes nor checks a committed render. In a GitHub Actions run,
`apply --from` takes a folder only for a stack whose `ci` names the
repository.

## What is in the folder

| Path | What it is |
|---|---|
| `steps.yaml` | What `apply` does, in order ([with three differences](#what-is-not-built)), including what OpenTofu cannot do alone: writing the Secrets to the secret store, running the migration between two applies, recording the version. |
| `terraform/NAME/` | Each OpenTofu configuration apply plans for the stack, with its variables filled in: `main.tf`, `backend.hcl` (where its state is kept) and, on ECS, the services' `serving.auto.tfvars.json`. `needs` holds the [needs](deploy.md#needs) and the stack identity. On a container service the platform's own configurations are here too: `ecs-base`, `ecs-load-balancer` (for a stack with hosts and no listener the target names) and `ecs`, `cloud-run`, or `container-apps`. |
| `terraform/shared/NAME/` | A configuration the target's stacks share, such as the Container Apps environment, when apply would create it. |
| `helm/values.yaml` | On a cluster, the values Differently gives Helm, beside the setup file's own values files. |
| `helm/manifests.yaml` | On a cluster, what Helm renders from the chart and those values, for review. |
| `render.json` | What the folder was rendered from: the stack, the platform and why, the chart and its version, each image's digest, the configurations that hold a stand-in, and a hash of every file. |

A step of `steps.yaml` reads like this:

```yaml
  - do: Run the migration once as a task of task definition migrate and wait for it to stop; a failure leaves the version before serving
    vars:
      task definition: the services configuration's task_definitions output, key migrate
  - do: Apply the services' configuration again with every service and schedule on its new task definition
    config: terraform/ecs
    vars:
      serving.auto.tfvars.json: 'serving, from the task_definitions output: notes-web = task_definitions.notes-web'
```

`config` names the folder a step applies, `targets` the resources it is
limited to, `vars` what the step fills in from an earlier one, and `when` the
condition under which apply takes the step at all.

### No secret values

No file of the folder holds a secret value. A Secret is written as its keys,
where each value comes from and the store it goes to:

```yaml
    secrets:
      - name: notes
        store: Secrets Manager secret differently/acme/prod/notes
        keys:
          - key: DATABASE_URL
            from: the url of need database
          - key: ENCRYPTION_KEY
            from: generated once and kept
```

Render collects every secret value it was given or read (the references
in the setup file, a database's password, a bucket's key, the registry's
sign-in) and refuses to write the folder if any file contains one.

### Stand-ins

Before a stack's first apply, some values do not exist yet: the security
group and certificates of the ECS base configuration, the ECS load
balancer and its group, the identity a need
makes, a database's address, the version of a secret just written. The
folder holds a stand-in in their place, such as `sg-0differentlystandin` or
a host under `.differently.invalid`, and `render.json` lists the
configurations that hold one. `apply --from` fills each in with the real value when the step that
makes it has run. Render again after the first apply to see the real values.

## Apply the folder

```text
$ differently apply --from deploy/notes
Applying stack notes from deploy/notes, with your edits to terraform/ecs/main.tf.
...
Applied stack notes from deploy/notes.
```

`apply --from` takes the steps `apply` takes for the stack, in the same
order, with the same checks: each image's digest is resolved again, and a
change that needs downtime waits for a person to accept it
(`--accept-downtime` in CI). Before it
changes anything it renders the stack again and refuses the folder, naming
each reason, when:

- the stack now runs on another platform, deploys another chart version, or
  an image's digest moved;
- the fresh render differs from what the folder was rendered as, so what is
  applied would not be what the folder shows. Render again, carry your edits
  over, and apply that;
- `steps.yaml`, a `backend.hcl` or `helm/manifests.yaml` was edited, or a
  rendered file was removed. Empty a file you do not want instead;
- a file in `terraform/` or `helm/` is not one the render wrote, other than
  an added `.tf` file in a configuration's folder;
- an edit is beside a stand-in.

What you may edit:

- any file of a configuration in `terraform/` but `backend.hcl`, and an
  added `.tf` file there, which is planned with the configuration;
- `helm/values.yaml`: your edit is carried onto the values Differently gives
  Helm, as an edit of a configuration is.

Files outside `terraform/` and `helm/`, and folders whose name starts with a
dot (`.git`, `.terraform`), are left alone, so notes beside the render do
not get in the way.

`apply --from` deploys the one stack and plans nothing else, so it makes or
changes no target's [health job](platforms.md#the-health-job): the next
plain `differently apply` plans that from all of the target's stacks.

### How an edit is carried

Apply renders a configuration more than once, with values only an earlier
step knows: on ECS the services apply first with the version that runs now
and again with the new one, Cloud Run's services get the secret versions just
written, Container Apps holds the old revision until the new one is ready.
So `apply --from` does not apply the folder's file as it is. At each step it
takes the difference between the rendered file and your file, and places it
in what apply renders for that step, by the three unchanged lines on each
side of it, as `patch` places a hunk. When those lines are not there, or are
there twice, the step stops and says which edit, before OpenTofu runs.

An edit stays applied until an apply changes the stack: a later plain
`differently apply` plans the stack's own files and puts the configuration
back. Keep applying from a rendered folder to keep an edit, and render again
after a change to the setup file or the chart.

## Take the folder over

A team may also run the folder themselves, without Differently. This is
not supported: Differently makes no promise that a folder run by hand works,
stays compatible with the next render, or can be applied by Differently
afterwards.

Each configuration is an ordinary OpenTofu or Terraform configuration whose
state is in the target's bucket, where Differently keeps it:

```bash
tofu -chdir=terraform/ecs init -backend-config=backend.hcl
```

```bash
tofu -chdir=terraform/ecs apply -var differently_tool=tofu
```

Follow `steps.yaml` in order. What you take on with the folder: the steps
that are not OpenTofu's (writing each Secret's values to the store, the
migration, the record of the version), the waits, the checks above, and
the stand-ins, which you replace with the values the earlier steps
output. On a cluster the Helm step's command is in `steps.yaml`; run it
from the folder, with the chart where the setup file names it.

Applying the same stack with `differently apply` afterwards plans the same
state: OpenTofu then changes whatever you changed back to what the setup
file says.

## What is not built

- Nothing has been rendered from a real account or applied from a folder
  to one. The tests run render and `apply --from` against fakes of the
  cloud CLIs, OpenTofu and the registry.
- `helm/manifests.yaml` depends on the Helm version that renders it, so two
  machines with different Helm versions may render it differently. The
  committed renders in the tests leave it out.
- One stack per folder; there is no render of a whole setup file.
- `steps.yaml` names every step `apply` runs but one, and not always in
  apply's order. It lists a `sandboxes` need's project before the buckets'
  access keys, where `apply` makes the keys first. On Container Apps it
  lists the steps between the needs and the Secrets before the key vault,
  where `apply` runs them after it. On a cluster it leaves out deleting an
  S3 gateway a bucket no longer uses. `apply --from` follows apply's order,
  not the file's.
- An edit beside a stand-in is refused, not carried: make it after the first
  apply.
