package web

import "embed"

//go:embed index.html analytics.js theme-init.js core.js host.js player.js styles.css i18n.js sound.js voice.js favicon.ico favicon-32.png apple-touch-icon.png
var Assets embed.FS
