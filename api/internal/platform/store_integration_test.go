package platform

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestPostgresPersistence(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable TEST_DATABASE_URL")
	}
	ctx, c := context.WithTimeout(context.Background(), 10*time.Second)
	defer c()
	p, e := OpenPostgres(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	id := "integration-test"
	if e = p.Update(ctx, event("test", "persistence.test", id), func(s *State) error { s.Projects[id] = Project{ID: id, Name: "Persisted"}; return nil }); e != nil {
		t.Fatal(e)
	}
	p.Close()
	p, e = OpenPostgres(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	s, e := p.View(ctx)
	if e != nil || s.Projects[id].Name != "Persisted" {
		t.Fatal("state not persisted", e)
	}
}

func TestPostgresAtomicAuditRollback(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable TEST_DATABASE_URL")
	}
	p, e := OpenPostgres(context.Background(), dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	before, _ := p.Audit(context.Background())
	err := p.Update(context.Background(), event("test", "must-not-commit", ""), func(s *State) error {
		s.Projects["rollback-test"] = Project{ID: "rollback-test"}
		return context.Canceled
	})
	after, _ := p.Audit(context.Background())
	s, _ := p.View(context.Background())
	if err == nil || len(before) != len(after) || s.Projects["rollback-test"].ID != "" {
		t.Fatal("rejected transaction leaked")
	}
}
