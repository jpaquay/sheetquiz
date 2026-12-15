package web

import "embed"

//go:embed index.html host.js player.js styles.css i18n.js sound.js voice.js
var Assets embed.FS
