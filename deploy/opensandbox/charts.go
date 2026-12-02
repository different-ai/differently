// Package opensandbox embeds OpenSandbox's own Helm charts, vendored at a
// pinned commit, for the install wizard's Install OpenSandbox step.
package opensandbox

import "embed"

// Files holds charts/base, charts/controller and charts/server.
//
//go:embed all:charts
var Files embed.FS
