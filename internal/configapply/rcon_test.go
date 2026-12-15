package configapply_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestCloseRconPortWritesEvenWhileAnApplyOwnsTheFiles(t *testing.T) {
	e := aiEnv(t, available)
	e.setRcon(8082)
	e.running()
	if _, err := e.applier.Apply(e.t.Context(), e.match("monza")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.applier.SetRconPort(0); !errors.Is(err, configapply.ErrBusy) {
		t.Fatalf("SetRconPort err = %v, want ErrBusy while the restart runs", err)
	}
	if changed, err := e.applier.CloseRconPort(); err != nil || !changed {
		t.Fatalf("CloseRconPort = %t, %v; want it to write", changed, err)
	}
	if p, _ := e.applier.RconPort(); p != 0 {
		t.Fatalf("RconPort = %d", p)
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
