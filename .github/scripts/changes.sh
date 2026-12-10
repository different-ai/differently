#!/bin/sh
# Says which CI jobs a pull request into pre-release needs, from the paths it
# changes (one per line on stdin), as name=true|false lines for
# $GITHUB_OUTPUT. `--all` says every job, which is what pushes, merge queues
# and release pull requests into main get.
#
# Fail closed: a path no rule below names asks for everything (full). Only
# paths known to reach nothing but their own job are narrowed, and the push to
# pre-release after the merge runs everything anyway.
#
#   full         every Go, Postgres, cluster, Docker host, image, Helm and
#                infrastructure job
#   go           the Go unit tests, vet and cross-build only: the local
#                console's files (embedded in the CLI) and the setup-file
#                guide (its example is a test input)
#   console      console/
#   sdk_typescript, sdk_python
#   codeql-<language>  which CodeQL analyses to run (codeql.yml)
set -eu

full=false go=false console=false sdk_typescript=false sdk_python=false
site=false workflows=false

if [ "${1:-}" = "--all" ]; then
	full=true
else
	while IFS= read -r f; do
		[ -n "$f" ] || continue
		case "$f" in
		console/*) console=true ;;
		site/*) site=true ;;
		sdk/typescript/*) sdk_typescript=true ;;
		sdk/python/*) sdk_python=true ;;
		cmd/differently/localconsole/*) go=true ;;
		docs/guides/setup-file.md) go=true ;;
		docs/*) ;;
		skills/*) ;; # served and checked by the site workflow, like docs/
		.github/ISSUE_TEMPLATE/* | .github/PULL_REQUEST_TEMPLATE.md | .github/dependabot.yml) ;;
		# Workflows ci.yml does not run. A change to ci.yml or this script is full.
		.github/workflows/site.yml | .github/workflows/codeql.yml | .github/workflows/release.yml | \
			.github/workflows/helm-deployment.yml | .github/workflows/sync-pre-release.yml) workflows=true ;;
		*/*) full=true ;; # anything else in a folder, Markdown in testdata included
		*.md) ;;          # README.md, CHANGELOG.md, CONTRIBUTING.md ...
		*) full=true ;;
		esac
	done
fi

if [ "$full" = true ]; then
	go=true console=true sdk_typescript=true sdk_python=true site=true workflows=true
fi

js=false
if [ "$go" = true ] || [ "$console" = true ] || [ "$sdk_typescript" = true ] || [ "$site" = true ]; then
	js=true
fi

cat <<EOF
full=$full
go=$go
console=$console
sdk_typescript=$sdk_typescript
sdk_python=$sdk_python
codeql-go=$go
codeql-javascript-typescript=$js
codeql-python=$sdk_python
codeql-actions=$workflows
EOF
