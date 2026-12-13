package portal_test

import (
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

const (
	testSecret  = "s3cr3t<b>&\"x"
	testCMLink  = "https://acstuff.ru/s/q:race/online/join?ip=100.64.0.9&httpPort=8081"
	testAddress = "100.64.0.9:9600"
)

func testJoin() agent.Join {
	return agent.Join{
		ServerName: "VanCity", Track: "ks_nordschleife", Cars: []string{"abarth500", "bmw_m3", "ferrari_458", "lotus_exige"},
		TailnetIPv4: "100.64.0.9", TCPPort: 9600, UDPPort: 9600, HTTPPort: 8081,
		Password: testSecret, PasswordSet: true,
		Reach: &agent.JoinReach{State: "Reachable"},
	}
}

func runningCard(t *testing.T, member bool, j agent.Join) (*serversEnv, string) {
	t.Helper()
	e := newServersEnv(t, member)
	e.addServer("srv-1", "TOMAHAWK", 1)
	e.channel.report("srv-1", "Running", time.Now().Add(-2*time.Minute))
	e.channel.reportJoin("srv-1", j)
	code, body := e.get("/portal/servers?tenant=1", nil)
	if code != http.StatusOK {
		t.Fatalf("servers page = %d", code)
	}
	return e, body
}

func TestRunningCardRendersTheJoinPieces(t *testing.T) {
	_, body := runningCard(t, false, testJoin())
	invite := "VanCity is up: ks_nordschleife, abarth500, bmw_m3, ferrari_458 +1 more\n" +
		"1) Ask me to share my Tailscale machine with you (one time)\n" +
		"2) Open in Content Manager: " + testCMLink + "  or join " + testAddress + "\n" +
		"3) You need: track ks_nordschleife, cars abarth500, bmw_m3, ferrari_458, lotus_exige"
	body = html.UnescapeString(body) // the template escapes & and + in attributes and text
	if m := regexp.MustCompile(`<a class="btn btn-primary" href="([^"]*)">Join in Content Manager</a>`).FindStringSubmatch(body); m == nil || m[1] != testCMLink {
		t.Errorf("join link = %v, want exactly %q", m, testCMLink)
	}
	for name, want := range map[string]string{
		"label":   "Join in Content Manager",
		"hint":    "Opens Content Manager through acstuff.ru",
		"address": ">" + testAddress + "<",
		"invite":  ">" + invite + "</textarea>",
		"players": "Players can join: Yes",
		"help":    "Your friend must be on your tailnet",
		"host":    "on TOMAHAWK",
		"name":    "<strong>VanCity</strong>",
		"summary": "ks_nordschleife · abarth500, bmw_m3, ferrari_458 +1 more",
		"reveal":  "Show password",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("%s: page lacks %q", name, want)
		}
	}
	textarea := body[strings.Index(body, "<textarea"):]
	textarea, _, _ = strings.Cut(textarea, "</textarea>")
	if strings.Contains(textarea, "s3cr3t") {
		t.Error("the invite carries the password")
	}
}

func TestPlayersCanJoinStates(t *testing.T) {
	for name, tc := range map[string]struct {
		reach *agent.JoinReach
		want  string
	}{
		"reachable": {&agent.JoinReach{State: "Reachable"}, "Players can join: Yes"},
		"unreachable": {&agent.JoinReach{State: "Unreachable", Checks: []agent.JoinCheck{
			{Name: "TCP", State: agent.CheckFail, Detail: "refused"}}}, "Players can join: Not yet: TCP refused"},
		"firewall": {&agent.JoinReach{State: "Unreachable", Checks: []agent.JoinCheck{
			{Name: "TCP 100.64.0.1:9600", State: agent.CheckPass, Detail: "connected"},
			{Name: "Firewall UDP 9600", State: agent.CheckFail, Detail: "Windows Firewall blocks inbound UDP 9600 from the tailnet; run deploy/windows/firewall.ps1 as administrator"}}},
			"Players can join: Not yet: Firewall UDP 9600 Windows Firewall blocks inbound UDP 9600 from the tailnet; run deploy/windows/firewall.ps1 as administrator"},
		"no result": {nil, "Players can join: Checking…"},
	} {
		t.Run(name, func(t *testing.T) {
			j := testJoin()
			j.Reach = tc.reach
			_, body := runningCard(t, false, j)
			if !strings.Contains(body, tc.want) {
				t.Errorf("page lacks %q", tc.want)
			}
		})
	}
}

func TestOwnerAndMemberViews(t *testing.T) {
	for name, tc := range map[string]struct {
		member  bool
		details bool
	}{"owner": {false, true}, "member": {true, false}} {
		t.Run(name, func(t *testing.T) {
			_, body := runningCard(t, tc.member, testJoin())
			if got := strings.Contains(body, `<summary>Details</summary>`); got != tc.details {
				t.Errorf("Details present = %t, want %t", got, tc.details)
			}
			for _, hidden := range []string{"State is what the server last reported", "check-name", "Connected:", "Last seen"} {
				if !tc.details && strings.Contains(body, hidden) {
					t.Errorf("member sees %q", hidden)
				}
			}
			if !strings.Contains(body, html.EscapeString(testSecret)) || !strings.Contains(body, `data-copy="password-srv-1"`) {
				t.Error("every member can reveal and copy the password")
			}
		})
	}
}

func TestLastSeenIsRelativeWithTheISOTimeInTheTitle(t *testing.T) {
	_, body := runningCard(t, false, testJoin())
	m := regexp.MustCompile(`<time datetime="([^"]+)" title="([^"]+)">2 min ago</time>`).FindStringSubmatch(body)
	if m == nil || m[1] != m[2] {
		t.Errorf("last seen is not relative with an ISO title: %s", body)
	}
}

func TestNoPasswordAndNotRunning(t *testing.T) {
	j := testJoin()
	j.Password, j.PasswordSet = "", false
	_, body := runningCard(t, false, j)
	if !strings.Contains(body, "No password") || strings.Contains(body, "Show password") {
		t.Error("an open server shows No password and no reveal")
	}

	for name, tc := range map[string]struct {
		member bool
		want   string
	}{"owner": {false, "Start the server to get a join link"}, "member": {true, "The server is not running"}} {
		t.Run(name, func(t *testing.T) {
			e := newServersEnv(t, tc.member)
			e.addServer("srv-1", "TOMAHAWK", 1)
			e.channel.report("srv-1", "Stopped", time.Now())
			e.channel.reportJoin("srv-1", testJoin())
			_, body := e.get("/portal/servers?tenant=1", nil)
			if !strings.Contains(body, tc.want) {
				t.Errorf("page lacks %q", tc.want)
			}
			for _, hidden := range []string{"acstuff.ru", testAddress, "Show password", "Copy invite", "Players can join"} {
				if strings.Contains(body, hidden) {
					t.Errorf("a stopped server shows %q", hidden)
				}
			}
		})
	}
}

func TestAnotherTenantNeverSeesTheJoinInfo(t *testing.T) {
	e := newServersEnv(t, false)
	other := e.otherTenant()
	e.addServer("srv-x", "OTHERBOX", other)
	e.channel.report("srv-x", "Running", time.Now())
	e.channel.reportJoin("srv-x", testJoin())
	for _, target := range []string{"/portal/servers?tenant=" + strconv.FormatInt(other, 10), "/portal/servers/status?tenant=" + strconv.FormatInt(other, 10)} {
		code, body := e.get(target, map[string]string{"HX-Request": "true"})
		if code != http.StatusNotFound || strings.Contains(body, "s3cr3t") {
			t.Errorf("%s = %d, body leaks: %t", target, code, strings.Contains(body, "s3cr3t"))
		}
	}
	_, body := e.get("/portal/servers?tenant=1", nil)
	if strings.Contains(body, "s3cr3t") || strings.Contains(body, "OTHERBOX") {
		t.Error("own workspace page shows another workspace's server")
	}
}

func TestPasswordIsEscaped(t *testing.T) {
	_, body := runningCard(t, false, testJoin())
	if strings.Contains(body, "s3cr3t<b>") || !strings.Contains(body, "s3cr3t&lt;b&gt;&amp;&#34;x") {
		t.Error("the password is not HTML-escaped")
	}
}

func TestInvalidJoinAddressGetsNoContentManagerLink(t *testing.T) {
	j := testJoin()
	j.TailnetIPv4 = `1.2.3.4"><script>`
	_, body := runningCard(t, false, j)
	if strings.Contains(body, "acstuff.ru") || strings.Contains(body, "<script>") {
		t.Error("an invalid address produced a link")
	}
}

func TestTemplatesAddNoInlineCode(t *testing.T) {
	files, err := filepath.Glob("templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatal(err, files)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, m := range regexp.MustCompile(`<script\b[^>]*>`).FindAllString(src, -1) {
			if !strings.Contains(m, "src=") {
				t.Errorf("%s: inline script %s", f, m)
			}
		}
		if regexp.MustCompile(`(?i)\sstyle\s*=|\son[a-z]+\s*=`).MatchString(src) || strings.Contains(src, "<style") {
			t.Errorf("%s: inline style or handler", f)
		}
	}
}

func TestNoTrustedURLTypeInSource(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "template.URL(") {
			t.Errorf("%s uses template.URL(; the https join link needs no trusted URL type", f)
		}
	}
}

func TestInviteHasNoPortalLinkOrHostNameAndCapsCars(t *testing.T) {
	j := testJoin()
	j.Cars = nil
	for i := range 12 {
		j.Cars = append(j.Cars, "car"+strconv.Itoa(i))
	}
	_, body := runningCard(t, false, j)
	invite := html.UnescapeString(body)
	invite = invite[strings.Index(invite, "<textarea"):]
	invite, _, _ = strings.Cut(invite, "</textarea>")
	for _, bad := range []string{"/portal/", "TOMAHAWK", "Missing cars"} {
		if strings.Contains(invite, bad) {
			t.Errorf("invite contains %q: %s", bad, invite)
		}
	}
	if !strings.Contains(invite, "cars car0, car1, car2, car3, car4, car5, car6, car7, car8, car9 +2 more") {
		t.Errorf("cars are not capped at 10: %s", invite)
	}
}

func TestDroppedPasswordIsExplainedWithoutReveal(t *testing.T) {
	j := testJoin()
	j.Password = ""
	_, body := runningCard(t, false, j)
	if !strings.Contains(body, "Password set on the server (too long to show here)") ||
		strings.Contains(body, "Show password") || strings.Contains(body, `data-copy="password-srv-1"`) {
		t.Error("a dropped password must say so, with no reveal and no Copy")
	}
}

func TestOutOfRangePortsShowNoAddress(t *testing.T) {
	for _, port := range []int{0, -1, 70000} {
		j := testJoin()
		j.TCPPort = port
		_, body := runningCard(t, false, j)
		if strings.Contains(body, "100.64.0.9:") || strings.Contains(body, `id="address-srv-1"`) {
			t.Errorf("port %d produced an address", port)
		}
	}
}

func TestNotYetReasonHasNoRepeatedLabel(t *testing.T) {
	j := testJoin()
	j.Reach = &agent.JoinReach{State: "Unreachable"}
	_, body := runningCard(t, false, j)
	if !strings.Contains(body, "Players can join: Not yet: Unreachable<") {
		t.Error("with no failing check the reason is just the state")
	}
	if strings.Contains(body, "Unreachable: ") {
		t.Error("doubled label")
	}
}

func TestMemberGetsThePasswordFromTheStatusPoll(t *testing.T) {
	e := newServersEnv(t, true)
	e.addServer("srv-1", "TOMAHAWK", 1)
	e.channel.report("srv-1", "Running", time.Now())
	e.channel.reportJoin("srv-1", testJoin())
	code, body := e.get("/portal/servers/status?tenant=1", map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(body, html.EscapeString(testSecret)) || strings.Contains(body, "<summary>Details</summary>") {
		t.Errorf("member poll = %d; password present %t", code, strings.Contains(body, html.EscapeString(testSecret)))
	}
}
