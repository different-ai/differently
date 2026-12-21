#!/bin/sh
# Fails when a page people or agents read first says a database is required,
# or speaks of application stacks before it speaks of sandboxes. One server
# keeps its records in files or SQLite; only several replicas need Postgres
# (docs/adapters/stores.md), and the story starts with sandboxes
# (docs/release/stable-plan.md).
set -eu
cd "$(dirname "$0")/../.."

pages="README.md docs/README.md docs/explainer.md docs/faq.md
docs/guides/agents.md docs/guides/quickstart.md
docs/guides/pick-what-you-need.md docs/deploy/one-server.md
docs/guides/organization-onboarding.md docs/deploy/README.md
docs/deploy/docker.md docs/deploy/prerequisites.md
docs/architecture/README.md skills/differently/SKILL.md
site/pages-src/features.md site/scripts/sync-docs.mjs
site/src/pages/index.astro"
for page in $pages; do
	[ -f "$page" ] || { echo "first contact: $page is gone, update test/first-contact/check.sh"; exit 1; }
done

failed=0
# shellcheck disable=SC2086
found=$(grep -nIE \
	-e '(only|one|its) production dependency' \
	-e '[Pp]rovide Postgres\*\*' \
	-e '(needs|requires|need|require) (a |an )?(Postgres|PostgreSQL)([ ,.]|$)' \
	-e '[Kk]eeps (its )?state in Postgre' \
	-e "'(cluster, )?Postgres(,| and)" \
	-e 'Cluster, Postgres' $pages | grep -vE 'replicas' || true)
if [ -n "$found" ]; then
	failed=1
	printf 'a first-contact page says a database is required. One server needs none:\n%s\n\n' "$found"
fi

# The first line that names each subject, below any front matter or imports.
for page in README.md skills/differently/SKILL.md docs/guides/agents.md docs/explainer.md; do
	sandbox=$(grep -niE 'sandbox' "$page" | head -1 | cut -d: -f1)
	stack=$(grep -niE 'application stack|helm chart|deploys? (your |an )?application' "$page" | head -1 | cut -d: -f1)
	if [ -n "$stack" ] && [ "${sandbox:-999999}" -gt "$stack" ]; then
		failed=1
		echo "$page speaks of applications (line $stack) before sandboxes (line ${sandbox:-none})"
	fi
done

[ "$failed" -eq 0 ] || exit 1
echo "first contact: ok"
