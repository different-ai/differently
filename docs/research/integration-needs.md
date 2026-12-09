# Needs an organization already runs: model access, sign-in, provisioning and mail (2026-12-08)

**A design, not a feature.** No Differently reads the need types on this
page. It proposes how the [chart contract](../stacks/chart-contract.md)
could cover the systems a company already runs and an application has to be
connected to: its model gateway, its identity provider, its directory and
its mail server. OpenWork is the application this was read against, and
would be the first to implement it. Nothing in OpenWork was changed.

## Summary

- A database is a need Differently can create. These are needs it cannot:
  they belong to the company, and someone other than the person installing
  usually runs them.
- Today each is connected after the deployment, by hand, in the
  application's own screens, from a guide written per vendor. OpenWork has
  seven such guides for sign-in and provisioning alone.
- Every guide is the same four facts in prose: which protocol, what the
  application is given, what the other system must be told about the
  application, and how to tell that it works.
- The protocols are standards already. The deployment side has none: how an
  application declares the need, what it is handed, and what the other side
  is told.
- The proposal is four need types, one new block (`registration`), a check
  for each type, and one rule for the application.
- Model access has one more way to be met than the rest. Where the models
  are the cloud's own (Amazon Bedrock, Vertex AI, Azure OpenAI), the stack
  identity is granted them and no key exists.

## What OpenWork does today

Read in OpenWork's repository at `cf47f55` (2026-12-02), the commit the
[OpenWork example](../../examples/stacks/openwork/README.md) uses. Nothing
was run.

| Need | What OpenWork has | Where it is set |
|---|---|---|
| Model access | Its own AI Gateway in front of the model providers and of other gateways: OpenAI, Anthropic, Amazon Bedrock, Google Vertex AI, Azure OpenAI, OpenRouter, LiteLLM, TrueFoundry and more. A provider takes one credential for the organization or each person's own. | Its dashboard or its API, once it runs. For its sandboxes alone, three settings at start: a provider, a list of models and a key (`DEN_SANDBOX_GATEWAY_*`). |
| Sign-in | OpenID Connect and SAML, one connection for each organization. | Its dashboard or its API. Guides for Microsoft Entra, Okta, Google Workspace and any OpenID Connect provider. |
| Provisioning | SCIM 2.0 at `/api/auth/scim/v2`, with a bearer token made in the dashboard and shown once. | Its dashboard or its API. Guides for Microsoft Entra, Okta and Google Workspace. |
| Mail | SMTP. | Keys of the chart's Secret: already part of the deployment. |
| Outbound access | A list of the 36 hosts it may call, each with what stops working when the host is blocked. | A file in its repository, `docs/enterprise/outbound-access.json`. |

Two things follow from the table.

**Mail is the only one in the deployment.** The other three exist only in
the database once someone has clicked through them. A second installation,
a staging copy or a restore starts without them.

**Sign-in takes two passes between two people.** The identity provider's
administrator creates an application and hands over an issuer and a secret.
The guides have the person installing save them in OpenWork and then copy
the address the identity provider must send people back to, which goes back
to the administrator. For SAML that address carries an ID that OpenWork
generates.

## The standards under each

| Part | Standard | State on 2026-12-08 |
|---|---|---|
| Sign-in | OpenID Connect Core and Discovery; SAML 2.0 with its Metadata | Final for years. |
| Provisioning | SCIM 2.0 (RFC 7643 and RFC 7644) | Final since 2015. |
| Both, as one enterprise profile | OpenID's IPSIE: levels for sign-in on OpenID Connect and for account lifecycle on SCIM | Drafts. |
| Model requests | OpenAI Chat Completions and Anthropic Messages, by use; Open Responses, an open specification with compliance tests | Open Responses launched in January 2026. One outlet reports it was donated to a Linux Foundation body in October. |
| Model names | models.dev | A catalogue people use, not a standard. |
| Routing to models in a cluster | Gateway API Inference Extension; the Kubernetes AI Gateway Working Group | The first is generally available. The second has proposals. Both are for clusters. |
| Handing a connection to a workload | Service Binding Specification for Kubernetes | Stable, for clusters, with no type for any need here. |
| Mail | SMTP submission (RFC 6409), with STARTTLS or TLS from the first byte (RFC 8314) | Final. |
| Usage of models | OpenTelemetry's GenAI conventions | Still marked Development. |

Each row says how two systems talk once they are connected. None says how
an application declares the need, on a cluster or without one. That is what
the [description](../stacks/chart-contract.md#6-the-description-file-says-the-rest)
is for.

## The proposal

### Four need types

| `type` | `api` | The application is given | The other side is told |
|---|---|---|---|
| `modelGateway` | `openai`, `openai-responses`, `anthropic`; a cloud's own: `bedrock`, `vertex`, `azure-openai` | `url`, `api`, `key`\*, `models`. With a cloud's own `api`: `region`, and no key. | Nothing. |
| `identityProvider` | `oidc`, `saml` | With `oidc`: `issuer`, `clientId`, `clientSecret`\*. With `saml`: `metadataUrl`, or `issuer`, `entryPoint` and `certificate`. Either: `domains`. | With `oidc`: `redirectUri`. With `saml`: `entityId`, `acsUrl`, `metadataUrl`. Either: `signInUrl`, `attributes`. |
| `provisioning` | `scim` | `token`\*, generated like any other key. | `baseUrl` and the token. |
| `mail` | `smtp` | `host`, `port`, `username`, `password`\*, `tls`, `from` | Nothing. |

\* A Secret key only, as with [a bucket's keys](../stacks/chart-contract.md#a-bucket).

`api` works as it does on a bucket. The description lists the protocols the
application speaks. The entry in the setup file says which one this
installation has, and the chart is handed that as the `api` field. Each
name points at one public specification, so a model gateway or an identity
provider either speaks it or does not.

Every type is met by `existing:`, as a mapping. Differently creates no
model gateway, identity provider, directory or mail server. Model access
alone can be met in two more ways ([below](#model-access-three-ways)).

The type is `modelGateway` and not `gateway` because Differently already
has a browser gateway and an S3 gateway, and writes the word with its
qualifier every time ([vocabulary](../vocabulary.md)).

### What the other side is told

A need can carry a `registration` block: the values someone has to enter in
the other system. Each is one of the application's addresses with a fixed
path. The addresses come from the setup file, so `differently diff` can
print them before anything is deployed, and the administrator of the
identity provider does their part once.

### A check for each type

Each protocol has its own way to ask whether the other end is there.

| Need | The check | When |
|---|---|---|
| `identityProvider`, `oidc` | The issuer publishes its configuration at `/.well-known/openid-configuration`, and the issuer in it is the one given. | `diff` and `apply` |
| `identityProvider`, `saml` | The metadata parses, and its signing certificate has not expired. A certificate with under 30 days left is a warning. | `diff` and `apply` |
| `modelGateway` | The gateway lists its models with the key, and each model named is among them. | `diff` and `apply` |
| `mail` | The server answers, takes TLS and accepts the user name and password. Nothing is sent. | `diff` and `apply` |
| `provisioning` | The application answers a SCIM request with the token and refuses one without it. | After the deployment |

A check that cannot reach a private address from where the CLI runs says
so. It does not count as a failure. For a cloud's own model service the
grant is in the plan like any other, and how to ask whether the account may
use each model is still to choose.

### The application's part

One rule would join the contract: **a connection given at start is the
connection.**

- The application reads it from chart values and Secret keys at every
  start. Differently never calls the application's API and holds no
  administrator account in it.
- Changing the setup file and applying changes the connection. The
  application shows it as set by the deployment and does not let it be
  edited in its screens.
- The paths the other side is told are fixed. None carries a generated ID.
- When sign-in moves to an identity provider, one way in stays for a named
  owner. A wrong issuer must not lock everyone out.
- An application with many organizations applies it to the one organization
  the installation is for. Connections that customers of a hosted service
  make for themselves stay in its screens.

### Model access, three ways

| How | In the entry | What happens | The application is given |
|---|---|---|---|
| A model gateway you run | `existing:` with `url`, `api`, `key` and `models` | Nothing is created. | The address, the protocol, the key and the model names. |
| The cloud's own model service | `provider: managed` | The stack identity is granted the models named. No key exists. | `api` naming the cloud's API, `region` and the model names. |
| A model gateway that is another stack | `stack:` and its name | The need is pointed at that stack's address, with a key of its own there. | As with one you run. |

### The cloud's own model service

| Target | `api` | The stack identity is granted |
|---|---|---|
| AWS | `bedrock` | `bedrock:InvokeModel` and `bedrock:InvokeModelWithResponseStream` on each model named and its inference profile |
| Google Cloud | `vertex` | The Vertex AI User role (`roles/aiplatform.user`) on the project |
| Azure | `azure-openai` | The Cognitive Services OpenAI User role on the resource |

This is a bucket's `azure-blob` again. An application that lists the
cloud's API in its `api` is handed the service itself and signs with the
stack identity, which a container service attaches and a cluster federates
to [the application's service account](../stacks/chart-contract.md#the-applications-service-account).
An application that lists only wire protocols is never handed a cloud's
API. It takes a model gateway, or on AWS the address in the second point
below.

```yaml
# stack.yaml: the application speaks Amazon Bedrock's API as well
needs:
  models:
    type: modelGateway
    api: [anthropic, openai-responses, bedrock]
```

```yaml
# differently.yaml, on an AWS target
stacks:
  notes:
    needs:
      models:
        provider: managed
        models: [MODEL_ID]         # the model's ID as Amazon Bedrock names it
```

- The grant names models, and a model taken out of the list loses its
  grant at the next apply. On Google Cloud the role covers the project's
  models, which is wider than the list.
- Amazon Bedrock also serves OpenAI's Chat Completions and Responses at an
  address of its own, with a Bedrock API key. That fits `existing:` with
  `api: openai`. AWS's guidance for production is short-term keys, which
  last at most 12 hours, so a key kept by reference there is a long-term
  one, and the stack identity is the better answer.
- On Azure the models live in a resource with deployments of its own.
  Whether Differently makes that resource or is pointed at one is
  [open](#open-questions).

### A model gateway as a stack: LiteLLM

LiteLLM is the model gateway used as the example here. Its proxy serves all
three wire protocols (`/v1/chat/completions`, `/v1/responses` and
`/v1/messages`), and makes keys with a master key, each limited to named
models and a budget. Its keys need a Postgres database.

Deployed as a stack, each of those is something the description already
has, except the last line:

```yaml
# stack.yaml for a LiteLLM chart: a sketch
needs:
  database: {type: postgres, version: "17"}
  upstream:
    type: modelGateway
    api: [bedrock, vertex, azure-openai, openai, anthropic]
secret:
  keys:
    DATABASE_URL:       {need: database}
    LITELLM_MASTER_KEY: {generate: 32-bytes, rotate: restart}
provides:
  models:
    type: modelGateway
    api: [openai, openai-responses, anthropic]
    url: {address: web}
```

`provides` is new: what a stack offers to the needs of other stacks. With
the `upstream` need met by Amazon Bedrock, the chain is the application,
then LiteLLM, then Bedrock, and no cloud key exists anywhere in it. How the
model names become LiteLLM's own list of models is its chart's business
and is left out of the sketch.

Issuing a key is what a stack that provides needs and no other stack does.
LiteLLM makes one through its API with the master key. Either Differently
makes that one call, as LiteLLM's description says how, or the chart runs a
job that does. Until that is settled, a LiteLLM stack is met as
`existing:`, with a key the person installing makes in it.

### Where Differently stops

- It does not configure the model gateway: routes, budgets, model groups
  and a credential for each person stay its own or the application's.
- It gives no person a sign-in to a model service (AWS IAM Identity Center,
  a Google or Microsoft account). That stays the application's.
- Which models an account may use, and its quotas, stay the account
  owner's.
- It does not configure the identity provider, and maps no group to a role.
- It defines no format for usage until OpenTelemetry's is stable.
- It defines no protocol. Each type names existing ones.

## An example

The `notes` application of the contract, with a model gateway it always
needs and two parts a company can turn on. `registration`, and `path` on an
address, are new. The rest is the description as it is today.

```yaml
# stack.yaml, written by the chart's author
needs:
  models:
    type: modelGateway
    api: [anthropic, openai-responses]
values:
  models.url:      {need: models, field: url}
  models.protocol: {need: models, field: api}
  models.names:    {need: models, field: models}
secret:
  keys:
    MODELS_KEY: {need: models, field: key}
parts:
  sso:
    description: Sign in with your company's identity provider.
    needs:
      signIn:
        type: identityProvider
        api: [oidc, saml]
        registration:
          redirectUri: {address: web, path: /auth/callback}
          entityId:    {address: web}
          acsUrl:      {address: web, path: /auth/saml/acs}
          attributes:  [email, name]
    values:
      auth.protocol: {need: signIn, field: api}
      auth.issuer:   {need: signIn, field: issuer}
      auth.clientId: {need: signIn, field: clientId}
    keys:
      AUTH_CLIENT_SECRET: {need: signIn, field: clientSecret}
  scim:
    description: Let your directory add and remove people.
    requires: [sso]
    needs:
      directory:
        type: provisioning
        api: [scim]
        registration:
          baseUrl: {address: web, path: /scim/v2}
    keys:
      SCIM_TOKEN: {need: directory, field: token}
```

```yaml
# differently.yaml, written by the person installing
stacks:
  notes:
    inputs: {address: notes.acme.com}
    parts: [sso, scim]
    needs:
      models:
        existing:
          url: https://llm.acme.internal/v1
          api: anthropic
          key: env:ACME_LLM_KEY
          models: [claude-sonnet-5-5]
      signIn:
        existing:
          api: oidc
          issuer: https://login.acme.com
          clientId: notes-production
          clientSecret: env:NOTES_SSO_SECRET
          domains: [acme.com]
```

What `differently diff` could then say. A sketch, not output:

```text
notes: needs
  models     a model gateway you run (anthropic), https://llm.acme.internal/v1
             checked: it answers and lists claude-sonnet-5-5
  signIn     your identity provider (OpenID Connect), https://login.acme.com
             checked: it publishes its configuration and signing keys
             enter there:  Redirect URI   https://notes.acme.com/auth/callback
  directory  provisioning by SCIM 2.0
             enter there:  Tenant URL     https://notes.acme.com/scim/v2
                           Secret token   generated at apply
```

## OpenWork as the first implementation

What each type would take. Every change in OpenWork needs its owner's
go-ahead, and none has been made.

| Need | Works with OpenWork as it is | A change in OpenWork |
|---|---|---|
| `mail` | Everything. The example's six mail settings become one need, with the same chart. | None. |
| `modelGateway` | The runner already takes a model and one of `anthropic`, `openai` and `openai-responses` from chart values. | Den reads one provider with an organization credential at start, as it reads three such settings for its sandboxes. The second `apply` the example needs today goes away only if the runner can then name a model without the alias the gateway generates. Its guides give Amazon Bedrock access keys or a Bedrock API key; taking the stack identity would be a further change, not looked for in its code. |
| `identityProvider` | Single-organization mode already names the organization at deployment (`config.tenancy`). | Den reads the connection at start, and the SAML address stops carrying the organization's generated ID. |
| `provisioning` | The endpoint is a fixed path already. | Den accepts a token from the Secret beside the ones made in its dashboard. |

OpenWork's gateway connects a LiteLLM proxy in three ways: one key for the
organization, each person's own key, or keys OpenWork makes with an
administrator's key. The need covers the first. The other two stay
OpenWork's.

## Phases

1. **`mail` and `modelGateway`, met by `existing:`.** The types, their
   fields and their checks. OpenWork's example moves its mail part to the
   need with no change in OpenWork. A second application that is not
   OpenWork takes a model gateway, so the type is not shaped by one
   application.
2. **The cloud's own model service.** `api: bedrock` and the grant on the
   stack identity on AWS first, then Vertex AI and Azure.
3. **`registration`, `identityProvider` and `provisioning`.** These need
   the application's part, so they wait for the changes in OpenWork.
4. **A stack that provides a need.** `provides`, LiteLLM deployed as a
   stack, and a key issued to each stack that uses it.
5. **The health job repeats the checks**, so an expiring SAML certificate
   is reported before sign-in breaks.
6. **The application's outbound list in the description**, so a stack's
   [`egress`](../stacks/deploy.md#control-outbound-traffic-from-application-pods) can be proposed from it with the hosts
   of the needs it was given.
7. **Configuring the identity provider itself**, with Terraform where its
   vendor has a provider. Not examined for this page.

To become something other vendors implement, the types need a page of
their own with a version, and two implementations of each: two applications
that take a model gateway, and two gateways that meet it.

## Open questions

- One list of models for a need, or a model for each named role the
  application has (OpenWork's runner wants one model of its own).
- Where a check runs when the address is private: from the CLI, or from a
  job inside the target.
- How the person installing reads the generated SCIM token to enter it at
  the identity provider. This page found no command that prints a
  generated key.
- Whether SAML takes a certificate at all, or only a metadata address, so
  that a rotated certificate is followed and not pasted again.
- A key for each project's sandboxes. Only some gateways can issue a
  scoped key, so this is a second step after a single key by reference.
  LiteLLM can, which makes it the place to try it.
- How a stack that provides a model gateway issues a key: a call
  Differently makes, or a job of the chart.
- On Azure, whether Differently makes the resource and its deployments or
  is pointed at one.
- On Google Cloud, whether the grant can be narrowed from the project to
  the models named.

## What was not verified

- The specifications of OpenID Connect, SAML, SCIM and SMTP were not read
  again for this page. The fields and checks above are from how they are
  known to work.
- The state of IPSIE, of Open Responses and of the Kubernetes work is as
  search results reported it on 2026-12-08. The pages themselves were not
  read in full.
- Whether a model gateway that speaks `openai-responses` can list its
  models was not checked, so the check for that `api` is open.
- OpenWork's code and guides were read at `cf47f55`. Nothing was run.
- No Terraform provider for an identity provider was examined.
- What AWS, Google Cloud, Microsoft and LiteLLM document is as search
  results reported it on 2026-12-08. The pages were not read in full, and
  no grant was applied in any account.
- Whether LiteLLM's Helm chart meets the chart contract was not checked.

## Sources

Standards and proposals:

- OpenID Connect Discovery: <https://openid.net/specs/openid-connect-discovery-1_0.html>
- SAML 2.0 Metadata: <https://docs.oasis-open.org/security/saml/v2.0/saml-metadata-2.0-os.pdf>
- SCIM protocol, RFC 7644: <https://www.rfc-editor.org/rfc/rfc7644>
- IPSIE, sign-in level 1 on OpenID Connect (draft): <https://openid.net/specs/ipsie-openid-connect-sl1-profile-1_0.html>
- IPSIE, account lifecycle on SCIM (draft): <https://openid.github.io/ipsie-scim-al1/draft-ipsie-scim-al1-profile.html>
- SCIM interoperability profile (draft): <https://datatracker.ietf.org/doc/draft-zollner-scim-interop-profile/>
- Open Responses: <https://openresponses.org/>
- The report of its donation: <https://thenewstack.io/openai-donates-open-responses/>
- models.dev: <https://github.com/sst/models.dev>
- Gateway API Inference Extension: <https://raw.githubusercontent.com/kubernetes-sigs/gateway-api-inference-extension/main/README.md>
- Kubernetes AI Gateway Working Group: <https://www.kubernetes.io/blog/2026/03/09/announcing-ai-gateway-wg/>
- Its proposal for egress gateways: <https://github.com/kubernetes-sigs/ai-gateway/blob/main/proposals/10-egress-gateways.md>
- Service Binding Specification for Kubernetes: <https://servicebinding.io/spec/core/1.1.0/>
- OpenTelemetry GenAI conventions: <https://opentelemetry.io/docs/specs/semconv/gen-ai/gen-ai-spans/>

Model services and LiteLLM:

- Amazon Bedrock, Chat Completions API: <https://docs.aws.amazon.com/bedrock/latest/userguide/inference-chat-completions.html>
- Amazon Bedrock, Responses API: <https://docs.aws.amazon.com/bedrock/latest/userguide/bedrock-mantle.html>
- Amazon Bedrock, identity-based policy examples: <https://docs.aws.amazon.com/bedrock/latest/userguide/security_iam_id-based-policy-examples.html>
- Amazon EKS, an identity for each agent with EKS Pod Identity: <https://docs.aws.amazon.com/eks/latest/userguide/agents-identity-agent.html>
- AWS, a model gateway with Amazon Bedrock and LiteLLM on Fargate: <https://aws.amazon.com/blogs/machine-learning/building-a-self-service-llm-gateway-with-amazon-bedrock-and-litellm/>
- AWS, short-term Bedrock API keys: <https://aws.amazon.com/blogs/machine-learning/run-nvidia-nemotron-and-openai-gpt-oss-models-on-amazon-bedrock-in-aws-govcloud-us/>
- Google Cloud, authenticate to Vertex AI: <https://cloud.google.com/vertex-ai/docs/authentication>
- Google Cloud, an application on GKE with Vertex AI: <https://docs.cloud.google.com/kubernetes-engine/docs/tutorials/agentic-adk-vertex>
- Microsoft, keyless connections with Azure OpenAI: <https://learn.microsoft.com/en-us/azure/developer/ai/keyless-connections>
- Microsoft, Azure OpenAI from AKS: <https://learn.microsoft.com/en-us/azure/aks/open-ai-secure-access-quickstart>
- LiteLLM, virtual keys: <https://docs.litellm.ai/docs/proxy/virtual_keys>
- LiteLLM, supported endpoints: <https://docs.litellm.ai/docs/supported_endpoints>
- LiteLLM, `/v1/messages`: <https://docs.litellm.ai/docs/anthropic_unified/>
- LiteLLM, Amazon Bedrock: <https://docs.litellm.ai/docs/providers/bedrock>

OpenWork, in <https://github.com/different-ai/openwork> at `cf47f55`:

- `packages/docs/ai-gateway/provider-support.mdx`, `litellm.mdx` and `truefoundry.mdx`
- `packages/docs/cloud/sso-oidc.mdx`, and the `sso-*` and `scim-*` guides beside it
- `docs/microsoft-entra-sso-scim.md`
- `ee/apps/den-api/src/routes/org/sso.ts` and `ee/apps/den-api/src/env.ts`
- `packaging/helm/openwork-ee/README.md`
- `docs/enterprise/outbound-access.json`
