# Point a domain at an application

A DNS entry is one named entry under `dns:` in the setup file. It names a zone
at one DNS provider and what to point at it: a stack, the cluster's ingress or
one address. `differently cloud dns diff NAME` reads the zone and shows each
record the entry wants, beside what the provider holds, with a review value.
`differently cloud dns apply NAME --review VALUE` writes those records, and
only when the zone still looks as it did for that review. The commands run on
the operator's machine, with the provider's own API or CLI, one entry at a time.

To try an application on a cluster before you have a domain, a stack can ask
for a [trial address](../stacks/deploy.md#a-trial-address-with-no-dns)
instead: it needs no DNS entry, and is for trials only.

## Point a zone at a stack

An entry that names a stack writes every record the stack's public addresses
need in that zone. Differently reads them from where the stack runs, so you
write no address and no validation value by hand.

```yaml
version: 2
stacks:
  notes:
    target: prod
    release: oci://registry.example.com/charts/notes
    version: 1.4.2
    inputs: {address: notes.acme.com}
dns:
  acme:
    provider: cloudflare
    zoneId: 023e105f4ecef8ad9ca31a8372d0c353
    zone: acme.com
    stack: notes
```

```sh
differently apply
differently cloud dns diff acme
# Read each record: owner, type, before → after, and why it is needed. Copy the review value.
differently cloud dns apply acme --review "$REVIEW"
differently cloud dns diff acme
```

The last diff says `Every record matches` once the provider serves the
change from its API. Each diff ends with what happens next on the stack's
platform, such as a certificate being issued or another `differently apply`.

What the entry writes depends on the stack's platform:

| Platform | Records | Then |
| --- | --- | --- |
| The target's cluster | For each host of the Ingresses the stack's release made, an A and an AAAA record to the address the ingress controller gave it, or a CNAME to its host name. | cert-manager issues each host's certificate once its name resolves. |
| ECS on Fargate | ACM's validation CNAME for each host, and a CNAME to the load balancer, or at a zone's apex a Route 53 alias. `differently apply` makes the load balancer, with no listener, before it waits for the certificates, so one review writes both. | ACM issues each certificate once its validation record resolves; `differently apply` then adds the HTTPS listener, and each host answers. |
| Cloud Run | For each host, an A record to the load balancer's address. | Google issues the load balancer's managed certificate once every host points there. |
| Container Apps | For each host, `asuid.HOST` TXT with the verification ID Azure checks, and a CNAME to the app. A zone's apex, or a host a route configuration serves, gets an A record to the environment's address instead. | Run `differently apply` again: it adds each host to its app with a managed certificate. |

A stack's hosts can sit in several zones, and each zone is its own entry. The
diff lists a host outside the entry's zone under `not written`, with the
reason. It does the same for a record that is not known yet, such as a load
balancer that is not made yet. Add `host: notes.acme.com` to write the records
of one address only.

On ECS on Fargate the first `differently apply` waits up to 40 minutes for
ACM. Run `cloud dns diff` and `apply` in another terminal while it waits, or
run `differently apply` again once the records are written. A diff run
before `apply` has made the load balancer lists each host's record to it
under `not written`.

On Cloud Run and Container Apps the entry reads the hosts the last
`differently apply` recorded. A stack an earlier release of Differently
applied has none until an apply changes it.

## The zone's apex

A zone's apex holds SOA and NS records, so it cannot hold a CNAME. Where the
address is a host name, the entry writes the provider's own form of an alias:

| `provider` | At the apex |
| --- | --- |
| `cloudflare` | A CNAME, which Cloudflare flattens into the target's addresses ([CNAME flattening](https://developers.cloudflare.com/dns/cname-flattening/)). |
| `vercel` | An ALIAS record. |
| `route53` | An alias A record to the load balancer, by its hosted zone ([alias records](https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/resource-record-sets-choosing-alias-non-alias.html)). A stack on ECS on Fargate gives the load balancer's hosted zone. An address entry names it with `aliasZone`. |
| `google`, `azure` | Not written: a stack entry lists the record under `not written` and writes its others, and an address entry is refused. Cloud DNS has no alias to a host name, and an Azure alias record set points only at Azure resources. Use a subdomain, or a platform that gives an IP address. |

A Route 53 apex on a cluster is not written either: the address an AWS load
balancer gives an Ingress is a host name, and the cluster does not say its
hosted zone. Point a subdomain at it, or write an address entry with
`aliasZone`.

## Point a name at one address

An entry with `address` writes one record: an A record for an IPv4 address,
AAAA for IPv6, or a CNAME for a host name.

```yaml
version: 2
dns:
  website:
    provider: route53
    profile: dns-operator
    zoneId: ZEXAMPLE
    zone: example.com
    host: www.example.com
    address: lb-1234567890.eu-west-1.elb.amazonaws.com
```

To publish both IP families, use two entries with the same host and one
address each. A wildcard owner such as `"*.apps.example.com"` needs quotes in
YAML. At the apex, give an IP address, or on Route 53 a load balancer's host
name with `aliasZone`, its canonical hosted zone ID.

To point a name at Differently's own ingress controller, replace `address`
with `ingressContext: my-cluster`. Diff and apply read the address of its
LoadBalancer Service with `kubectl` and the named context. A missing address,
a NodePort Service, or several addresses need an explicit `address`. A local
NodePort also needs a front end people can reach before public DNS points at
it ([ingress and certificates](infrastructure-file.md#ingress-and-certificates)).

For outbound connections from Helm workloads, configure the stack's `egress`
policy. For sandbox traffic, configure the pool and request the matching mode.
[Application egress](../stacks/deploy.md#control-outbound-traffic-from-application-pods) and [sandbox egress](opensandbox-pools.md#isolation-egress-and-credentials).

## Provider access

Set the credentials in the operator's environment. Restrict writes to the
intended zone, and to record types or names where the provider supports it.
A stack entry writes CNAME, A, AAAA and TXT records, and on Route 53 alias
records, so allow the types its platform needs.

| `provider` | Required scope in the entry | Operator access |
| --- | --- | --- |
| `cloudflare` | `zoneId` | Set `CLOUDFLARE_API_TOKEN`. Grant Zone Read and DNS Read for diff, and DNS Edit for apply, scoped to this zone. New records are DNS-only. [Cloudflare DNS API](https://developers.cloudflare.com/api/resources/dns/subresources/records/methods/edit/) |
| `vercel` | `teamId` | Set a team-scoped `VERCEL_TOKEN` with access to the domain's DNS records. The team ID accompanies every request. [Vercel DNS API](https://vercel.com/docs/rest-api/dns/list-existing-dns-records) |
| `route53` | `zoneId`, optional `profile` | Use AWS CLI v2 credentials with `route53:GetHostedZone` and `route53:ListResourceRecordSets` on the hosted zone. Add `route53:ChangeResourceRecordSets` for apply. [Route 53 change API](https://docs.aws.amazon.com/Route53/latest/APIReference/API_ChangeResourceRecordSets.html) |
| `google` | `project`, `managedZone` | Sign in with `gcloud` as an identity that can get the managed zone and list its record sets. Apply also needs permission to create changes and create or update record sets in that zone. [Cloud DNS changes](https://cloud.google.com/dns/docs/reference/rest/v1/changes) |
| `azure` | `subscription` (UUID), `resourceGroup` | Sign in with `az` to an identity that can list record sets in the zone and write the selected type. The access token and resource path use the named subscription. [Azure DNS record sets](https://learn.microsoft.com/en-us/rest/api/dns/record-sets/create-or-update?view=rest-dns-2018-05-01) |

A stack entry also reads the stack where it runs: the cluster's Ingresses
with `kubectl`, or the stack's state in the target's bucket and, on ECS on
Fargate with a listener the target names, its load balancer with `aws`. It
uses the target's own sign-in, as `differently diff` does.

## Repoint an existing record

A record that already exists with another value is changed only when the
entry lists that value under `replace`:

```yaml
dns:
  acme:
    provider: route53
    zoneId: ZEXAMPLE
    zone: acme.com
    stack: notes
    replace: [192.0.2.10, old-lb.eu-west-1.elb.amazonaws.com]
```

When a record has another value and `replace` does not name it, diff names
each such record with its current value and prints the list that reviews
them all, ready to paste into the entry:

```text
notes.acme.com CNAME currently points to old-lb.eu-west-1.elb.amazonaws.com. A record with another value changes only when the entry's replace names that value; to review the update, give the entry
  replace: ["old-lb.eu-west-1.elb.amazonaws.com"]
```

Read each value before you paste it: a value you did not expect is a record
someone else made. Diff checks the current values and prints a fresh review,
and apply reads the provider again and requires that review. A value in
`replace` that no record of the entry has is refused, so a stale entry fails
instead of passing silently. Once every record matches, another apply
succeeds without a write. New records use a 300-second TTL, and updates keep
the existing TTL.

Only a single simple record of the same type can be repointed. Other owners,
and record types at this owner that do not conflict, stay in place, including
the apex's SOA, NS, MX and TXT. A conflicting record of another type, a
provider-managed or proxied record, and a multi-value or routed set need the
provider's own tools. So do zone registration, delegation, DNSSEC, record
deletion and type conversion.

## When a stack moves or is taken down

A DNS entry that names a stack keeps pointing at the address the stack had.
When the stack moves to another platform, or is taken down, that address is
released: an IP address, a load balancer's name or an app's name. The
platform can give it to someone else, and the records then send the
application's visitors to them. Differently never deletes a record, so it
says when this can happen:

- **A move between platforms.** `differently diff` and `apply` show a
  `dns:` line under the stack for each DNS entry that names it. After the
  apply, `cloud dns diff` names each record to repoint with its current
  value, for the entry's `replace` list. A record of another type, such as
  the CNAME of a stack on ECS where Cloud Run needs an A record, is named
  with its value: remove it with the provider's own tools, then run diff
  again. The old deployment keeps running and keeps the address until you
  take it down, so repoint the records before you do.
- **A stack you remove.** `differently remove` shows a `dns:` line for
  each DNS entry that names the stack, in the plan and again once the stack
  is removed. Delete the records with the provider's own tools, then take
  the entry out of the setup file.
- **A stack that is gone.** When the stack's platform holds nothing of it
  (no Ingress of its release, no certificate on ECS, no recorded host on
  Cloud Run or Container Apps), `cloud dns diff` says that the records an
  earlier apply wrote may still point at the old address, and which of the
  provider's tools remove them. Diff cannot tell a stack that was taken down
  from one that is not applied yet, so it says so for both.
- **A stack taken out of the setup file.** The file is refused while a DNS
  entry still names the stack, with the same advice: remove the records with
  the provider's own tools, and then the entry.

On ECS on Fargate, Cloud Run and Container Apps the entry reads the stack's
state and the record `apply` keeps, not the running services. A stack
deleted by hand in the cloud's own console while its state remains still
shows its records as matching. Remove a stack's records before you take it
down.

## See whether the records still match

Nothing rewrites a record after `cloud dns apply`. When a stack's address
changes, for example a cluster's ingress Service recreated with a new IP,
its records keep the old value. Three places read each DNS entry as
`cloud dns diff` does, and none of them writes a record:

- `differently status` lists every DNS entry that names a stack under that
  stack's line.
- The local console lists every DNS entry under **Summary → Server and
  capacity → Component details**, with its records.
- On GitHub Actions, the diff job that
  [`differently setup ci github`](../stacks/ci.md#dns-entries) writes runs
  `cloud dns diff` for an entry whose zone its identity can read, and posts
  it under the stack's diff.

Each says one of four states:

| State | What it means |
| --- | --- |
| matches | The provider holds every record the entry wants. |
| differs | A record is missing or has another value, or the provider holds a record there that the entry does not write, such as a conflicting CNAME. `status` lists each record that differs and exits 1. |
| waiting | No record of the entry in its zone is known yet, for example a load balancer that is not made yet. Each note says why. |
| unknown | The provider could not be read, for example with no `CLOUDFLARE_API_TOKEN` or no sign-in in this shell. Or the stack's platform could not be read, or the entry could not be compared. The reason is given, and `status` does not fail on it. |

```text
$ differently status
...
  DNS entry acme-dev (route53, zone acme.dev): records differ: notes.acme.dev A currently points to 203.0.113.7. A record with another value changes only when the entry's replace names that value; to review the update, give the entry replace: ["203.0.113.7"]
    update notes.acme.dev A: 203.0.113.7 → 203.0.113.9 (TTL 300)
  DNS entry edge (cloudflare, zone acme.com): the provider could not be read: set CLOUDFLARE_API_TOKEN for cloudflare DNS
```

To make the records match again, edit the entry if needed. Above, that
means adding the old address to `replace`. Then run `cloud dns diff` and
`cloud dns apply` as usual. The console shows the same records and both
commands, with the setup file's path. When the records differ and a review
is possible, it shows the review value from its own read. `apply` reads the
provider again and writes only if nothing changed since that read. The
console has no button that writes a record.

`status` and the console read the provider with the token or sign-in of
the shell they run in. `-o json` adds each entry under its stack's `dns`,
with the records as `cloud dns diff -o json` gives them.

## What the commands never do

- `diff` changes nothing.
- `apply` never deletes a record. Removing an entry from the file leaves its
  records in place.
- No proxied, routed or provider-managed record is changed. New Cloudflare
  records are DNS-only.
- One review covers every record of the entry. If the provider refuses a
  write partway, apply says how many records were written, and the next diff
  gives a new review for the rest.

Route 53 and Cloud DNS apply a replacement atomically against the prior set.
Azure uses an ETag on replacement and an absence precondition on creation.
Cloudflare and Vercel read the owner again before writing a specific record
ID. Serialize other writers to the same owner on these two services, because a
competing write can arrive between the read and the write. A change the
provider accepted can take time to reach recursive resolvers. Check public
resolution and the application separately, for example with
`dig +short notes.acme.com` and `curl https://notes.acme.com/`.

## What is verified

The records each platform needs, the providers' wire formats (quoted TXT
values, Route 53 alias targets, Vercel's apex ALIAS, Cloudflare's DNS-only
creation) and the review are tested against fakes of each provider's API and
of each platform, and so are the warnings for a stack that moved or is gone.
Route 53 also runs through the real AWS CLI against a local endpoint. No
test has written to a public zone and resolved the result: that a
certificate is issued and the address answers over HTTPS is not verified yet
for any provider. No stack has moved between platforms in a real account
with a DNS entry naming it.

The states that `status` and the console give are tested against a fake
Route 53 and a fake cluster. The tests cover records not written yet, the
same records after `apply`, an Ingress whose address changed, a conflicting
record, a provider that refuses the read, and Cloudflare with no token. The
console was also checked by hand with fake `aws` and `kubectl` tools. No
GitHub workflow has run `cloud dns diff`. That the diff identities read a
zone with the rights [the CI guide](../stacks/ci.md#dns-entries) names has
not been checked against a real account.
