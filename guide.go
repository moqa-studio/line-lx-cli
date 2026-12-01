package main

import _ "embed"

// guide is the agent's guide, `line-lx guide`: built into the binary, so it always matches its commands.
//
//go:embed guide.md
var guide string
