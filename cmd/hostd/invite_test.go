package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
)

func TestInviteWriter(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		want   string
	}{
		{
			name:   "split writes",
			chunks: []string{"Server invite ", "link: https://acstuff.ru/s:q:race\n"},
			want:   "https://acstuff.ru/s:q:race",
		},
		{
			name:   "ANSI and prefixed text",
			chunks: []string{"\x1b[32m[2026-12-10] Server invite link:\x1b[0m https://acstuff.ru/s:q:race\n"},
			want:   "https://acstuff.ru/s:q:race",
		},
		{
			name:   "wrong host rejected",
			chunks: []string{"Server invite link: https://evil.example/s\n"},
		},
		{
			name:   "http rejected",
			chunks: []string{"Server invite link: http://acstuff.ru/s\n"},
		},
		{
			name:   "line cap discards overlong line",
			chunks: []string{"Server invite link: " + strings.Repeat("x", maxInviteLine) + " https://acstuff.ru/s\n"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			holder := &inviteHolder{}
			var passthrough strings.Builder
			w := newInviteWriter(&passthrough, holder)
			var input strings.Builder
			for _, chunk := range tt.chunks {
				input.WriteString(chunk)
				n, err := w.Write([]byte(chunk))
				if err != nil || n != len(chunk) {
					t.Fatalf("Write() = %d, %v; want %d, nil", n, err, len(chunk))
				}
			}
			got, ok := holder.Get()
			if (tt.want != "") != ok || (ok && got.URL != tt.want) {
				t.Fatalf("invite = %+v, %v; want URL %q and present=%v", got, ok, tt.want, tt.want != "")
			}
			if ok && got.At.IsZero() {
				t.Fatal("captured invite has no observation time")
			}
			if passthrough.String() != input.String() {
				t.Fatalf("passthrough = %q, want unchanged %q", passthrough.String(), input.String())
			}
			if len(w.buf) > maxInviteLine {
				t.Fatalf("buffer length = %d, exceeds cap %d", len(w.buf), maxInviteLine)
			}
		})
	}
}

func TestInviteWriterBoundsNewlineFreeStream(t *testing.T) {
	w := newInviteWriter(io.Discard, &inviteHolder{})
	chunk := strings.Repeat("x", maxInviteLine*4)
	if n, err := w.Write([]byte(chunk)); n != len(chunk) || err != nil {
		t.Fatalf("Write() = %d, %v; want %d, nil", n, err, len(chunk))
	}
	if len(w.buf) > maxInviteLine {
		t.Fatalf("buffer length = %d, exceeds cap %d", len(w.buf), maxInviteLine)
	}
}

func TestLaunchClearsInviteBeforeDelegating(t *testing.T) {
	holder := &inviteHolder{}
	holder.Set("https://acstuff.ru/old")
	base := lifecycletest.NewAdapter(t)
	adapter := inviteAdapter{Adapter: base, holder: holder}
	result := make(chan error, 1)
	go func() {
		_, err := adapter.Launch(context.Background())
		result <- err
	}()
	pending := base.NextLaunch(t)
	if _, ok := holder.Get(); ok {
		t.Fatal("invite remained present when delegated Launch began")
	}
	pending.Fail(errors.New("launch failed"))
	if err := <-result; err == nil {
		t.Fatal("Launch error = nil, want delegated error")
	}
}

var _ lifecycle.Adapter = inviteAdapter{}

func TestInviteHolderClear(t *testing.T) {
	holder := &inviteHolder{}
	holder.Set("https://acstuff.ru/new")
	holder.Clear()
	if got, ok := holder.Get(); ok || got.URL != "" || !got.At.IsZero() {
		t.Fatalf("after Clear(), Get() = %+v, %v; want empty", got, ok)
	}
}
