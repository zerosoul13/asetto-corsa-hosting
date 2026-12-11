package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscordWebhookValidation(t *testing.T) {
	for _, raw := range []string{
		"https://discord.com/api/webhooks/123/secret",
		"https://discordapp.com/api/webhooks/123/secret",
		"https://canary.discord.com/api/webhooks/123/secret",
		"https://ptb.discord.com/api/webhooks/123/secret",
	} {
		if err := validateDiscordWebhook(raw); err != nil {
			t.Errorf("validateDiscordWebhook(%q) error = %v", raw, err)
		}
	}

	for _, raw := range []string{
		"http://discord.com/api/webhooks/123/secret",
		"https://evil.example/api/webhooks/123/secret",
		"https://discord.com/other/123/secret",
		"https://discord.com/api/webhooks/",
		"https://user:pass@discord.com/api/webhooks/123/secret",
		"https://discord.com.evil.example/api/webhooks/123/secret",
	} {
		err := validateDiscordWebhook(raw)
		if err == nil {
			t.Errorf("validateDiscordWebhook(%q) error = nil", raw)
		} else if strings.Contains(err.Error(), raw) {
			t.Errorf("validation error echoed webhook URL %q: %v", raw, err)
		}
	}
}

func TestRunRejectsInvalidDiscordWebhookWithoutEchoingIt(t *testing.T) {
	const secret = "https://evil.example/api/webhooks/secret-token"
	t.Setenv("HOSTD_DISCORD_WEBHOOK", secret)
	err := run(context.Background(), slog.Default(), []string{"-server-path", "/tmp/server"}, io.Discard)
	if err == nil {
		t.Fatal("run() error = nil, want invalid webhook rejection")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("startup error echoed webhook secret: %v", err)
	}
}

func TestDiscordVoiceInviteValidation(t *testing.T) {
	for _, raw := range []string{
		"https://discord.gg/abc123",
		"https://discord.com/invite/abc123",
	} {
		if err := validateDiscordVoiceInvite(raw); err != nil {
			t.Errorf("validateDiscordVoiceInvite(%q) error = %v", raw, err)
		}
	}
	for _, raw := range []string{
		"http://discord.gg/abc123",
		"https://discord.gg/",
		"https://discord.com/other/abc123",
		"https://discord.com.evil.example/invite/abc123",
	} {
		if err := validateDiscordVoiceInvite(raw); err == nil {
			t.Errorf("validateDiscordVoiceInvite(%q) error = nil", raw)
		}
	}
}

func TestDiscordNotifierPostsOncePerInviteCapture(t *testing.T) {
	var requests atomic.Int32
	payloads := make(chan map[string]any, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode webhook payload: %v", err)
		}
		payloads <- payload
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	cfgPath := filepath.Join(t.TempDir(), "server_cfg.ini")
	writeServerName(t, cfgPath, "Sunday Race")
	holder := &inviteHolder{}
	installDiscordNotifier(context.Background(), holder, server.URL+"/webhook/secret", cfgPath, "100.101.102.103", "", server.Client(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	holder.Set("https://acstuff.ru/s?ip=203.0.113.4&httpPort=8081")
	holder.Set("https://acstuff.ru/s?ip=203.0.113.5&httpPort=8081")
	assertDiscordPayload(t, <-payloads, "**Sunday Race is ready**", "https://acstuff.ru/s?ip=203.0.113.4&httpPort=8081", "https://acstuff.ru/s?httpPort=8081&ip=100.101.102.103", "")
	if got := requests.Load(); got != 1 {
		t.Fatalf("posts after duplicate Set = %d, want 1", got)
	}

	writeServerName(t, cfgPath, "Monday Race")
	holder.Clear()
	holder.Set("https://acstuff.ru/s?ip=203.0.113.6&httpPort=8081")
	assertDiscordPayload(t, <-payloads, "**Monday Race is ready**", "https://acstuff.ru/s?ip=203.0.113.6&httpPort=8081", "https://acstuff.ru/s?httpPort=8081&ip=100.101.102.103", "")
	if got := requests.Load(); got != 2 {
		t.Fatalf("posts after Clear then Set = %d, want 2", got)
	}
}

func TestDiscordNotifierWithoutWebhookDoesNotPost(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()

	holder := &inviteHolder{}
	installDiscordNotifier(context.Background(), holder, "", "", "", "", server.Client(), slog.Default())
	holder.Set("https://acstuff.ru/s")
	if got := requests.Load(); got != 0 {
		t.Fatalf("posts without configured webhook = %d, want 0", got)
	}
}

func TestDiscordNotifierVoiceLineIsOptional(t *testing.T) {
	for _, tc := range []struct {
		name      string
		voice     string
		wantVoice string
	}{
		{name: "configured", voice: "https://discord.gg/race", wantVoice: "Voice: https://discord.gg/race"},
		{name: "omitted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payloads := make(chan map[string]any, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Errorf("decode webhook payload: %v", err)
				}
				payloads <- payload
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()

			holder := &inviteHolder{}
			installDiscordNotifier(context.Background(), holder, server.URL+"/webhook/secret", "", "", tc.voice, server.Client(), slog.Default())
			holder.Set("https://acstuff.ru/s")
			assertDiscordPayload(t, <-payloads, "**Server is ready**", "https://acstuff.ru/s", "", tc.wantVoice)
		})
	}
}

func TestDiscordWebhookFailureDoesNotLogURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	webhookURL := server.URL + "/webhook/secret-token"
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	postDiscordReady(context.Background(), server.Client(), webhookURL, "**Server is ready**\nJoin over the internet: https://acstuff.ru/s", log)
	if strings.Contains(logs.String(), webhookURL) || strings.Contains(logs.String(), "secret-token") {
		t.Fatalf("failure log contains webhook secret: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "discord: post failed: status 500") {
		t.Fatalf("failure log lacks sanitized status: %s", logs.String())
	}
}

func TestDiscordWebhookRetries429UsingRetryAfter(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	postDiscordReady(context.Background(), server.Client(), server.URL+"/webhook/secret", "message", slog.Default())
	if got := requests.Load(); got != 2 {
		t.Fatalf("webhook requests = %d, want one retry after 429", got)
	}
}

func assertDiscordPayload(t *testing.T, payload map[string]any, title, invite, tailnet, voice string) {
	t.Helper()
	content, ok := payload["content"].(string)
	if !ok {
		t.Fatalf("payload content = %#v, want string", payload["content"])
	}
	lines := strings.Split(content, "\n")
	if len(lines) < 2 || lines[0] != title || lines[1] != "Join over the internet: "+invite {
		t.Fatalf("payload content = %q; title/invite do not match", content)
	}
	wantMentions := map[string]any{"parse": []any{}}
	mentions, ok := payload["allowed_mentions"].(map[string]any)
	if !ok {
		t.Fatalf("allowed_mentions = %#v, want object", payload["allowed_mentions"])
	}
	if got, err := json.Marshal(mentions); err != nil || string(got) != `{"parse":[]}` {
		t.Fatalf("allowed_mentions = %#v, want %#v", mentions, wantMentions)
	}
	if tailnet != "" {
		if len(lines) < 3 || lines[2] != "Join over Tailscale: "+tailnet {
			t.Fatalf("payload content = %q; missing Tailscale invite", content)
		}
		lines = append(lines[:2], lines[3:]...)
	}
	if voice != "" {
		if len(lines) != 3 || lines[2] != voice {
			t.Fatalf("payload content = %q; want voice line %q", content, voice)
		}
	} else if len(lines) != 2 {
		t.Fatalf("payload content = %q; unexpected extra lines", content)
	}
}

func writeServerName(t *testing.T, path, name string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("[SERVER]\r\nNAME="+name+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDiscordPostDoesNotFollowRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	var logs lockedBuffer
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	holder := &inviteHolder{}
	installDiscordNotifier(context.Background(), holder, server.URL+"/webhook/secret", "", "", "", server.Client(), slog.New(slog.NewTextHandler(&logs, nil)))
	holder.Set("https://acstuff.ru/s?ip=203.0.113.4&httpPort=8081")
	<-done
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logs.String(), "status 307") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if elsewhere.Load() != 0 {
		t.Fatal("the webhook post followed a redirect")
	}
	if strings.Contains(logs.String(), "secret") {
		t.Fatalf("log leaked the webhook URL: %s", logs.String())
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
