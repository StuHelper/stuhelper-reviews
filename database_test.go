package reviews_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/StuHelper/stuhelper-reviews/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openPool(t *testing.T, cfg *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func singleConnPool(t *testing.T, repo *postgres.Repository) {
	t.Helper()
	cfg := repo.Pool.Config().Copy()
	cfg.MaxConns = 1
	cfg.MinConns = 0
	p := openPool(t, cfg)
	old := repo.Pool
	repo.Pool = p
	t.Cleanup(func() {
		p.Close()
		repo.Pool = old
	})
}

func rerunMigrate(t *testing.T, ctx context.Context, migration *pgxpool.Pool) {
	t.Helper()
	if _, err := migration.Exec(ctx, `DROP TABLE IF EXISTS reviews.goose_db_version, reviews.schema_migration_checksums`); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Migrate(ctx, migration); err != nil {
		t.Fatal(err)
	}
}

func database(t *testing.T) (*postgres.Repository, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("STUHELPER_REVIEWS_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated PostgreSQL test DSN is required")
	}
	baseCfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		t.Fatal("invalid test DSN")
	}
	admin := openPool(t, baseCfg)
	b := make([]byte, 6)
	if _, e = rand.Read(b); e != nil {
		t.Fatal(e)
	}
	name := "academic_reviews_" + hex.EncodeToString(b)
	role := name + "_runtime"
	if _, e = admin.Exec(ctx, `CREATE DATABASE `+name); e != nil {
		t.Fatal(e)
	}
	if _, e = admin.Exec(ctx, `CREATE ROLE `+role+` LOGIN`); e != nil {
		t.Fatal(e)
	}
	dbcfg := baseCfg.Copy()
	dbcfg.ConnConfig.Database = name
	migration := openPool(t, dbcfg)
	t.Cleanup(func() {
		migration.Close()
		if _, e := admin.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`); e != nil {
			t.Error(e)
		}
		if _, e := admin.Exec(ctx, `DROP ROLE `+role); e != nil {
			t.Error(e)
		}
		admin.Close()
	})
	if e = postgres.Migrate(ctx, migration); e != nil {
		t.Fatal(e)
	}
	grants := `
		REVOKE ALL ON SCHEMA public FROM PUBLIC;
		GRANT CONNECT ON DATABASE ` + name + ` TO ` + role + `;
		GRANT USAGE ON SCHEMA reviews TO ` + role + `;
		GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA reviews TO ` + role + `;
		GRANT SELECT,INSERT,UPDATE,DELETE ON reviews.entries,reviews.votes,reviews.drafts,reviews.replays,reviews.activity_contributions,reviews.teacher_notes TO ` + role + `;
		GRANT SELECT,INSERT,UPDATE ON reviews.identities,reviews.presentations,reviews.activity_buckets,reviews.outbox_events,reviews.inbox_receipts,reviews.inbox_revisions TO ` + role + `;
		GRANT SELECT,INSERT ON reviews.audit,reviews.history,reviews.presentation_history,reviews.discovery_history,reviews.activity_history,reviews.closed_owners TO ` + role + `;
		GRANT SELECT ON reviews.audit_retention,reviews.discovery_retention,reviews.activity_retention TO ` + role + `;
		GRANT SELECT ON reviews.entry_public_ids,reviews.list_cursor_key TO ` + role + `;
		GRANT EXECUTE ON FUNCTION reviews.prune_delivered_outbox(timestamptz, integer) TO ` + role + `;
		CREATE SCHEMA unrelated;
		CREATE TABLE unrelated.private_data(id integer);
		REVOKE ALL ON SCHEMA unrelated FROM PUBLIC;
	`
	if _, e = migration.Exec(ctx, grants); e != nil {
		t.Fatal(e)
	}
	if err := (&postgres.Repository{Pool: migration}).CheckRuntime(ctx); err == nil {
		t.Fatal("CheckRuntime accepted migration identity")
	}
	runtime := dbcfg.Copy()
	runtime.ConnConfig.User = role
	runtime.ConnConfig.Password = ""
	runtime.MaxConns = 12
	pool := openPool(t, runtime)
	t.Cleanup(pool.Close)
	repo := &postgres.Repository{Pool: pool}
	if err := repo.CheckRuntime(ctx); err != nil {
		t.Fatalf("CheckRuntime rejected runtime role: %v", err)
	}
	for _, forbiddenSQL := range []string{
		`SELECT * FROM unrelated.private_data`,
		`CREATE TABLE reviews.forbidden_ddl(id integer)`,
		`DELETE FROM reviews.audit`,
		`DELETE FROM reviews.history`,
		`UPDATE reviews.history SET revision=0`,
		`DELETE FROM reviews.discovery_history`,
		`DELETE FROM reviews.entry_public_ids`,
		`DELETE FROM reviews.list_cursor_key`,
		`INSERT INTO reviews.entry_public_ids(entry_id,public_id) VALUES('unassigned','000000000000')`,
		`UPDATE reviews.entry_public_ids SET public_id='000000000000'`,
		`UPDATE reviews.activity_history SET revision=0`,
		`DELETE FROM reviews.outbox_events`,
		`DELETE FROM reviews.closed_owners`,
		`UPDATE reviews.audit_retention SET revision=0`,
		`INSERT INTO reviews.goose_db_version(version_id,is_applied) VALUES(999,true)`,
	} {
		if _, e = pool.Exec(ctx, forbiddenSQL); e == nil {
			t.Fatalf("runtime identity executed forbidden SQL: %s", forbiddenSQL)
		}
	}
	return repo, migration
}

// Confirmed outbox events are removed by a dedicated maintenance role.
func outboxPruner(t *testing.T, migration *pgxpool.Pool) *postgres.Repository {
	t.Helper()
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(os.Getenv("STUHELPER_REVIEWS_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	if err = migration.QueryRow(ctx, "SELECT current_database()").Scan(&cfg.ConnConfig.Database); err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User = cfg.ConnConfig.Database + "_outbox_pruner"
	cfg.ConnConfig.Password = ""
	role := pgx.Identifier{cfg.ConnConfig.User}.Sanitize()
	if _, err = migration.Exec(ctx, "CREATE ROLE "+role+" LOGIN"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := migration.Exec(ctx, "DROP OWNED BY "+role+"; DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	if _, err = migration.Exec(ctx, "GRANT USAGE ON SCHEMA reviews TO "+role+"; GRANT EXECUTE ON FUNCTION reviews.prune_delivered_outbox(timestamptz, integer) TO "+role); err != nil {
		t.Fatal(err)
	}
	pool := openPool(t, cfg)
	t.Cleanup(pool.Close)
	return &postgres.Repository{Pool: pool}
}
