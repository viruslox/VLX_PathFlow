package staticassets

import "embed"

// FS embeds the default overlay templates and assets so VLX_PathFlow can serve
// HUD and Map overlays even before disk assets are installed in /opt/VLX_PathFlow/static.
//
//go:embed *.html *.js *.css
var FS embed.FS
