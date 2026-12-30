package static

import "embed"

// Files contains the static assets served by the web frontend.
//
//go:embed *
var Files embed.FS
