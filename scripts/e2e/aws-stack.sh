#!/usr/bin/env bash
# A guarded trial of one stack on an AWS account: stack-trial.sh with CLOUD aws.
#
# Usage: scripts/e2e/aws-stack.sh [-f FILE] ACCOUNT REGION [STACK]
#
# It asks before each step the cloud bills, and changes nothing without a
# yes. stack-trial.sh says every step.
set -euo pipefail
exec "$(dirname "$0")/stack-trial.sh" aws "$@"
