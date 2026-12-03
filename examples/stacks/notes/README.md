# notes: the smallest conforming chart

A made-up application: one web service, a schema migration, and MySQL. The
images do not exist. The chart is real Helm and renders, and it is here to
be copied and to keep the [chart contract](../../../docs/stacks/chart-contract.md)
honest: the tests run `differently chart check` on it with the real Helm.

```bash
differently chart check examples/stacks/notes
```

| The contract asks | Where this chart does it |
|---|---|
| 1. Secrets come from an existing Secret | [templates/_helpers.tpl](templates/_helpers.tpl) reads `DATABASE_URL`, `SESSION_SECRET` and `ENCRYPTION_KEY` by `secretKeyRef` from the Secret named in `secret.existingSecret`. [templates/secret.yaml](templates/secret.yaml) makes a Secret only when that name is empty. |
| 2. A bundled database can be switched off | [templates/mysql.yaml](templates/mysql.yaml) is rendered only while `mysql.enabled` is true. |
| 3. The migration runs before the upgrade | [templates/migrate.yaml](templates/migrate.yaml) is a `pre-upgrade` hook Job that reads the database from the same Secret. |
| 4. Every service has a health check | The `readinessProbe` in [templates/web.yaml](templates/web.yaml). |
| 5. Images are pinned | `image.digest` in [values.yaml](values.yaml): each chart version names one build. |
| 6. The description file | [stack.yaml](stack.yaml). |

A plain `helm install` still works on its own: with no values the chart
makes its Secret and runs its MySQL. Meeting the contract takes nothing away
from people who use Helm directly.
