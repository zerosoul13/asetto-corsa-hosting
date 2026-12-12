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
	localLoginPage = page{
		Title: "Sign in",
		Body: `<p>Enter your username and password.</p>` +
			`<form method="post" action="/login">` +
			`<p><label for="username">Username</label><br>` +
			`<input id="username" name="username" type="text" autocomplete="username" spellcheck="false" required autofocus></p>` +
			`<p><label for="password">Password</label><br>` +
			`<input id="password" name="password" type="password" autocomplete="current-password" required></p>` +
			`<p><button class="button" type="submit">Sign in</button></p></form>`,
	}
	// localLoginFailedPage is deliberately vague: one message for a wrong
	// username and for a wrong password alike, so it never reveals which
	// usernames exist.
	localLoginFailedPage = page{
		Title: "We could not sign you in",
		Body: `<p>The username or password is not correct.</p>` +
			`<p><a class="button" href="/login">Try again</a></p>`,
	}
	localRetryPage = page{
		Title: "Too many attempts",
		Body:  `<p>Too many sign-in attempts. Wait a few minutes and try again.</p><p><a class="button" href="/login">Back to sign-in</a></p>`,
	}
	// localNoOIDCPage explains why an OIDC callback or a device login cannot
	// work here: local accounts issue no access tokens and have no provider.
	localNoOIDCPage = page{
		Title: "This install has no OIDC provider",
		Body: `<p>appd is running with built-in accounts, so there is nothing to sign in with here.</p>` +
			`<p>Sign in with your username and password instead. API access tokens and ` +
			`<code>hostd -client login</code> need an OpenID Connect provider.</p>` +
			`<p><a class="button" href="/login">Go to sign-in</a></p>`,
	}
)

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
