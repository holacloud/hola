// Package hola holds the documents of the hola CLI that are embedded in the
// binary (the agent guide printed by `hola docs` and served by `hola mcp`).
package hola

import _ "embed"

// AgentsGuide is AGENTS.md: the guide for AI agents using hola.
//
//go:embed AGENTS.md
var AgentsGuide string
