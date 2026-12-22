// Package compose embeds the Compose file for one Docker host, so that
// `differently up` starts the same stack docs/deploy/docker.md describes.
package compose

import _ "embed"

// File is compose.yaml as it was when this program was built.
//
//go:embed compose.yaml
var File []byte
