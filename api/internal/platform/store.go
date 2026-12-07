package platform

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	_ "github.com/lib/pq"
	"sync"
)

// Store serializes domain commands and their audit event atomically. PostgreSQL
// row locking supports multiple API replicas. External effects run outside it.
type Store interface {
	View(context.Context) (State, error)
	Update(context.Context, Event, func(*State) error) error
	Audit(context.Context) ([]Event, error)
	Close() error
}

//go:embed migrations/*.sql
var migrations embed.FS

type Postgres struct{ db *sql.DB }

func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	db, e := sql.Open("postgres", dsn)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(10)
	if e = db.PingContext(ctx); e != nil {
		db.Close()
		return nil, e
	}
	p := &Postgres{db}
	if e = p.migrate(ctx); e != nil {
		db.Close()
		return nil, e
	}
	return p, nil
}
func (p *Postgres) migrate(ctx context.Context) error {
	tx, e := p.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	_, e = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(739201); CREATE TABLE IF NOT EXISTS schema_migrations(version integer PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now());`)
	if e != nil {
		return e
	}
	var version int
	e = tx.QueryRowContext(ctx, `SELECT COALESCE(max(version),0) FROM schema_migrations`).Scan(&version)
	if e != nil {
		return e
	}
	if version > 1 {
		return errors.New("database schema is newer than this binary")
	}
	if version < 1 {
		ddl, err := migrations.ReadFile("migrations/001_initial.sql")
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, string(ddl)); err != nil {
			return err
		}
		b, _ := json.Marshal(EmptyState())
		if _, e = tx.ExecContext(ctx, `INSERT INTO platform_state(id,document) VALUES(1,$1) ON CONFLICT DO NOTHING`, string(b)); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO schema_migrations(version) VALUES(1)`); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (p *Postgres) View(ctx context.Context) (State, error) {
	s := EmptyState()
	var b []byte
	e := p.db.QueryRowContext(ctx, `SELECT document FROM platform_state WHERE id=1`).Scan(&b)
	if e == nil {
		e = json.Unmarshal(b, &s)
	}
	return s, e
}
func (p *Postgres) Update(ctx context.Context, event Event, f func(*State) error) error {
	tx, e := p.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var b []byte
	if e = tx.QueryRowContext(ctx, `SELECT document FROM platform_state WHERE id=1 FOR UPDATE`).Scan(&b); e != nil {
		return e
	}
	s := EmptyState()
	if e = json.Unmarshal(b, &s); e != nil {
		return e
	}
	if e = f(&s); e != nil {
		return e
	}
	b, e = json.Marshal(s)
	if e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, `UPDATE platform_state SET document=$1 WHERE id=1`, string(b)); e != nil {
		return e
	}
	if event.Action != "" {
		if _, e = tx.ExecContext(ctx, `INSERT INTO audit_events(created_at,actor,action,target) VALUES($1,$2,$3,$4)`, event.At, event.Actor, event.Action, event.Target); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (p *Postgres) Audit(ctx context.Context) ([]Event, error) {
	rows, e := p.db.QueryContext(ctx, `SELECT created_at,actor,action,target FROM audit_events ORDER BY id DESC LIMIT 500`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var v Event
		if e = rows.Scan(&v.At, &v.Actor, &v.Action, &v.Target); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (p *Postgres) Close() error { return p.db.Close() }

// Memory is only used by unit tests. Runtime startup always requires PostgreSQL.
type Memory struct {
	mu     sync.Mutex
	s      State
	events []Event
}

func NewMemory() *Memory { return &Memory{s: EmptyState()} }
func clone(s State) State {
	b, _ := json.Marshal(s)
	out := EmptyState()
	_ = json.Unmarshal(b, &out)
	return out
}
func (m *Memory) View(context.Context) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return clone(m.s), nil
}
func (m *Memory) Update(_ context.Context, e Event, f func(*State) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := clone(m.s)
	if err := f(&s); err != nil {
		return err
	}
	m.s = s
	if e.Action != "" {
		m.events = append(m.events, e)
	}
	return nil
}
func (m *Memory) Audit(context.Context) ([]Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Event{}, m.events...), nil
}
func (m *Memory) Close() error { return nil }
