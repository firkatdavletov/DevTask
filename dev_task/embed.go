// Package assets embeds the same copy helper distributed with the Python CLI.
package assets

import _ "embed"

//go:embed copy-worktree-local.sh
var CopyWorktreeLocal string
