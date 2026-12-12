package secureurl

import "testing"

func TestCheck(t *testing.T) {
	tests := []struct {
		raw        string
		originOnly bool
		wantErr    bool
	}{
		{"https://idp.example", false, false},
		{"https://idp.example/realms/x", false, false},
		{"https://idp.example/realms/x", true, true},
		{"https://idp.example/", true, false},
		{"http://idp.example", false, true},
		{"http://localhost:9000", false, false},
		{"http://127.0.0.1:9000", false, false},
		{"http://[::1]:9000", false, false},
		{"http://127.0.0.1.example.com", false, true},
		{"ftp://localhost", false, true},
		{"https://user:pw@idp.example", false, true},
		{"https://idp.example?x=1", false, true},
		{"https://idp.example#f", false, true},
		{"https://", false, true},
		{"::", false, true},
	}
	for _, tc := range tests {
		if err := Check("url", tc.raw, tc.originOnly); (err != nil) != tc.wantErr {
			t.Errorf("Check(%q, %v) = %v, wantErr %v", tc.raw, tc.originOnly, err, tc.wantErr)
		}
	}
}
