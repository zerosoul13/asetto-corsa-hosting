package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Bounds on what a live action record keeps, in characters.
const (
	// LiveActionArgsLimit bounds the arguments: a broadcast is at most 200.
	LiveActionArgsLimit = 256
	// LiveActionResultLimit bounds the result shown to the person.
	LiveActionResultLimit = 512
	// LiveActionNameLimit bounds the actor name kept.
	LiveActionNameLimit = 128
)

// LiveAction is one live admin command the portal sent to a running server:
// who sent it, the command and its arguments, when, and the result shown. It
// holds no secret.
type LiveAction struct {
	ID        int64
	AgentID   string
	TenantID  int64
	ActorID   int64  // 0 when the user is gone
	ActorName string // who it was, kept after the user is gone
	Action    string // settime, setweather or say
	Args      string // the time, the weather, or the broadcast text
	OK        bool
	Result    string
	CreatedAt time.Time
}

// RecordLiveAction appends one live action for a server of the tenant. The
// server must belong to the tenant, else it is ErrNotFound. Text past its bound
// is cut. Records are never changed afterwards.
func (s *Store) RecordLiveAction(ctx context.Context, a LiveAction) (LiveAction, error) {
	var actor any
	if a.ActorID != 0 {
		actor = a.ActorID
	}
	a.Args, a.Result, a.ActorName = cutRunes(a.Args, LiveActionArgsLimit), cutRunes(a.Result, LiveActionResultLimit), cutRunes(a.ActorName, LiveActionNameLimit)
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO live_actions (agent_id, tenant_id, actor_id, actor_name, action, args, ok, result, created_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM agents WHERE id = ? AND tenant_id = ?)
		RETURNING id`,
		a.AgentID, a.TenantID, actor, a.ActorName, a.Action, a.Args, a.OK, a.Result, a.CreatedAt.Unix(), a.AgentID, a.TenantID).Scan(&a.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return LiveAction{}, ErrNotFound
	}
	if err != nil {
		return LiveAction{}, fmt.Errorf("record live action: %w", err)
	}
	return a, nil
}

// RecentLiveActions returns a server's latest live actions of the tenant,
// newest first, at most limit. A server of another tenant has none.
func (s *Store) RecentLiveActions(ctx context.Context, tenantID int64, agentID string, limit int) ([]LiveAction, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, agent_id, tenant_id, COALESCE(actor_id, 0), actor_name, action, args, ok, result, created_at
		FROM live_actions WHERE tenant_id = ? AND agent_id = ? ORDER BY id DESC LIMIT ?`, tenantID, agentID, limit)
	if err != nil {
		return nil, fmt.Errorf("list live actions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []LiveAction
	for rows.Next() {
		var a LiveAction
		var at int64
		if err := rows.Scan(&a.ID, &a.AgentID, &a.TenantID, &a.ActorID, &a.ActorName, &a.Action, &a.Args, &a.OK, &a.Result, &at); err != nil {
			return nil, fmt.Errorf("scan live action: %w", err)
		}
		a.CreatedAt = time.Unix(at, 0).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// cutRunes keeps at most n characters of s, as valid UTF-8.
func cutRunes(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
