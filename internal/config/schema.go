package config

import (
	"encoding/json"
	"fmt"
	"os"
)

// Schema is the newest layout of config.json this build reads. Raise it
// when a change means an older Pylon would misread the file (not for new
// settings an older one can safely ignore), and say why in Needs.
//
//	1: up to 0.7.0
//	2: 0.8.0, folder and SMB targets (an older Pylon would take them for S3)
const Schema = 2

// Needs is the oldest layout that reads c correctly, and what needs it.
// Going back to a Pylon that reads an older layout is refused.
func (c Config) Needs() (int, string) {
	for _, t := range c.Targets {
		if t.KindOf() != TargetS3 {
			return 2, fmt.Sprintf("the %s target %q needs Pylon 0.8.0 or later", t.KindOf(), t.Name)
		}
	}
	return 1, ""
}

// NeedsFile reads a config.json without its key (secrets aren't needed to
// tell its layout) and says which layout it needs.
func NeedsFile(path string) (int, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, "", err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return 0, "", fmt.Errorf("parse %s: %w", path, err)
	}
	n, why := c.Needs()
	return n, why, nil
}
