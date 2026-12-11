package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

const discordPostTimeout = 10 * time.Second

type discordWebhookPayload struct {
	Content         string `json:"content"`
	AllowedMentions struct {
		Parse []string `json:"parse"`
	} `json:"allowed_mentions"`
}

func validateDiscordWebhook(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.Port() != "" {
		return errors.New("must be an HTTPS Discord webhook URL")
	}
	switch strings.ToLower(u.Hostname()) {
	case "discord.com", "discordapp.com", "canary.discord.com", "ptb.discord.com":
	default:
		return errors.New("must be an HTTPS Discord webhook URL")
	}
	path := u.EscapedPath()
	if !strings.HasPrefix(path, "/api/webhooks/") || strings.TrimPrefix(path, "/api/webhooks/") == "" {
		return errors.New("must be an HTTPS Discord webhook URL")
	}
	return nil
}

func validateDiscordVoiceInvite(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.Port() != "" {
		return errors.New("must be an HTTPS Discord voice invite URL")
	}
	host := strings.ToLower(u.Hostname())
	path := u.EscapedPath()
	switch host {
	case "discord.gg":
		if !strings.HasPrefix(path, "/") || strings.TrimPrefix(path, "/") == "" || strings.Contains(strings.TrimPrefix(path, "/"), "/") {
			return errors.New("must be an HTTPS Discord voice invite URL")
		}
	case "discord.com":
		if !strings.HasPrefix(path, "/invite/") || strings.TrimPrefix(path, "/invite/") == "" || strings.Contains(strings.TrimPrefix(path, "/invite/"), "/") {
			return errors.New("must be an HTTPS Discord voice invite URL")
		}
	default:
		return errors.New("must be an HTTPS Discord voice invite URL")
	}
	return nil
}

// installDiscordNotifier posts once each time the server prints its invite
// link. serverCfg is read at that moment, so a renamed server is announced
// under its new name.
func installDiscordNotifier(ctx context.Context, holder *inviteHolder, webhookURL, serverCfg, tailnetHost, voiceURL string, client *http.Client, log *slog.Logger) {
	if webhookURL == "" {
		return
	}
	if client == nil {
		client = &http.Client{}
	}
	noRedirects := *client
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &noRedirects
	holder.OnSet = func(invite serverInvite) {
		message := discordReadyMessage(discordServerName(serverCfg), invite.URL, tailnetHost, voiceURL)
		go postDiscordReady(ctx, client, webhookURL, message, log)
	}
}

func discordReadyMessage(serverName, inviteURL, tailnetHost, voiceURL string) string {
	title := "Server is ready"
	if serverName != "" {
		title = serverName + " is ready"
	}
	lines := []string{"**" + title + "**", "Join over the internet: " + inviteURL}
	if tailnetURL, ok := web.TailnetInvite(inviteURL, tailnetHost); ok {
		lines = append(lines, "Join over Tailscale: "+tailnetURL)
	}
	if voiceURL != "" {
		lines = append(lines, "Voice: "+voiceURL)
	}
	return strings.Join(lines, "\n")
}

func discordServerName(path string) string {
	if path == "" {
		return ""
	}
	// #nosec G304 -- server_cfg is an operator-selected local configuration file.
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	name, _ := servercfg.Parse(data).Get("SERVER", "NAME")
	return strings.TrimSpace(name)
}

func postDiscordReady(parent context.Context, client *http.Client, webhookURL, message string, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(parent, discordPostTimeout)
	defer cancel()

	payload := discordWebhookPayload{Content: message}
	payload.AllowedMentions.Parse = []string{}
	body, err := json.Marshal(payload)
	if err != nil {
		log.Error("discord: post failed: request error")
		return
	}
	for attempt := 0; attempt < 2; attempt++ {
		// #nosec G704 -- startup validation restricts the configured webhook to Discord hosts.
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
		if err != nil {
			log.Error("discord: post failed: request error")
			return
		}
		req.Header.Set("Content-Type", "application/json")
		// #nosec G704 -- startup validation restricts the configured webhook to Discord hosts.
		resp, err := client.Do(req)
		if err != nil {
			if attempt == 0 && waitDiscordRetry(ctx, 2*time.Second) == nil {
				continue
			}
			log.Error("discord: post failed: network error")
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
			return
		}
		retry := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError
		if attempt == 0 && retry {
			delay := 2 * time.Second
			if resp.StatusCode == http.StatusTooManyRequests {
				delay = discordRetryAfter(resp.Header.Get("Retry-After"))
			}
			if waitDiscordRetry(ctx, delay) == nil {
				continue
			}
		}
		log.Error("discord: post failed: status "+strconv.Itoa(resp.StatusCode), "status", resp.StatusCode)
		return
	}
}

func discordRetryAfter(value string) time.Duration {
	if seconds, err := time.ParseDuration(value + "s"); err == nil {
		return clampDiscordRetry(seconds)
	}
	if when, err := http.ParseTime(value); err == nil {
		return clampDiscordRetry(time.Until(when))
	}
	return 2 * time.Second
}

func clampDiscordRetry(delay time.Duration) time.Duration {
	if delay < 0 {
		return 0
	}
	if delay > 10*time.Second {
		return 10 * time.Second
	}
	return delay
}

func waitDiscordRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
