package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestZipFilesWritesBaseNamesAndContents(t *testing.T) {
	dir := t.TempDir()
	inputs := []struct {
		path string
		name string
		data string
	}{
		{path: filepath.Join(dir, "hostd.exe"), name: "hostd.exe", data: "windows binary"},
		{path: filepath.Join(dir, "docs", "README.md"), name: "README.md", data: "release notes"},
	}
	for _, input := range inputs {
		if err := os.MkdirAll(filepath.Dir(input.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(input.path, []byte(input.data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	output := filepath.Join(dir, "release.zip")
	if err := zipFiles(output, []string{inputs[0].path, inputs[1].path}); err != nil {
		t.Fatal(err)
	}

	archive, err := zip.OpenReader(output)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := archive.Close(); err != nil {
			t.Error(err)
		}
	}()
	if len(archive.File) != len(inputs) {
		t.Fatalf("got %d entries, want %d", len(archive.File), len(inputs))
	}
	for index, input := range inputs {
		entry := archive.File[index]
		if entry.Name != input.name {
			t.Errorf("entry %d name = %q, want %q", index, entry.Name, input.name)
		}
		if entry.Method != zip.Deflate {
			t.Errorf("entry %q method = %d, want Deflate (%d)", entry.Name, entry.Method, zip.Deflate)
		}
		reader, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, readErr := io.ReadAll(reader)
		closeErr := reader.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		if string(content) != input.data {
			t.Errorf("entry %q content = %q, want %q", entry.Name, content, input.data)
		}
	}
}

func TestZipFilesRefusesDuplicateBaseNames(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "one", "README.md")
	second := filepath.Join(dir, "two", "README.md")
	for _, path := range []string{first, second} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output := filepath.Join(dir, "release.zip")
	err := zipFiles(output, []string{first, second})
	if err == nil || !strings.Contains(err.Error(), "README.md") {
		t.Fatalf("zipFiles error = %v, want duplicate base name error", err)
	}
	if _, statErr := os.Stat(output); !os.IsNotExist(statErr) {
		t.Fatalf("output exists after duplicate refusal: stat error = %v", statErr)
	}
}

func TestPublishReleaseCreatesReleaseAndUploadsAssets(t *testing.T) {
	dir := t.TempDir()
	assets := map[string][]byte{
		"hostd-linux.tar.gz": []byte("linux binary"),
		"release notes.txt":  []byte("notes"),
	}
	paths := make([]string, 0, len(assets))
	for name, content := range assets {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}

	var uploaded = make(map[string]string)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.Method == http.MethodPost && request.URL.Path == "/repos/owner/repo/releases":
			assertGitHubHeaders(t, request, "application/json")
			var body struct {
				TagName              string `json:"tag_name"`
				Name                 string `json:"name"`
				Prerelease           bool   `json:"prerelease"`
				GenerateReleaseNotes bool   `json:"generate_release_notes"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Errorf("decode release request: %v", err)
			}
			if body.TagName != "v1.2.3" || body.Name != "v1.2.3" || body.Prerelease || !body.GenerateReleaseNotes {
				t.Errorf("release request body = %+v", body)
			}
			writer.Header().Set("Content-Type", "application/json")
			if _, err := fmt.Fprintf(writer, `{"upload_url":%q}`, serverURLForUpload(request)+"{?name,label}"); err != nil {
				t.Errorf("write release response: %v", err)
			}
		case request.Method == http.MethodPost && request.URL.Path == "/upload":
			assertGitHubHeaders(t, request, "application/octet-stream")
			name := request.URL.Query().Get("name")
			content, err := io.ReadAll(request.Body)
			if err != nil {
				t.Errorf("read uploaded asset: %v", err)
			}
			if request.ContentLength != int64(len(content)) {
				t.Errorf("Content-Length = %d, want %d", request.ContentLength, len(content))
			}
			uploaded[name] = string(content)
			writer.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected request: %s %s", request.Method, request.URL.String())
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	if err := publishRelease(context.Background(), server.Client(), server.URL, "owner/repo", "v1.2.3", "secret-token", false, paths); err != nil {
		t.Fatal(err)
	}
	if len(uploaded) != len(assets) {
		t.Fatalf("uploaded %d assets, want %d: %#v", len(uploaded), len(assets), uploaded)
	}
	for name, content := range assets {
		if got := uploaded[name]; got != string(content) {
			t.Errorf("uploaded %q = %q, want %q", name, got, content)
		}
	}
}

func TestPublishReleaseSurfacesAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(writer, strings.Repeat("x", 1200))
	}))
	defer server.Close()

	err := publishRelease(context.Background(), server.Client(), server.URL, "owner/repo", "v1", "secret-token", false, nil)
	if err == nil || !strings.Contains(err.Error(), "422 Unprocessable Entity") {
		t.Fatalf("publishRelease error = %v, want HTTP 422", err)
	}
	if strings.Contains(err.Error(), strings.Repeat("x", 1025)) {
		t.Fatal("API error body was not truncated to 1 KiB")
	}
}

func TestPublishReleaseMissingToken(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	err := run([]string{"publish", "-repo", "owner/repo", "-tag", "v1"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "GH_TOKEN") {
		t.Fatalf("run error = %v, want missing GH_TOKEN error", err)
	}
}

func TestPublishReleaseSendsPrerelease(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body struct {
			Prerelease bool `json:"prerelease"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode release request: %v", err)
		}
		if !body.Prerelease {
			t.Error("prerelease was not set")
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"upload_url":"http://`+request.Host+`/upload{?name,label}"}`)
	}))
	defer server.Close()

	if err := publishRelease(context.Background(), server.Client(), server.URL, "owner/repo", "v1-beta", "secret-token", true, nil); err != nil {
		t.Fatal(err)
	}
}

func assertGitHubHeaders(t *testing.T, request *http.Request, contentType string) {
	t.Helper()
	if got := request.Header.Get("Authorization"); got != "Bearer secret-token" {
		t.Errorf("Authorization = %q, want Bearer secret-token", got)
	}
	if got := request.Header.Get("Accept"); got != "application/vnd.github+json" {
		t.Errorf("Accept = %q, want application/vnd.github+json", got)
	}
	if got := request.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
		t.Errorf("X-GitHub-Api-Version = %q, want 2022-11-28", got)
	}
	if got := request.Header.Get("Content-Type"); got != contentType {
		t.Errorf("Content-Type = %q, want %q", got, contentType)
	}
}

func serverURLForUpload(request *http.Request) string {
	return "http://" + request.Host + "/upload"
}
