// Package webui serves the console single page application.
//
// The build output lives in web/dist and is copied into static/ by `make web`.
// Until then the console entry page is missing and requests get the same 404
// body as the Erlang implementation.
package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:static
var content embed.FS

const notBuilt = "Console not built: run npm run build in web/"

// Handler serves everything under /console.
func Handler() http.Handler {
	static, err := fs.Sub(content, "static")
	if err != nil {
		panic(err)
	}
	index, indexErr := fs.ReadFile(static, "index.html")
	assets := http.StripPrefix("/console/", http.FileServerFS(static))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/console")
		switch {
		case strings.HasPrefix(rest, "/assets/"):
			assets.ServeHTTP(w, r)
		case rest == "/favicon.svg":
			serveFile(w, r, static, "favicon.svg", "image/svg+xml")
		case rest == "" || rest == "/":
			serveIndex(w, index, indexErr)
		default:
			// SPA fallback: any other console path returns the entry page.
			serveIndex(w, index, indexErr)
		}
	})
}

func serveIndex(w http.ResponseWriter, index []byte, err error) {
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(notBuilt))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(index)
}

func serveFile(w http.ResponseWriter, r *http.Request, root fs.FS, name, contentType string) {
	data, err := fs.ReadFile(root, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(data)
}

// IndexAvailable reports whether the console build is present.
func IndexAvailable() bool {
	static, err := fs.Sub(content, "static")
	if err != nil {
		return false
	}
	_, err = fs.Stat(static, path.Clean("index.html"))
	return err == nil
}
