package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var apiBaseURL = "https://api.github.com"

const requestTimeout = 30 * time.Second

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected subcommand: zip or publish")
	}

	switch args[0] {
	case "zip":
		flags := flag.NewFlagSet("zip", flag.ContinueOnError)
		flags.SetOutput(stderr)
		output := flags.String("o", "", "output zip path")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *output == "" {
			return errors.New("zip requires -o OUT")
		}
		if flags.NArg() == 0 {
			return errors.New("zip requires at least one FILE")
		}
		return zipFiles(*output, flags.Args())
	case "publish":
		flags := flag.NewFlagSet("publish", flag.ContinueOnError)
		flags.SetOutput(stderr)
		repo := flags.String("repo", "", "GitHub repository in OWNER/REPO form")
		tag := flags.String("tag", "", "release tag")
		prerelease := flags.Bool("prerelease", false, "mark the release as a prerelease")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *repo == "" || *tag == "" {
			return errors.New("publish requires -repo OWNER/REPO and -tag TAG")
		}
		token := os.Getenv("GH_TOKEN")
		if token == "" {
			return errors.New("GH_TOKEN is required")
		}
		if flags.NArg() == 0 {
			return errors.New("publish requires at least one FILE")
		}
		return publishRelease(context.Background(), http.DefaultClient, apiBaseURL, *repo, *tag, token, *prerelease, flags.Args())
	default:
		return fmt.Errorf("unknown subcommand %q: expected zip or publish", args[0])
	}
}

func zipFiles(output string, files []string) error {
	names := make(map[string]struct{}, len(files))
	for _, path := range files {
		name := filepath.Base(path)
		if name == "." || name == string(filepath.Separator) {
			return fmt.Errorf("invalid file path %q", path)
		}
		if _, exists := names[name]; exists {
			return fmt.Errorf("duplicate archive base name %q", name)
		}
		names[name] = struct{}{}
	}

	//nolint:gosec // The output path is an explicit CLI argument for the release artifact.
	out, err := os.Create(output)
	if err != nil {
		return fmt.Errorf("create zip %q: %w", output, err)
	}
	archive := zip.NewWriter(out)
	for _, path := range files {
		//nolint:gosec // Input paths are explicit CLI arguments for the release artifacts.
		input, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("open %q: %w", path, closeZipAfterError(archive, out, err))
		}
		header := &zip.FileHeader{Name: filepath.Base(path), Method: zip.Deflate}
		entry, createErr := archive.CreateHeader(header)
		if createErr == nil {
			_, createErr = io.Copy(entry, input)
		}
		closeErr := input.Close()
		if createErr != nil {
			return fmt.Errorf("add %q to zip: %w", path, closeZipAfterError(archive, out, errors.Join(createErr, closeErr)))
		}
		if closeErr != nil {
			return fmt.Errorf("close %q: %w", path, closeZipAfterError(archive, out, closeErr))
		}
	}
	if err := archive.Close(); err != nil {
		return fmt.Errorf("finish zip: %w", errors.Join(err, out.Close()))
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close zip %q: %w", output, err)
	}
	return nil
}

func publishRelease(ctx context.Context, client *http.Client, apiBase, repo, tag, token string, prerelease bool, files []string) error {
	owner, repository, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || repository == "" || strings.Contains(repository, "/") {
		return fmt.Errorf("invalid repository %q: expected OWNER/REPO", repo)
	}
	if token == "" {
		return errors.New("GH_TOKEN is required")
	}

	releaseURL := strings.TrimRight(apiBase, "/") + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repository) + "/releases"
	payload := struct {
		TagName              string `json:"tag_name"`
		Name                 string `json:"name"`
		Prerelease           bool   `json:"prerelease"`
		GenerateReleaseNotes bool   `json:"generate_release_notes"`
	}{
		TagName:              tag,
		Name:                 tag,
		Prerelease:           prerelease,
		GenerateReleaseNotes: true,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode release request: %w", err)
	}

	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, releaseURL, strings.NewReader(string(body)))
	if err != nil {
		cancel()
		return fmt.Errorf("create release request: %w", err)
	}
	setGitHubHeaders(request, token, "application/json")
	response, err := client.Do(request)
	if err != nil {
		cancel()
		return fmt.Errorf("create release: %w", err)
	}
	if err := checkResponse(response); err != nil {
		cancel()
		return fmt.Errorf("create release: %w", err)
	}
	var release struct {
		UploadURL string `json:"upload_url"`
	}
	decodeErr := json.NewDecoder(response.Body).Decode(&release)
	closeErr := response.Body.Close()
	cancel()
	if decodeErr != nil {
		return fmt.Errorf("decode release response: %w", decodeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close release response: %w", closeErr)
	}
	if release.UploadURL == "" {
		return errors.New("release response is missing upload_url")
	}

	for _, path := range files {
		if err := uploadAsset(ctx, client, release.UploadURL, token, path); err != nil {
			return err
		}
	}
	return nil
}

func uploadAsset(ctx context.Context, client *http.Client, uploadURL, token, path string) error {
	uploadURL = strings.SplitN(uploadURL, "{", 2)[0]
	parsedURL, err := url.Parse(uploadURL)
	if err != nil {
		return fmt.Errorf("parse upload URL: %w", err)
	}
	query := parsedURL.Query()
	query.Set("name", filepath.Base(path))
	parsedURL.RawQuery = query.Encode()

	//nolint:gosec // The asset path is an explicit CLI argument to the release command.
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open release asset %q: %w", path, err)
	}
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat release asset %q: %w", path, errors.Join(err, file.Close()))
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, parsedURL.String(), io.LimitReader(file, info.Size()))
	if err != nil {
		cancel()
		return fmt.Errorf("create upload request for %q: %w", path, errors.Join(err, file.Close()))
	}
	request.ContentLength = info.Size()
	setGitHubHeaders(request, token, "application/octet-stream")
	response, err := client.Do(request)
	fileCloseErr := file.Close()
	if err != nil {
		cancel()
		if fileCloseErr != nil {
			return fmt.Errorf("upload %q: %w", filepath.Base(path), errors.Join(err, fileCloseErr))
		}
		return fmt.Errorf("upload %q: %w", filepath.Base(path), err)
	}
	if fileCloseErr != nil {
		cancel()
		return fmt.Errorf("close release asset %q: %w", path, errors.Join(fileCloseErr, response.Body.Close()))
	}
	if err := checkResponse(response); err != nil {
		cancel()
		return fmt.Errorf("upload %q: %w", filepath.Base(path), err)
	}
	_, copyErr := io.Copy(io.Discard, response.Body)
	closeErr := response.Body.Close()
	cancel()
	if copyErr != nil {
		return fmt.Errorf("read upload response for %q: %w", filepath.Base(path), copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close upload response for %q: %w", filepath.Base(path), closeErr)
	}
	return nil
}

func closeZipAfterError(archive *zip.Writer, output *os.File, cause error) error {
	return errors.Join(cause, archive.Close(), output.Close())
}

func setGitHubHeaders(request *http.Request, token, contentType string) {
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("Content-Type", contentType)
}

func checkResponse(response *http.Response) error {
	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1024))
	if err != nil {
		_ = response.Body.Close()
		return fmt.Errorf("GitHub API returned %s; read error body: %w", response.Status, err)
	}
	closeErr := response.Body.Close()
	if closeErr != nil {
		return fmt.Errorf("GitHub API returned %s; close error body: %w", response.Status, closeErr)
	}
	return fmt.Errorf("GitHub API returned %s: %s", response.Status, strings.TrimSpace(string(body)))
}
