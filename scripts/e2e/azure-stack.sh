#!/usr/bin/env bash
# A guarded trial of one stack on a Azure subscription: stack-trial.sh with CLOUD azure.
#
# Usage: scripts/e2e/azure-stack.sh [-f FILE] SUBSCRIPTION REGION [STACK]
#
# It asks before each step the cloud bills, and changes nothing without a
# yes. stack-trial.sh says every step.
set -euo pipefail
exec "$(dirname "$0")/stack-trial.sh" azure "$@"
