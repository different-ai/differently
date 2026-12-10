package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// The markers are local to the guest. Even overlapping CLI and browser
// status reads can only start the configured argv once in that sandbox.
const prepareDemoScript = `
state="/tmp/.differently-demo-$1"
shift
test ! -f "$state/ready" || exit 0
test ! -f "$state/failed" || exit 1
if ! mkdir -m 700 "$state" 2>/dev/null; then
  test -f "$state/ready" && exit 0
  test -f "$state/failed" && exit 1
  test -d "$state" && exit 75
  exit 1
fi
if "$@"; then
  : > "$state/ready"
else
  : > "$state/failed"
  exit 1
fi
`

func prepareDemo(ctx context.Context, c *client.Client, sb api.Sandbox, demo api.Demo) (bool, error) {
	if len(demo.Command) == 0 {
		return true, nil
	}
	commands := slices.Clone(demo.Command)
	region := sb.Region
	if region == "" {
		region = "Not reported"
	}
	for i, arg := range commands {
		switch arg {
		case "{sandboxId}":
			commands[i] = sb.ID
		case "{pool}":
			commands[i] = sb.Pool
		case "{region}":
			commands[i] = region
		}
	}
	result, err := c.Exec(ctx, sb.ID, api.ExecRequest{
		Args:           append([]string{"/bin/sh", "-c", prepareDemoScript, "differently-demo", demo.ID}, commands...),
		TimeoutSeconds: min(demo.TTLSeconds, 110),
	})
	if err != nil {
		return false, fmt.Errorf("could not prepare the demo workload: %w", err)
	}
	switch result.ExitCode {
	case 0:
		return true, nil
	case 75:
		return false, nil
	default:
		return false, fmt.Errorf("the configured demo workload could not start. Stop the demo and check its template")
	}
}
