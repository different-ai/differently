// Package stacks holds this folder's example charts for the code that ships
// one: the local console's practice mode starts a project from the notes
// example.
package stacks

import "embed"

// Notes is the notes chart with its description, as the folder notes/.
//
//go:embed all:notes
var Notes embed.FS
