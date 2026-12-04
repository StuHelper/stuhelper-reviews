package reviews_test

import (
	"strings"
	"testing"

	"github.com/StuHelper/stuhelper-reviews/postgres"
)

func TestGuardCutoverPreservesUntransferredCases(t *testing.T) {
	_, migration := database(t)
	if _, err := migration.Exec(`
		CREATE TABLE reviews.reading_cases(id text PRIMARY KEY);
		CREATE TABLE reviews.reading_appeals(id text PRIMARY KEY, case_id text NOT NULL REFERENCES reviews.reading_cases(id));
		INSERT INTO reviews.reading_cases VALUES ('a-case');
		INSERT INTO reviews.reading_appeals VALUES ('an-appeal', 'a-case');
	`); err != nil {
		t.Fatal(err)
	}

	if _, err := migration.Exec(postgres.Schema); err == nil || !strings.Contains(err.Error(), "verified Guard transfer") {
		t.Fatalf("reapply with untransferred cases = %v", err)
	}
	var retained int
	if err := migration.QueryRow("SELECT count(*) FROM reviews.reading_appeals").Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("untransferred appeal count = %d, err = %v", retained, err)
	}

	tx, err := migration.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("SET LOCAL stuhelper.review_guard_transfer_verified = 'on'"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(postgres.Schema); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var retired bool
	if err := migration.QueryRow(`SELECT to_regclass('reviews.reading_cases') IS NULL
		AND to_regclass('reviews.reading_appeals') IS NULL
		AND to_regclass('reviews.entries') IS NOT NULL`).Scan(&retired); err != nil || !retired {
		t.Fatalf("Guard cutover did not retire only the old reading tables: %v, %v", retired, err)
	}
}
