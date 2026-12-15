package ui_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/ui"
)

func TestHandlerServesEachSheetAsCSS(t *testing.T) {
	for _, name := range ui.Sheets {
		rec := serve(t, http.MethodGet, name)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/css") {
			t.Fatalf("GET %s = %d %q", name, rec.Code, rec.Header().Get("Content-Type"))
		}
		if !strings.Contains(rec.Body.String(), "--") {
			t.Errorf("%s has no custom properties", name)
		}
		if head := serve(t, http.MethodHead, name); head.Code != http.StatusOK || head.Body.Len() != 0 {
			t.Errorf("HEAD %s = %d with %d body bytes", name, head.Code, head.Body.Len())
		}
	}
}

func serve(t *testing.T, method, name string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	ui.Handler(name).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, "/"+name, nil))
	return rec
}

func TestHandlerRejectsUnknownSheets(t *testing.T) {
	rec := httptest.NewRecorder()
	ui.Handler("nope.css").ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/nope.css", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown sheet = %d", rec.Code)
	}
}

// TestTokensAreTheOnlyDefinitionOfColourAndFontSize keeps the design system
// honest: outside tokens.css no hex colour, colour function with literals, or
// px font size may appear in a stylesheet or template.
func TestTokensAreTheOnlyDefinitionOfColourAndFontSize(t *testing.T) {
	files := []string{"base.css", "../app/portal/static/portal.css", "../web/static/app.css"}
	for _, dir := range []string{"../app/portal/templates", "../web/templates"} {
		m, err := filepath.Glob(filepath.Join(dir, "*.html"))
		if err != nil || len(m) == 0 {
			t.Fatalf("templates in %s: %v", dir, err)
		}
		files = append(files, m...)
	}
	for _, f := range files {
		for _, problem := range literals(t, f) {
			t.Error(problem)
		}
	}
}

var literal = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\brgba?\(|\bhsla?\(|font(-size)?:\s*[0-9.]+px`)

func literals(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i, line := range strings.Split(string(b), "\n") {
		if literal.MatchString(line) {
			out = append(out, fmt.Sprintf("%s:%d: literal colour or px font size: %s", file, i+1, strings.TrimSpace(line)))
		}
	}
	return out
}
