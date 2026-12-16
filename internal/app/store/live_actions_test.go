package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLiveActionsAreRecordedAndListedNewestFirst(t *testing.T) {
	f := newVersionFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	for i, a := range []LiveAction{
		{Action: "settime", Args: "13:45", OK: true, Result: "Time has been set."},
		{Action: "setweather", Args: "1 (7_heavy_clouds)", OK: true, Result: "Weather has been set."},
		{Action: "say", Args: "Race starts in 5", OK: false, Result: "Refused: the server is not running"},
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
	if got.Action != "say" || got.Args != "Race starts in 5" || got.OK || got.ActorID != f.user.ID || got.ActorName != "alice" ||
		!got.CreatedAt.Equal(at.Add(2*time.Minute)) || got.Result != "Refused: the server is not running" || got.AgentID != f.agent || got.TenantID != f.tenant {
		t.Fatalf("newest = %+v", got)
	}
	if list[1].Action != "setweather" || !list[1].OK {
		t.Fatalf("second = %+v", list[1])
	}
	if other, err := f.s.RecentLiveActions(ctx, f.tenant+1, f.agent, 10); err != nil || len(other) != 0 {
		t.Fatalf("another tenant sees %+v, %v", other, err)
	}
}

func TestLiveActionsOfAnotherTenantsServerAreRefused(t *testing.T) {
	f := newVersionFixture(t)
	_, err := f.s.RecordLiveAction(context.Background(), LiveAction{AgentID: f.agent, TenantID: f.tenant + 1, ActorName: "x", Action: "say", Args: "hi", Result: "r", CreatedAt: time.Now()})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestLiveActionsAreAppendOnlyAndKeepWhoAfterTheUserIsGone(t *testing.T) {
	f := newVersionFixture(t)
	ctx := context.Background()
	a, err := f.s.RecordLiveAction(ctx, LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorID: f.user.ID, ActorName: "alice", Action: "settime", Args: "13:45", OK: true, Result: "ok", CreatedAt: time.Now()})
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
		Action: "say", Args: strings.Repeat("é", 300), Result: strings.Repeat("r", 600) + "\xff", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := f.s.RecentLiveActions(context.Background(), f.tenant, f.agent, 1)
	got := list[0]
	if a.ActorID != 0 || len([]rune(got.Args)) != LiveActionArgsLimit || len(got.Result) != LiveActionResultLimit || len(got.ActorName) != LiveActionNameLimit {
		t.Fatalf("bounded = %d %d %d", len([]rune(got.Args)), len(got.Result), len(got.ActorName))
	}
	if _, err := f.s.RecordLiveAction(context.Background(), LiveAction{AgentID: f.agent, TenantID: f.tenant, ActorName: "x", Action: "kick", Args: "1", Result: "r", CreatedAt: time.Now()}); err == nil {
		t.Fatal("a kick was recorded as a live action")
	}
}
