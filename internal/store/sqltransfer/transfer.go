// Package sqltransfer copies the relational drivers' shared document schema.
package sqltransfer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/api"
	"reflect"
	"strings"
)

type table struct{ kind, name, key string }

var tables = []table{
	{store.TableMeta, "meta", "key"}, {store.TableOrg, "organizations", "id"},
	{store.TableProject, "projects", "id"}, {store.TableKey, "api_keys", "id"},
	{store.TablePool, "pools", "name"}, {store.TableSecret, "secrets", "name"},
	{store.TableStack, "stacks", "name"}, {store.TableTemplate, "templates", "name"},
	{store.TablePolicy, "policies", "scope"}, {store.TableSandbox, "sandboxes", "id"},
	{store.TableSnapshot, "snapshots", "id"}, {store.TableAudit, "audit_events", "seq"},
}

func read(ctx context.Context, tx *sql.Tx) ([]store.Change, error) {
	var out []store.Change
	for _, t := range tables {
		value := "doc"
		if t.kind == store.TableMeta {
			value = "value"
		}
		rows, err := tx.QueryContext(ctx, "SELECT "+t.key+", "+value+" FROM "+t.name+" ORDER BY "+t.key)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key, raw string
			if err := rows.Scan(&key, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			c := store.Change{Table: t.kind, ID: key, Value: json.RawMessage(raw)}
			if t.kind == store.TableMeta {
				c.Value, _ = json.Marshal(raw)
			}
			if t.kind == store.TableAudit {
				c.ID = ""
			}
			out = append(out, c)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func Export(ctx context.Context, db *sql.DB) ([]store.Change, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return read(ctx, tx)
}

func Import(ctx context.Context, db *sql.DB, records []store.Change, postgres bool) error {
	want, err := store.CheckTransfer(records)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if postgres {
		var names []string
		for _, t := range tables {
			names = append(names, t.name)
		}
		if _, err := tx.ExecContext(ctx, "LOCK TABLE "+strings.Join(names, ",")+" IN EXCLUSIVE MODE"); err != nil {
			return err
		}
	}
	for _, t := range tables {
		var used bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+t.name+")").Scan(&used); err != nil {
			return err
		}
		if used {
			return fmt.Errorf("destination contains %s records", t.name)
		}
	}
	for _, c := range want {
		if err := insert(ctx, tx, c, postgres); err != nil {
			return fmt.Errorf("import %s: %w", c.Table, err)
		}
	}
	copied, err := read(ctx, tx)
	if err != nil {
		return err
	}
	copied, err = store.CheckTransfer(copied)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(want, copied) {
		return fmt.Errorf("destination records differ after copy")
	}
	return tx.Commit()
}

func insert(ctx context.Context, tx *sql.Tx, c store.Change, postgres bool) error {
	var t table
	for _, candidate := range tables {
		if candidate.kind == c.Table {
			t = candidate
			break
		}
	}
	cols := []string{t.key, "doc"}
	args := []any{c.ID, string(c.Value)}
	var fields struct {
		OrgID     string `json:"orgId"`
		ProjectID string `json:"projectId"`
	}
	if c.Table != store.TableMeta {
		if err := json.Unmarshal(c.Value, &fields); err != nil {
			return err
		}
	}
	switch c.Table {
	case store.TableMeta:
		var value string
		if err := json.Unmarshal(c.Value, &value); err != nil {
			return err
		}
		cols[1], args[1] = "value", value
	case store.TableProject:
		cols = append(cols, "org_id")
		args = append(args, fields.OrgID)
	case store.TableKey, store.TableSnapshot, store.TableSandbox:
		cols = append(cols, "org_id", "project_id")
		args = append(args, fields.OrgID, fields.ProjectID)
		if c.Table == store.TableSandbox {
			var s store.SandboxRecord
			if err := json.Unmarshal(c.Value, &s); err != nil {
				return err
			}
			var next any = s.NextAttemptAt.UnixMicro()
			if postgres {
				next = s.NextAttemptAt
			}
			cols = append(cols, "pool", "status", "idempotency_key", "next_attempt_at")
			args = append(args, s.Pool, string(s.Status), s.IdempotencyKey, next)
		}
	case store.TableAudit:
		var ev api.AuditEvent
		if err := json.Unmarshal(c.Value, &ev); err != nil {
			return err
		}
		args[0] = ev.Seq
		cols = append(cols, "org_id", "resource", "action")
		args = append(args, ev.OrgID, ev.Resource, ev.Action)
	}
	var params []string
	for i := range args {
		params = append(params, fmt.Sprintf("$%d", i+1))
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO "+t.name+" ("+strings.Join(cols, ",")+") VALUES ("+strings.Join(params, ",")+")", args...)
	return err
}
