package portal

import "testing"

func TestAcmanagerLinkAcceptsOnlyAnIPv4AndAPort(t *testing.T) {
	for name, tc := range map[string]struct {
		ip   string
		port int
		want string
		ok   bool
	}{
		"valid":        {"100.64.0.9", 8081, "acmanager://race/online/join?ip=100.64.0.9&httpPort=8081", true},
		"injection":    {"1.2.3.4&x=1", 8081, "", false},
		"hostname":     {"example.com", 8081, "", false},
		"ipv6":         {"fd7a::1", 8081, "", false},
		"empty":        {"", 8081, "", false},
		"port zero":    {"100.64.0.9", 0, "", false},
		"port too big": {"100.64.0.9", 70000, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := acmanagerLink(tc.ip, tc.port)
			if got != tc.want || ok != tc.ok {
				t.Errorf("acmanagerLink = %q, %t; want %q, %t", got, ok, tc.want, tc.ok)
			}
		})
	}
}
