package postgres_test

import (
	"context"
	_ "github.com/different-ai/differently/internal/store/file"
	_ "github.com/different-ai/differently/internal/store/sqlite"
	"github.com/different-ai/differently/pkg/api"
	"testing"

	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/internal/store/postgres/postgrestest"
	"github.com/different-ai/differently/internal/store/storetest"
)

// TestConformance runs the shared store suite against a real database when
// DIFFERENTLY_TEST_POSTGRES_URL is set (each subtest gets an empty schema).
func TestConformance(t *testing.T) {
	dsn := postgrestest.DSN(t)
	if dsn == "" {
		t.Skip("set " + postgrestest.EnvDSN + " to run the postgres conformance suite")
	}
	storetest.Run(t, func(t *testing.T) store.Store { return postgrestest.Open(t, dsn) })
}

func TestOfflineTransfer(t *testing.T) {
	dsn := postgrestest.DSN(t)
	if dsn == "" {
		t.Skip("test database required")
	}
	ctx := context.Background()
	src := postgrestest.Open(t, dsn)
	id, err := src.Installation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := src.CreateOrg(ctx, api.Organization{ID: "o"}); err != nil {
		t.Fatal(err)
	}
	if err := src.CreateProject(ctx, api.Project{ID: "p", OrgID: "o"}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.AppendAudit(ctx, api.AuditEvent{Action: "transfer.test"}); err != nil {
		t.Fatal(err)
	}
	records, err := src.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, driver := range []string{"sqlite", "file"} {
		t.Run(driver, func(t *testing.T) {
			local, err := store.Open(ctx, driver, store.Options{DataDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer local.Close()
			if m, ok := local.(store.Migrator); ok {
				if err := m.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
			}
			port := local.(store.TransferStore)
			if err := port.Import(ctx, records); err != nil {
				t.Fatal(err)
			}
			restored, err := port.Export(ctx)
			if err != nil {
				t.Fatal(err)
			}
			back := postgrestest.Open(t, dsn)
			if err := back.Import(ctx, restored); err != nil {
				t.Fatal(err)
			}
			got, err := back.Installation(ctx)
			if err != nil || got != id {
				t.Fatal("installation changed")
			}
			ps, err := back.ListProjects(ctx, "o")
			if err != nil || len(ps) != 1 || ps[0].ID != "p" {
				t.Fatal("wrong project index")
			}
			if err := back.Import(ctx, restored); err == nil {
				t.Fatal("reused occupied database")
			}
		})
	}
}
