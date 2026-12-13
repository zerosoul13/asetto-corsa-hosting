package linux_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// scripts lists the deploy shell scripts that must parse and pass shellcheck.
var scripts = []string{"install.sh", "agent-url.sh", "install-appd.sh", "smoke-test.sh", "restore-drill.sh"}

func TestScriptsParse(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	for _, s := range scripts {
		t.Run(s, func(t *testing.T) {
			if out, err := exec.CommandContext(t.Context(), bash, "-n", s).CombinedOutput(); err != nil {
				t.Fatalf("bash -n %s: %v\n%s", s, err, out)
			}
		})
	}
}

func TestScriptsShellcheck(t *testing.T) {
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("shellcheck not installed")
	}
	for _, s := range scripts {
		t.Run(s, func(t *testing.T) {
			if out, err := exec.CommandContext(t.Context(), sc, "-x", "--severity=warning", s).CombinedOutput(); err != nil {
				t.Fatalf("shellcheck %s: %v\n%s", s, err, out)
			}
		})
	}
}

// The unit must never need editing: flags come from the environment file, and
// the hardening that issue #80 requires stays in place.
func TestAppdUnitHardening(t *testing.T) {
	b, err := os.ReadFile("appd.service")
	if err != nil {
		t.Fatal(err)
	}
	unit := string(b)
	for _, want := range []string{
		"User=appd", "EnvironmentFile=/etc/appd/appd.env", "ExecStart=/usr/local/bin/appd $APPD_ARGS",
		"StateDirectory=appd", "NoNewPrivileges=true", "ProtectSystem=strict", "ProtectHome=true",
		"PrivateTmp=true", "ReadWritePaths=/var/lib/appd\n", "CapabilityBoundingSet=\n",
		"RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX", "Restart=on-failure",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("appd.service is missing %q", want)
		}
	}
}

// The example env must carry every flag sign-in and the agent channel need, and
// no secret value.
func TestAppdEnvExample(t *testing.T) {
	b, err := os.ReadFile("examples/appd.env.example")
	if err != nil {
		t.Fatal(err)
	}
	env := string(b)
	// Built-in accounts are the default; OIDC is a commented-out alternative,
	// because appd refuses -local-accounts together with -oidc-*.
	for _, flag := range []string{"-db ", "-listen ", "-tls-cert ", "-tls-key ", "-local-accounts ", "-public-url "} {
		if !strings.Contains(env, "\n"+flag) {
			t.Errorf("appd.env.example does not set %q", flag)
		}
	}
	for _, flag := range []string{"-oidc-issuer ", "-oidc-client-id ", "-oidc-client-secret-file ", "-oidc-audience "} {
		if strings.Contains(env, "\n"+flag) {
			t.Errorf("appd.env.example sets %q alongside -local-accounts", flag)
		}
		if !strings.Contains(env, "\n# "+flag) {
			t.Errorf("appd.env.example does not show the OIDC alternative %q", flag)
		}
	}
	// Platform admins come from the bootstrap token and `appd admin grant`; the
	// file flag is deprecated and must not be set in a new install.
	if strings.Contains(env, "\n-platform-admins-file ") {
		t.Error("appd.env.example still sets the deprecated -platform-admins-file")
	}
	if strings.Contains(env, "-oidc-client-secret ") {
		t.Error("appd.env.example must pass the secret as a file, never a value")
	}
}

// agentURLCheck runs install.sh's agent_url_error on url and reports whether it
// accepted it, with the message it printed.
func agentURLCheck(t *testing.T, url string) (ok bool, msg string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "bash", "-c", `source agent-url.sh; agent_url_error "$1"`, "check", url).CombinedOutput()
	return err == nil, string(out)
}

// The URL rules mirror agent.ValidateURL: https anywhere, http only for a
// loopback host, a tailnet address or a .ts.net name.
func TestAgentURLValidation(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not installed")
	}
	for _, url := range []string{
		"https://appd.example.com", "https://appd.example.com:8443/x",
		"http://127.0.0.1:8090", "http://localhost:8090", "http://[::1]:8090",
		"http://100.64.0.1:8090", "http://100.127.255.254", "http://[fd7a:115c:a1e0::1]:8090",
		"http://box.tail1234.ts.net:8090", "http://BOX.Tail.TS.NET.",
	} {
		if ok, msg := agentURLCheck(t, url); !ok {
			t.Errorf("%s refused: %s", url, msg)
		}
	}
	for _, url := range []string{
		"http://appd.example.com", "http://203.0.113.5:8090", "http://192.168.1.10",
		"http://100.63.255.255", "http://100.128.0.1", "http://[fd7b:115c:a1e0::1]",
		"http://evilts.net", "http://ts.net", "http://localhost.evil.com",
		"http://100.64.0.1@evil.com", "ftp://appd.example.com", "appd.example.com", "https://", "http://:8090",
		"https://appd.example.com/x -agent-insecure", "https://appd.example.com\nExecStartPre=/bin/true",
	} {
		if ok, _ := agentURLCheck(t, url); ok {
			t.Errorf("%s accepted", url)
		}
	}
}

// Without a credential file the drop-in has no credential flag, so hostd pairs
// by code; with one it names the file.
func TestAgentDropin(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not installed")
	}
	render := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "bash", append([]string{"-c", `source agent-url.sh; render_agent_dropin "$@"`, "render"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("render_agent_dropin: %v\n%s", err, out)
		}
		return string(out)
	}
	pair := render("/usr/local/bin/hostd -auto-start", "https://appd.example.com")
	if want := "[Service]\nExecStart=\nExecStart=/usr/local/bin/hostd -auto-start -agent https://appd.example.com\n"; pair != want {
		t.Errorf("pairing drop-in = %q, want %q", pair, want)
	}
	if strings.Contains(pair, "credential") {
		t.Errorf("pairing drop-in names a credential: %q", pair)
	}
	if cred := render("/usr/local/bin/hostd", "https://appd.example.com", "/etc/hostd-agent-credential"); !strings.Contains(cred, " -agent-credential-file /etc/hostd-agent-credential\n") {
		t.Errorf("credential drop-in = %q", cred)
	}
}

// install.sh checks its agent flags before it asks for root, so a bad
// combination fails the same way anywhere.
func TestInstallRefusesBadAgentFlags(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not installed")
	}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"credential file without url": {[]string{"--agent-credential-file", "/dev/null"}, "--agent-credential-file needs --agent-url"},
		"plain public http":           {[]string{"--agent-url", "http://appd.example.com"}, "http:// is only allowed"},
		"missing credential file":     {[]string{"--agent-url", "https://appd.example.com", "--agent-credential-file", "/nonexistent"}, "not found"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := exec.CommandContext(t.Context(), "bash", append([]string{"install.sh"}, tc.args...)...).CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("want failure containing %q, got err=%v\n%s", tc.want, err, out)
			}
		})
	}
}
