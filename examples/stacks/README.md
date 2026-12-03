# Applications from a Helm chart

Two examples of an application packaged so Differently can deploy it beside
the sandboxes. Both are about the [chart contract](../../docs/stacks/chart-contract.md):
six things a Helm chart has to do, checked by `differently chart check`.

| Example | What it is |
|---|---|
| [notes](notes/) | The smallest chart that meets the contract: a made-up application with one service, a migration and a MySQL it can run itself or be given. Copy it. The tests check it with the real Helm. |
| [openwork](openwork/) | The description file OpenWork's own chart would carry, the three ways a company would ask for OpenWork in its setup file, and what the check found in OpenWork's chart. |

Only the check exists today. `differently apply` does not deploy a chart
yet, and the `stacks` entries in these setup files are a proposal.

```bash
differently chart check examples/stacks/notes
```
