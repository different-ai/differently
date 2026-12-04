// Package starter embeds the pinned OpenWork Den evaluation used by the local console.
package starter

import _ "embed"

//go:embed differently.yaml
var Setup []byte

//go:embed stack.yaml
var Description []byte
