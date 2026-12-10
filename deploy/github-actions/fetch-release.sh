#!/usr/bin/env bash
set -euo pipefail

: "${RUNNER_TEMP:?Set RUNNER_TEMP}"
base="https://github.com/different-ai/differently/releases/download"

download() {
  local version=$1 asset=$2 path=$3 digest=$4
  [[ "$digest" =~ ^[a-f0-9]{64}$ ]]
  curl -fsSL --retry 3 --output "$path" "$base/v$version/$asset"
  printf '%s  %s\n' "$digest" "$path" | shasum -a 256 -c -
}

for artifact in "$@"; do
  case "$artifact" in
    chart)
      : "${CHART_VERSION:?Set CHART_VERSION}" "${CHART_SHA:?Set CHART_SHA}"
      if [[ -n "${CHART_PATH:-}" ]]; then
        cp -- "$CHART_PATH" "$RUNNER_TEMP/differently.tgz"
      else
        download "$CHART_VERSION" "differently-${CHART_VERSION}.tgz" "$RUNNER_TEMP/differently.tgz" "$CHART_SHA"
      fi
      ;;
    cli)
      : "${CLI_VERSION:?Set CLI_VERSION}"
      archive="differently_v${CLI_VERSION}_linux_amd64"
      download "$CLI_VERSION" "$archive.tar.gz" "$RUNNER_TEMP/differently.tar.gz" "${CLI_SHA:?Set CLI_SHA}"
      tar -xzOf "$RUNNER_TEMP/differently.tar.gz" "$archive/differently" > "$RUNNER_TEMP/differently"
      chmod 0755 "$RUNNER_TEMP/differently"
      ;;
    *) exit 2 ;;
  esac
done
