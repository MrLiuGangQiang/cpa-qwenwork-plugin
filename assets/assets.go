// Package assets embeds the plugin branding image used by the panel and metadata.
package assets

import _ "embed"

// Icon is the 128x128 QwenWork mark distributed in the plugin panel.
//
//go:embed icon.png
var Icon []byte
