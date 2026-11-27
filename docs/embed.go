// Package docs embeds the generated documentation (scripts/gen-llms.py) so shipd can serve
// /llms.txt and /docs/* without a docs directory on disk.
package docs

import "embed"

//go:embed *.md *.txt research/*.md
var FS embed.FS
