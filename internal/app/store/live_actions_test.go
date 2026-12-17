package store

import (
	"context"
	"errors"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestLiveActionsAreRecordedAndListedNewestFirst(t *testing.T) {
	f := newVersionFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	for i, a := range []LiveAction{
		{Action: "settime", Args: "13:45", Outcome: LiveConfirmed, Result: "Time has been set."},
		{Action: "setweather", Args: "1 (7_heavy_clouds)", Outcome: LiveAnswered, Result: "Weather has been set."},
		{Action: "say", Args: "Race starts in 5", Outcome: LiveRefused, Result: "Refused: the server is not running"},
	} {
		a.AgentID, a.TenantID, a.ActorID, a.ActorName, a.CreatedAt = f.agent, f.tenant, f.user.ID, "alice", at.Add(time.Duration(i)*time.Minute)
		got, err := f.s.RecordLiveAction(ctx, a)
		if err != nil || got.ID == 0 {
			t.Fatalf("RecordLiveAction = %+v, %v", got, err)
		}
	}
	list, err := f.s.RecentLiveActions(ctx, f.tenant, f.agent, 2)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	got := list[0]
	if got.Action != "say" || got.Args != "Race starts in 5" || got.Outcome != LiveRefused || got.ActorID != f.user.ID || got.ActorName != "alice" ||
		!got.CreatedAt.Equal(at.Add(2*time.Minute)) || got.Result != "Refused: the server is not running" || got.AgentID != f.agent || got.TenantID != f.tenant {
		t.Fatalf("newest = %+v", got)
	}
	if list[1].Action != "setweather" || list[1].Outcome != LiveAnswered {
		t.Fatalf("second = %+v", list[1])
	}
	if other, err := f.s.RecentLiveActions(ctx, f.tenant+1, f.agent, 10); err != nil || len(other) != 0 {
		t.Fatalf("another tenant sees %+v, %v", other, err)
	}
}

func TestLiveActionsOfAnotherTenantsServerAreRefused(t *testing.T) {
	f := newVersionFixture(t)
	_, err := f.s.RecordLiveAction(context.Background(), LiveAction{AgentID: f.agent, TenantID: f.tenant + 1, ActorName: "x", Action: "say", Args: "hi", Outcome: LiveRefused, Result: "r", CreatedAt: time.Now()})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestLiveActionsAreAppendOnlyAndKeepWhoAfterTheUserIsGone(t *testing.T) {
	f := newVersionFixture(t)
	ctx := context.Background()
	a, err := f.s.RecordLiveAction(ctx, LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorID: f.user.ID, ActorName: "alice", Action: "settime", Args: "13:45", Outcome: LiveConfirmed, Result: "ok", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(ctx, `UPDATE live_actions SET result = 'forged' WHERE id = ?`, a.ID); err == nil {
		t.Fatal("an update was allowed")
	}
	if _, err := f.s.db.ExecContext(ctx, `UPDATE live_actions SET actor_id = NULL WHERE id = ?`, a.ID); err != nil {
		t.Fatalf("clearing the actor, as deleting the user does, = %v", err)
	}
	list, _ := f.s.RecentLiveActions(ctx, f.tenant, f.agent, 10)
	if len(list) != 1 || list[0].ActorID != 0 || list[0].ActorName != "alice" || list[0].Result != "ok" {
		t.Fatalf("list = %+v", list)
	}
}

func TestLiveActionTextIsBounded(t *testing.T) {
	f := newVersionFixture(t)
	a, err := f.s.RecordLiveAction(context.Background(), LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorName: strings.Repeat("n", 300),
		Action: "say", Args: strings.Repeat("é", 300), Outcome: LiveAnswered, Result: strings.Repeat("r", 600) + "\xff", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := f.s.RecentLiveActions(context.Background(), f.tenant, f.agent, 1)
	got := list[0]
	if a.ActorID != 0 || len([]rune(got.Args)) != LiveActionArgsLimit || len(got.Result) != LiveActionResultLimit || len(got.ActorName) != LiveActionNameLimit {
		t.Fatalf("bounded = %d %d %d", len([]rune(got.Args)), len(got.Result), len(got.ActorName))
	}
	if _, err := f.s.RecordLiveAction(context.Background(), LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorName: "x", Action: "restart", Args: "1", Outcome: LiveRefused, Result: "r", CreatedAt: time.Now()}); err == nil {
		t.Fatal("an unknown action was recorded as a live action")
	}
	if _, err := f.s.RecordLiveAction(context.Background(), LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorName: "x", Action: "say", Args: "1", Outcome: "ok", Result: "r", CreatedAt: time.Now()}); err == nil {
		t.Fatal("an unknown outcome was recorded")
	}
}

func TestLiveActionTextLosesControlAndFormatCharacters(t *testing.T) {
	f := newVersionFixture(t)
	if _, err := f.s.RecordLiveAction(context.Background(), LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorName: "ali\u202ece\u200b",
		Action: "say", Args: "hi\nsettime 00:00\u202egnp.exe", Outcome: LiveRefused, Result: "Not sent:\u2066 x\r\n", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	list, _ := f.s.RecentLiveActions(context.Background(), f.tenant, f.agent, 1)
	got := list[0]
	if got.Args != "hisettime 00:00gnp.exe" || got.ActorName != "alice" || got.Result != "Not sent: x" {
		t.Fatalf("cleaned = %q %q %q", got.Args, got.ActorName, got.Result)
	}
}

func TestLiveActionsKeepTheNewest200PerServer(t *testing.T) {
	f := newVersionFixture(t)
	ctx := context.Background()
	if err := f.s.CreateAgent(ctx, Agent{ID: "srv-2", Name: "vm2", SecretHash: []byte{2}, TenantID: f.tenant, CreatedAt: teamTestTime}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RecordLiveAction(ctx, LiveAction{AgentID: "srv-2", TenantID: f.tenant, ActorName: "x", Action: "say", Args: "other", Outcome: LiveAnswered, Result: "r", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for i := range LiveActionKeep + 5 {
		if _, err := f.s.RecordLiveAction(ctx, LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorName: "x", Action: "say", Args: strconv.Itoa(i), Outcome: LiveAnswered, Result: "r", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := f.s.RecentLiveActions(ctx, f.tenant, f.agent, 1000)
	if len(list) != LiveActionKeep || list[0].Args != strconv.Itoa(LiveActionKeep+4) || list[len(list)-1].Args != "5" {
		t.Fatalf("kept %d, newest %q, oldest %q", len(list), list[0].Args, list[len(list)-1].Args)
	}
	if other, _ := f.s.RecentLiveActions(ctx, f.tenant, "srv-2", 10); len(other) != 1 {
		t.Fatalf("another server's actions were pruned: %v", other)
	}
}

func TestLiveActionsRecordKickButNotBan(t *testing.T) {
	f := newVersionFixture(t)
	ctx := context.Background()
	if _, err := f.s.RecordLiveAction(ctx, LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorName: "owner",
		Action: "kick", Args: "Alice (car slot 3)", Outcome: LiveConfirmed, Result: "Alice was kicked.", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("kick: %v", err)
	}
	if _, err := f.s.RecordLiveAction(ctx, LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorName: "owner",
		Action: "ban", Args: "Alice (car slot 3)", Outcome: LiveConfirmed, Result: "r", CreatedAt: time.Now()}); err == nil {
		t.Fatal("a ban was recorded")
	}
	list, _ := f.s.RecentLiveActions(ctx, f.tenant, f.agent, 10)
	if len(list) != 1 || list[0].Action != "kick" {
		t.Fatalf("list = %+v", list)
	}
	if _, err := f.s.db.ExecContext(ctx, `UPDATE live_actions SET args = 'forged' WHERE id = ?`, list[0].ID); err == nil {
		t.Fatal("the rebuilt live_actions table allowed an update")
	}
}

func TestKickMigrationKeepsEarlierLiveActions(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	upTo11 := fstest.MapFS{}
	entries, err := fs.ReadDir(embedded, migrationsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "0012" {
			continue
		}
		data, rerr := fs.ReadFile(embedded, migrationsDir+"/"+e.Name())
		if rerr != nil {
			t.Fatal(rerr)
		}
		upTo11[migrationsDir+"/"+e.Name()] = &fstest.MapFile{Data: data}
	}
	if err = s.migrate(ctx, upTo11); err != nil {
		t.Fatal(err)
	}
	owner := newUser(t, s, "alice")
	team := newTeam(t, s, "Squad", owner)
	if err = s.CreateAgent(ctx, Agent{ID: "srv-1", Name: "vm", SecretHash: []byte{1}, TenantID: team, CreatedAt: teamTestTime}); err != nil {
		t.Fatal(err)
	}
	before, err := s.RecordLiveAction(ctx, LiveAction{AgentID: "srv-1", TenantID: team, ActorID: owner.ID, ActorName: "alice", Action: "settime", Args: "13:45", Outcome: LiveConfirmed, Result: "Time has been set.", CreatedAt: teamTestTime})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	list, _ := s.RecentLiveActions(ctx, team, "srv-1", 10)
	if len(list) != 1 || list[0].ID != before.ID || list[0].Args != "13:45" || list[0].ActorID != owner.ID {
		t.Fatalf("after migration = %+v", list)
	}
	if _, err := s.RecordLiveAction(ctx, LiveAction{AgentID: "srv-1", TenantID: team, ActorName: "alice", Action: "kick", Args: "Bob (car slot 2)", Outcome: LiveConfirmed, Result: "r", CreatedAt: teamTestTime}); err != nil {
		t.Fatalf("kick after migration: %v", err)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM sqlite_master WHERE name IN ('live_actions_agent', 'live_actions_append_only')`); got != 2 {
		t.Fatalf("index and trigger = %d, want 2", got)
	}
}
