package web

import "testing"

func TestTailnetInvite(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		invite  string
		address string
		want    string
		ok      bool
	}{
		{
			name:    "replaces existing ip",
			invite:  "https://acstuff.ru/s?q=quick&ip=203.0.113.4&httpPort=8081",
			address: "100.64.0.7:9600",
			want:    "https://acstuff.ru/s?httpPort=8081&ip=100.64.0.7&q=quick",
			ok:      true,
		},
		{
			name:    "upper tailnet boundary",
			invite:  "https://acstuff.ru/join?ip=192.0.2.1&token=a%2Fb",
			address: "100.127.255.254:9600",
			want:    "https://acstuff.ru/join?ip=100.127.255.254&token=a%2Fb",
			ok:      true,
		},
		{name: "missing ip", invite: "https://acstuff.ru/s?q=quick", address: "100.64.0.7:9600"},
		{name: "non tailnet address", invite: "https://acstuff.ru/s?ip=192.0.2.1", address: "192.0.2.8:9600"},
		{name: "ipv6 address", invite: "https://acstuff.ru/s?ip=192.0.2.1", address: "[fd7a:115c:a1e0::1]:9600"},
		{name: "http invite", invite: "http://acstuff.ru/s?ip=192.0.2.1", address: "100.64.0.7:9600"},
		{name: "wrong host", invite: "https://example.com/s?ip=192.0.2.1", address: "100.64.0.7:9600"},
		{name: "host with port", invite: "https://acstuff.ru:443/s?ip=192.0.2.1", address: "100.64.0.7:9600"},
		{name: "bare ip", invite: "https://acstuff.ru/s?ip=192.0.2.1", address: "100.64.0.7", want: "https://acstuff.ru/s?ip=100.64.0.7", ok: true},
		{name: "malformed address", invite: "https://acstuff.ru/s?ip=192.0.2.1", address: "not-an-ip:9600"},
		{name: "malformed invite", invite: "://bad", address: "100.64.0.7:9600"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := TailnetInvite(tt.invite, tt.address)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("TailnetInvite(%q, %q) = (%q, %v), want (%q, %v)", tt.invite, tt.address, got, ok, tt.want, tt.ok)
			}
		})
	}
}
