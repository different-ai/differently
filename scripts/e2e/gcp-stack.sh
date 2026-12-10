#!/usr/bin/env bash
# A guarded trial of one stack on a Google Cloud project: stack-trial.sh with CLOUD gcp.
#
# Usage: scripts/e2e/gcp-stack.sh [-f FILE] PROJECT REGION [STACK]
#
# It asks before each step the cloud bills, and changes nothing without a
# yes. stack-trial.sh says every step.
set -euo pipefail
exec "$(dirname "$0")/stack-trial.sh" gcp "$@"
