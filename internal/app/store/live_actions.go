package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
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
	// LiveActionKeep is how many live actions a server keeps; older ones are
	// deleted as new ones are recorded.
	LiveActionKeep = 200
)

// How a live action ended.
const (
	// LiveConfirmed: the server replied with its own success text.
	LiveConfirmed = "confirmed"
	// LiveAnswered: the server replied, without confirming the command.
	LiveAnswered = "answered"
	// LiveRefused: not sent, refused by hostd, or answered with an error.
	LiveRefused = "refused"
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
	Action    string // settime, setweather, say, kick or ban
	Args      string // the time, the weather, the broadcast text, or the player and car slot
	Outcome   string // LiveConfirmed, LiveAnswered or LiveRefused
	Result    string
	CreatedAt time.Time
}

// RecordLiveAction appends one live action for a server of the tenant and
// deletes the server's actions past the newest LiveActionKeep. The server must
// belong to the tenant, else it is ErrNotFound. Control and format characters
// (line breaks, bidi overrides) are dropped from the text and text past its
// bound is cut. Records are never changed afterwards.
func (s *Store) RecordLiveAction(ctx context.Context, a LiveAction) (LiveAction, error) {
	var actor any
	if a.ActorID != 0 {
		actor = a.ActorID
	}
	a.Args, a.Result, a.ActorName = cleanText(a.Args, LiveActionArgsLimit), cleanText(a.Result, LiveActionResultLimit), cleanText(a.ActorName, LiveActionNameLimit)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LiveAction{}, fmt.Errorf("begin live action: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	err = tx.QueryRowContext(ctx, `
		INSERT INTO live_actions (agent_id, tenant_id, actor_id, actor_name, action, args, outcome, result, created_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM agents WHERE id = ? AND tenant_id = ?)
		RETURNING id`,
		a.AgentID, a.TenantID, actor, a.ActorName, a.Action, a.Args, a.Outcome, a.Result, a.CreatedAt.Unix(), a.AgentID, a.TenantID).Scan(&a.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return LiveAction{}, ErrNotFound
	}
	if err != nil {
		return LiveAction{}, fmt.Errorf("record live action: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `
		DELETE FROM live_actions WHERE agent_id = ? AND id NOT IN (
			SELECT id FROM live_actions WHERE agent_id = ? ORDER BY id DESC LIMIT ?)`,
		a.AgentID, a.AgentID, LiveActionKeep); err != nil {
		return LiveAction{}, fmt.Errorf("prune live actions: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return LiveAction{}, fmt.Errorf("commit live action: %w", err)
	}
	return a, nil
}

// RecentLiveActions returns a server's latest live actions of the tenant,
// newest first, at most limit. A server of another tenant has none.
func (s *Store) RecentLiveActions(ctx context.Context, tenantID int64, agentID string, limit int) ([]LiveAction, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, agent_id, tenant_id, COALESCE(actor_id, 0), actor_name, action, args, outcome, result, created_at
		FROM live_actions WHERE tenant_id = ? AND agent_id = ? ORDER BY id DESC LIMIT ?`, tenantID, agentID, limit)
	if err != nil {
		return nil, fmt.Errorf("list live actions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []LiveAction
	for rows.Next() {
		var a LiveAction
		var at int64
		if err := rows.Scan(&a.ID, &a.AgentID, &a.TenantID, &a.ActorID, &a.ActorName, &a.Action, &a.Args, &a.Outcome, &a.Result, &at); err != nil {
			return nil, fmt.Errorf("scan live action: %w", err)
		}
		a.CreatedAt = time.Unix(at, 0).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// cleanText drops control and format characters from s, such as line breaks
// and bidi overrides that could disguise a record, and keeps at most n
// characters, as valid UTF-8.
func cleanText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
