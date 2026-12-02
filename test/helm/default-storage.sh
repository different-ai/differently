#!/usr/bin/env sh
set -eu

chart=deploy/helm/differently
render() {
  helm template differently "$chart" --set opensandbox.enabled=false "$@"
}
require_line() {
  if ! printf '%s\n' "$1" | grep -Fq "$2"; then
    printf 'Expected manifest to contain %s\n' "$2" >&2
    exit 1
  fi
}
refuse_line() {
  if printf '%s\n' "$1" | grep -Fq "$2"; then
    printf 'Expected manifest to omit %s\n' "$2" >&2
    exit 1
  fi
}

default=$(render)
require_line "$default" 'driver: sqlite'
require_line "$default" 'kind: PersistentVolumeClaim'
require_line "$default" 'name: differently-data'
require_line "$default" 'claimName: "differently-data"'
require_line "$default" 'helm.sh/resource-policy: keep'
refuse_line "$default" 'DIFFERENTLY_DATABASE_URL'
refuse_line "$default" 'kind: StatefulSet'

existing=$(render --set server.dataClaim=existing-data)
require_line "$existing" 'claimName: "existing-data"'
refuse_line "$existing" 'kind: PersistentVolumeClaim'

memory=$(render --set config.store.driver=memory)
require_line "$memory" 'driver: memory'
refuse_line "$memory" 'kind: PersistentVolumeClaim'

postgres=$(render --set config.store.driver=postgres --set postgresql.external.existingSecret=database-secret --set server.replicas=2)
require_line "$postgres" 'driver: postgres'
require_line "$postgres" 'DIFFERENTLY_DATABASE_URL'
refuse_line "$postgres" 'kind: PersistentVolumeClaim'
