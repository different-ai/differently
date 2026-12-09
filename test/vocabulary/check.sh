#!/bin/sh
# Fails when a word docs/vocabulary.md says not to use is in the docs or on a
# screen. Each line below is: an extended regular expression, a tab, and the
# word to use. Add a line here when the vocabulary rules a word out.
#
# Checked: what people read. The changelog's history is not.
set -eu
cd "$(dirname "$0")/../.."

paths="docs README.md install.sh skills site/src site/scripts cmd
internal/dashboard/static console/src console/README.md sdk/typescript/README.md
sdk/python/README.md deploy/helm/differently/values.yaml"

unused=$(cat <<'EOF'
[Ll]ocal admin([^i]|$)	local console
[Ll]ocal management	local console
[Ss]etup wizard	install wizard
[Ii]nstallation wizard	install wizard
[Dd]eployment summary	installation summary
[Pp]roject folder	setup folder
[Pp]roject file	setup file
--project-file	--setup-file
(^|[^-])[Mm]anaged project	managed installation
differently project move	differently installation move
[Cc]ompute pool	execution pool
(^|[^A-Za-z-])[Ss]andbox pool	execution pool (or just pool)
>Tenants<	Organizations
"Tenants"	Organizations
[Oo]rchestrator	server
differently summary	differently console
EOF
)

failed=0
tab=$(printf '\t')
while IFS="$tab" read -r pattern use; do
	[ -n "$pattern" ] || continue
	# shellcheck disable=SC2086
	found=$(grep -rnIE --exclude=vocabulary.md --exclude-dir=node_modules -e "$pattern" $paths 2>/dev/null |
		grep -vE 'Fast Sandbox pool' || true)
	if [ -n "$found" ]; then
		failed=1
		printf 'not in the vocabulary /%s/: say "%s" (docs/vocabulary.md)\n%s\n\n' "$pattern" "$use" "$found"
	fi
done <<EOF
$unused
EOF

if [ "$failed" -ne 0 ]; then
	exit 1
fi
echo "vocabulary: ok"
