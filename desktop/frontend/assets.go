// Package frontend holds the built web front end of the desktop app. The
// build (make desktop-frontend) writes it to dist/, and the Go build embeds
// dist/. Without a build, dist/ holds only .gitkeep, and Handler serves a
// page that tells how to build the front end.
package frontend

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed all:dist
var dist embed.FS

// FS returns the files of the built front end.
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		// fs.Sub fails only for a bad name, and "dist" is a good name.
		panic(err)
	}
	return sub
}

// Built tells if dist/ holds a built front end with an index.html.
func Built() bool {
	_, err := fs.Stat(FS(), "index.html")
	return err == nil
}

// placeholder is the page when the front end is not built. It has no
// script.
const placeholder = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">
<title>Sandpit</title>
<style>
body { font-family: system-ui, sans-serif; margin: 3rem; color: #222; background: #fafafa; }
code { background: #eee; padding: 0.1rem 0.3rem; border-radius: 3px; }
</style>
</head>
<body>
<h1>Sandpit</h1>
<p id="placeholder">The front end of the app is not built.</p>
<p>To build it, run <code>make desktop-frontend</code>, then run <code>make desktop</code> again.</p>
</body>
</html>
`

// Placeholder returns the page that Handler serves when the front end is
// not built.
func Placeholder() string { return placeholder }

// PlaceholderHandler serves the placeholder page for every path.
func PlaceholderHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write([]byte(placeholder))
	})
}
