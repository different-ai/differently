// Package helm embeds the first-party chart in release tooling.
package helm

import "embed"

// Files contains the chart used by the install wizard.
//
//go:embed all:differently
var Files embed.FS
