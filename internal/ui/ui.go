// Package ui holds the stylesheets shared by appd's portal and hostd's admin
// screen: the design tokens and the base elements built on them. Each binary
// mounts them next to its own static files, so there is one definition of
// every colour, type size, space and radius.
package ui

import (
	"embed"
	"net/http"
	"strconv"
)

//go:embed tokens.css base.css
var files embed.FS

// Sheets lists the shared stylesheets in the order a page links them.
var Sheets = []string{"tokens.css", "base.css"}

// Handler serves one shared stylesheet by name, as text/css. Any other name
// answers 404.
func Handler(name string) http.Handler {
	body, err := files.ReadFile(name)
	if err != nil {
		return http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(body)
	})
}
