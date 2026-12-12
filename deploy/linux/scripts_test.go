package linux_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// scripts lists the deploy shell scripts that must parse and pass shellcheck.
var scripts = []string{"install.sh", "install-appd.sh", "smoke-test.sh", "restore-drill.sh"}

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
	for _, flag := range []string{
		"-db ", "-listen ", "-tls-cert ", "-tls-key ", "-oidc-issuer ", "-oidc-client-id ",
		"-oidc-client-secret-file ", "-oidc-audience ", "-public-url ",
	} {
		if !strings.Contains(env, "\n"+flag) {
			t.Errorf("appd.env.example does not set %q", flag)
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
