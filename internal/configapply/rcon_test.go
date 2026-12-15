package configapply_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

func TestSetRconPortEditsOnlyThatLineAndKeepsEveryOtherByte(t *testing.T) {
	e := aiEnv(t, available)
	before := e.read("extra_cfg.yml")
	cfgBefore, entryBefore := e.read("server_cfg.ini"), e.read("entry_list.ini")
	got, err := e.applier.RconPort()
	if err != nil || got != 0 {
		t.Fatalf("RconPort = %d, %v; want 0", got, err)
	}
	changed, err := e.applier.SetRconPort(8082)
	if err != nil || !changed {
		t.Fatalf("SetRconPort = %t, %v", changed, err)
	}
	want := bytes.Replace(before, []byte("RconPort: 0"), []byte("RconPort: 8082"), 1)
	if after := e.read("extra_cfg.yml"); !bytes.Equal(after, want) {
		t.Fatalf("extra_cfg.yml changed beyond the RconPort line:\n%s", after)
	}
	if !bytes.Equal(e.read("extra_cfg.yml.bak"), before) {
		t.Fatal("the previous extra_cfg.yml is not kept as .bak")
	}
	if !bytes.Equal(e.read("server_cfg.ini"), cfgBefore) || !bytes.Equal(e.read("entry_list.ini"), entryBefore) {
		t.Fatal("server_cfg.ini or entry_list.ini changed")
	}
	if got, err = e.applier.RconPort(); err != nil || got != 8082 {
		t.Fatalf("RconPort = %d, %v; want 8082", got, err)
	}
	if again, err := e.applier.SetRconPort(8082); err != nil || again {
		t.Fatalf("second SetRconPort = %t, %v; want unchanged", again, err)
	}
}

func TestSetRconPortOnARunningServerWritesWithoutRestarting(t *testing.T) {
	e := aiEnv(t, available)
	e.running()
	changed, err := e.applier.SetRconPort(8082)
	if err != nil || !changed {
		t.Fatalf("SetRconPort = %t, %v", changed, err)
	}
	if got := e.sup.Status().State; got != lc.Running {
		t.Fatalf("state = %v, want Running: the change waits for the next restart", got)
	}
	if got := e.applier.Report(); got.Phase != configapply.Idle {
		t.Fatalf("report = %+v, want the previous report kept", got)
	}
	if p, _ := e.applier.RconPort(); p != 8082 {
		t.Fatalf("RconPort = %d", p)
	}
}

func TestSetRconPortRefusals(t *testing.T) {
	e := aiEnv(t, available)
	for _, bad := range []int{-1, 65536} {
		if _, err := e.applier.SetRconPort(bad); err == nil {
			t.Errorf("SetRconPort(%d) did not fail", bad)
		}
	}
	if err := os.Remove(filepath.Join(e.dir, "extra_cfg.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.applier.SetRconPort(8082); !errors.Is(err, configapply.ErrNoExtra) {
		t.Errorf("without extra_cfg.yml err = %v, want ErrNoExtra", err)
	}
	if _, err := e.applier.RconPort(); !errors.Is(err, configapply.ErrNoExtra) {
		t.Errorf("RconPort without extra_cfg.yml err = %v, want ErrNoExtra", err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, "extra_cfg.yml"), []byte("RconPort: [1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.applier.SetRconPort(8082); err == nil || !strings.Contains(err.Error(), "extra_cfg.yml") {
		t.Errorf("unreadable extra_cfg.yml err = %v", err)
	}
	if _, err := e.applier.RconPort(); err == nil {
		t.Error("RconPort read an unreadable extra_cfg.yml")
	}
}

func TestSetRconPortNeedsTheExtraEditor(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	if _, err := e.applier.SetRconPort(8082); !errors.Is(err, configapply.ErrNoExtra) {
		t.Fatalf("err = %v, want ErrNoExtra", err)
	}
	if _, err := e.applier.RconPort(); !errors.Is(err, configapply.ErrNoExtra) {
		t.Fatalf("err = %v, want ErrNoExtra", err)
	}
}

func TestSetRconPortWhileAnApplyOwnsTheFiles(t *testing.T) {
	e := aiEnv(t, available)
	e.running()
	if _, err := e.applier.Apply(e.t.Context(), e.match("monza")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.applier.SetRconPort(8082); !errors.Is(err, configapply.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy while the restart runs", err)
	}
}

func TestCloseRconPortTurnsRconOffAndKeepsEveryOtherByte(t *testing.T) {
	e := aiEnv(t, available)
	original := e.read("extra_cfg.yml")
	if changed, err := e.applier.CloseRconPort(); err != nil || changed {
		t.Fatalf("CloseRconPort on an off server = %t, %v; want a no-op", changed, err)
	}
	if !bytes.Equal(e.read("extra_cfg.yml"), original) {
		t.Fatal("closing an off RCON changed the file")
	}
	e.setRcon(8082)
	changed, err := e.applier.CloseRconPort()
	if err != nil || !changed {
		t.Fatalf("CloseRconPort = %t, %v", changed, err)
	}
	if !bytes.Equal(e.read("extra_cfg.yml"), original) {
		t.Fatalf("extra_cfg.yml after closing differs from the original:\n%s", e.read("extra_cfg.yml"))
	}
	if p, _ := e.applier.RconPort(); p != 0 {
		t.Fatalf("RconPort = %d", p)
	}
}

func (e *env) setRcon(port int) {
	e.t.Helper()
	if _, err := e.applier.SetRconPort(port); err != nil {
		e.t.Fatal(err)
	}
}

func TestOnlyAnApplysOwnLaunchMayWriteThroughItsLock(t *testing.T) {
	e := aiEnv(t, available)
	e.setRcon(8082)
	p := e.running()
	e.apply(e.match("monza"))
	<-p.Terminated()
	// The restart owns the files and has not saved yet: nothing may write.
	for name, closeFn := range map[string]func() (bool, error){
		"CloseRconPort": e.applier.CloseRconPort, "CloseRconPortAtLaunch before the apply's start": e.applier.CloseRconPortAtLaunch,
	} {
		if _, err := closeFn(); !errors.Is(err, configapply.ErrBusy) {
			t.Fatalf("%s err = %v, want ErrBusy during the apply's stop", name, err)
		}
	}
	if _, err := e.applier.SetRconPort(0); !errors.Is(err, configapply.ErrBusy) {
		t.Fatalf("SetRconPort err = %v, want ErrBusy", err)
	}
	p.Exit(lc.ExitInfo{Code: 0, At: time.Now()})
	launch := e.adapter.NextLaunch(e.t) // the apply saved and asked for the start
	if _, err := e.applier.CloseRconPort(); !errors.Is(err, configapply.ErrBusy) {
		t.Fatalf("CloseRconPort err = %v, want ErrBusy even while the apply starts the server", err)
	}
	changed, err := e.applier.CloseRconPortAtLaunch()
	if err != nil || !changed {
		t.Fatalf("CloseRconPortAtLaunch = %t, %v; want it to write inside the apply's own launch", changed, err)
	}
	launch.Succeed().ReportReady()
	e.waitPhase(configapply.Restarted)
	if got, _ := e.applier.RconPort(); got != 0 {
		t.Fatalf("RconPort = %d", got)
	}
	if got := e.track(); got != "monza" {
		t.Fatalf("TRACK = %q: the apply's own change was lost", got)
	}
	if _, err := e.applier.CloseRconPortAtLaunch(); err != nil {
		t.Fatalf("with no apply running it takes the normal lock: %v", err)
	}
}

func TestAnApplyAndRconWritesLoseNothingWhenTheyRace(t *testing.T) {
	e := aiEnv(t, available)
	var wg sync.WaitGroup
	tracks := []string{"monza", "imola", "magione", "monza"}
	wg.Add(2)
	go func() {
		defer wg.Done()
		for _, track := range tracks {
			for {
				_, err := e.applier.Apply(e.t.Context(), e.match(track))
				if !errors.Is(err, configapply.ErrBusy) {
					if err != nil && !errors.Is(err, configapply.ErrNoChanges) {
						t.Error(err)
					}
					break
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			port := 8000 + i%2*1000 // 8000, 9000, ... never 0 mid-way; the last write is 9000
			for {
				_, err := e.applier.SetRconPort(port)
				if !errors.Is(err, configapply.ErrBusy) {
					if err != nil {
						t.Error(err)
					}
					break
				}
			}
			if _, err := e.applier.CloseRconPort(); err != nil && !errors.Is(err, configapply.ErrBusy) {
				t.Error(err)
			}
		}
		for {
			if _, err := e.applier.SetRconPort(9000); !errors.Is(err, configapply.ErrBusy) {
				if err != nil {
					t.Error(err)
				}
				return
			}
		}
	}()
	wg.Wait()
	if got := e.track(); got != "monza" {
		t.Errorf("TRACK = %q, want the last apply's monza: a write was lost", got)
	}
	if got, err := e.applier.RconPort(); err != nil || got != 9000 {
		t.Errorf("RconPort = %d, %v, want the last write, 9000", got, err)
	}
	if e.applier.RconOwned() != 9000 {
		t.Errorf("marker = %d, want 9000", e.applier.RconOwned())
	}
}

func TestTheOwnershipMarkerFollowsEveryRconWrite(t *testing.T) {
	e := aiEnv(t, available)
	marker := filepath.Join(e.dir, ".hostd-rcon")
	if e.applier.RconOwned() != 0 {
		t.Fatal("a marker before any write")
	}
	e.setRcon(8082)
	if got, err := os.ReadFile(marker); err != nil || strings.TrimSpace(string(got)) != "8082" {
		t.Fatalf("marker = %q, %v", got, err)
	}
	if e.applier.RconOwned() != 8082 {
		t.Fatalf("RconOwned = %d", e.applier.RconOwned())
	}
	if matches, _ := filepath.Glob(filepath.Join(e.dir, ".hostd-rcon.*")); len(matches) != 0 {
		t.Fatalf("temporary marker files left: %v", matches)
	}
	e.setRcon(8090)
	if e.applier.RconOwned() != 8090 {
		t.Fatalf("RconOwned = %d after a new port", e.applier.RconOwned())
	}
	if _, err := e.applier.SetRconPort(0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker still there after turning RCON off: %v", err)
	}
	// A stale marker is dropped even when RconPort is already 0.
	if err := os.WriteFile(marker, []byte("8090\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.applier.CloseRconPort(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale marker kept: %v", err)
	}
	// Garbage is no marker.
	for _, junk := range []string{"", "abc", "0", "70000", "-5"} {
		if err := os.WriteFile(marker, []byte(junk), 0o600); err != nil {
			t.Fatal(err)
		}
		if e.applier.RconOwned() != 0 {
			t.Errorf("marker %q read as owned", junk)
		}
	}
}

func TestNoMarkerIsWrittenWhenTheSaveCannotHappen(t *testing.T) {
	e := aiEnv(t, available)
	if err := os.Remove(filepath.Join(e.dir, "extra_cfg.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.applier.SetRconPort(8082); err == nil {
		t.Fatal("no error without extra_cfg.yml")
	}
	if e.applier.RconOwned() != 0 {
		t.Fatal("a marker for a port that was never written")
	}
}

func TestCloseRconPortNeedsTheExtraEditorAndFile(t *testing.T) {
	if _, err := newEnv(t, configapply.Options{}).applier.CloseRconPort(); !errors.Is(err, configapply.ErrNoExtra) {
		t.Fatalf("err = %v, want ErrNoExtra", err)
	}
	e := aiEnv(t, available)
	if err := os.Remove(filepath.Join(e.dir, "extra_cfg.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.applier.CloseRconPort(); !errors.Is(err, configapply.ErrNoExtra) {
		t.Fatalf("err = %v, want ErrNoExtra", err)
	}
}

func TestRconPortsAtTheEdgesOfTheRange(t *testing.T) {
	e := aiEnv(t, available)
	if changed, err := e.applier.SetRconPort(65535); err != nil || !changed {
		t.Fatalf("SetRconPort(65535) = %t, %v; the highest port must be accepted", changed, err)
	}
	marker := filepath.Join(e.dir, ".hostd-rcon")
	for _, tc := range []struct {
		text string
		want int
	}{{"1", 1}, {"65535", 65535}, {"65536", 0}} {
		if err := os.WriteFile(marker, []byte(tc.text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := e.applier.RconOwned(); got != tc.want {
			t.Errorf("marker %q: RconOwned = %d, want %d", tc.text, got, tc.want)
		}
	}
}
