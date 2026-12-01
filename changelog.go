// Package pylon holds files from the repository root that the binary embeds.
package pylon

import _ "embed"

// Changelog is CHANGELOG.md as it was when this binary was built, so the
// in-app changelog always matches the running version, even offline.
//
//go:embed CHANGELOG.md
var Changelog string
