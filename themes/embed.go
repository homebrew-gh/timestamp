package themes

import "embed"

// DefaultFS embeds the curated default themes shipped inside the TimeStamp server binary.
//
//go:embed all:nightglass all:festival all:chamber all:heirloom
var DefaultFS embed.FS
