# Point a domain at an application

Use an existing authoritative zone and an ingress that serves your application's host. The DNS commands run on the operator's machine. Each invocation reads or changes one named entry in the version 2 setup file.

## Point the zone apex

Set the hosted zone ID, profile and address for your installation. This example points the zone itself at an IPv4 address.

```yaml
version: 2
dns:
  website:
    provider: route53
    profile: dns-operator
    zoneId: ZEXAMPLE
    zone: example.com
    host: example.com
    address: 192.0.2.10
```

```sh
differently cloud dns diff website -f differently.yaml
# Inspect the zone, owner, type, TTL and before/after values. Copy the review value.
differently cloud dns apply website -f differently.yaml --review "$REVIEW"
differently cloud dns diff website -f differently.yaml
```

The last diff should say `matches` once the provider serves the change from its management API. For machine-readable output, add `-o json`. Check public resolution and application routing separately, for example with `dig +short example.com A` and `curl https://example.com/`.

An IPv6 address produces an AAAA record. To publish both families, use two entries with the same host and one address each. A subdomain can also point to a load-balancer hostname using CNAME. A wildcard owner such as `"*.apps.example.com"` needs quotes in YAML. At the apex, supply an IP address. An AWS alias, Azure alias, Cloudflare flattened CNAME or Vercel managed apex mapping needs the provider's own configuration.

To read the address of Differently's Traefik LoadBalancer Service, replace `address` with `ingressContext: my-cluster`. Both diff and apply read the Service using `kubectl` and the named context. A missing address, a NodePort Service, or multiple advertised addresses requires an explicit `address`. A local NodePort also needs an independently reachable front end before pointing public DNS at it. [Ingress and certificates](infrastructure-file.md#ingress-and-certificates).

For outbound connections from Helm workloads, configure the stack’s `egress` policy. For sandbox traffic, configure the pool and request the matching mode. [Application egress](../stacks/deploy.md#control-outbound-traffic-from-application-pods) and [sandbox egress](opensandbox-pools.md#isolation-egress-and-credentials).

## Provider access

Set the credentials in the operator's environment. Restrict writes to the intended zone and record types or names where the provider supports it. The DNS commands use these provider interfaces directly.

| `provider` | Required scope in the entry | Operator access |
| --- | --- | --- |
| `cloudflare` | `zoneId` | Set `CLOUDFLARE_API_TOKEN`. Grant Zone Read and DNS Read for diff, and DNS Edit for apply, scoped to this zone. New records are DNS-only. [Cloudflare DNS API](https://developers.cloudflare.com/api/resources/dns/subresources/records/methods/edit/) |
| `vercel` | `teamId` | Set a team-scoped `VERCEL_TOKEN` with access to the domain's DNS records. The team ID accompanies every request. [Vercel DNS API](https://vercel.com/docs/rest-api/dns/list-existing-dns-records) |
| `route53` | `zoneId`, optional `profile` | Use AWS CLI v2 credentials with `route53:GetHostedZone` and `route53:ListResourceRecordSets` on the hosted zone. Add `route53:ChangeResourceRecordSets` for apply. [Route 53 change API](https://docs.aws.amazon.com/Route53/latest/APIReference/API_ChangeResourceRecordSets.html) |
| `google` | `project`, `managedZone` | Sign in with `gcloud` as an identity that can get the managed zone and list its record sets. Apply also needs permission to create changes and create or update record sets in that zone. [Cloud DNS changes](https://cloud.google.com/dns/docs/reference/rest/v1/changes) |
| `azure` | `subscription` (UUID), `resourceGroup` | Sign in with `az` to an identity that can list record sets in the zone and write the selected type. The access token and resource path use the named subscription. [Azure DNS record sets](https://learn.microsoft.com/en-us/rest/api/dns/record-sets/create-or-update?view=rest-dns-2018-05-01) |

## Repoint an existing record

Set `replace: 192.0.2.10` to the current address and set `address` to the new address. Diff checks the current value and prints a fresh review. Apply reads the provider again and requires that review for a write. If the desired value already matches, another apply succeeds without a write. New records use a 300-second TTL. Updates preserve the existing TTL.

Only a single simple record of the same type can be repointed. Other owners and compatible record types at this owner stay in place, including apex SOA, NS, MX and TXT. Conflicting aliases, provider-managed or proxied records, and multi-value or routed sets require provider-specific management. Keep zone registration, delegation, DNSSEC, record deletion and type conversion in the provider's own workflow. Removing an entry from the file leaves the DNS record in place.

Route 53 and Cloud DNS apply a replacement atomically against the prior set. Azure uses an ETag on replacement and an absence precondition on creation. Cloudflare and Vercel re-read the owner before writing a specific record ID. Serialize other writers to the same owner on these two services because a competing write can arrive between the read and the mutation. A change accepted by the provider can take time to reach recursive resolvers.
