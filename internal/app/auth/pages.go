package auth

import (
	"crypto/rand"
	"html/template"
	"net/http"
)

const pageStyle = `body{font:16px/1.5 system-ui,sans-serif;max-width:32rem;margin:4rem auto;padding:0 1rem}` +
	`a.button,button{display:inline-block;padding:.5rem 1rem;border:1px solid #333;border-radius:4px;background:#fff;color:#111;font:inherit;text-decoration:none;cursor:pointer}`

var pageTemplate = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title><style>` + pageStyle + `</style></head>
<body><main><h1>{{.Title}}</h1>{{.Body}}</main></body></html>`))

// page is one of the few fixed pages appd serves. Body is trusted markup that
// this package wrote; anything user-influenced goes through the template's
// escaping instead.
type page struct {
	Title string
	Body  template.HTML //nolint:gosec // G203: fixed markup, no user input
}

var (
	retryPage = page{
		Title: "We could not sign you in",
		Body: `<p>Sign-in did not complete. This is usually temporary: the sign-in service may be busy or unreachable, or the link you followed expired.</p>` +
			`<p><a class="button" href="/login">Try again</a></p>`,
	}
	signedOutPage = page{
		Title: "Signed out",
		Body:  `<p>You have been signed out.</p><p><a class="button" href="/login">Sign in</a></p>`,
	}
)

// signedInPage greets name, which comes from provider claims and is escaped.
func signedInPage(name string) page {
	who := "Signed in."
	if name != "" {
		who = "Signed in as <strong>" + template.HTMLEscapeString(name) + "</strong>."
	}
	return page{
		Title: "Signed in",
		Body:  template.HTML(who + `<form method="post" action="/logout"><p><button type="submit">Sign out</button></p></form>`), //nolint:gosec // G203: name is escaped above
	}
}

func renderPage(w http.ResponseWriter, status int, pg page) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_ = pageTemplate.Execute(w, pg)
}

func randomToken() string { return rand.Text() }
