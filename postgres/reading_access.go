package postgres

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	m "github.com/StuHelper/stuhelper-reviews"
)

var _ m.ReadingAccessRepository = (*Repository)(nil)

const caseColumns = `c.id,c.owner,c.revision,c.state,c.until_at,c.created_at,c.updated_at,c.resolved_at,
 EXISTS (SELECT 1 FROM reviews.reading_appeals a WHERE a.case_id=c.id), clock_timestamp()`

type readingCase struct {
	m.ReadingCase
	owner    string
	state    string
	until    sql.NullTime
	resolved sql.NullTime
	now      time.Time
}

func scanReadingCase(row interface{ Scan(...any) error }) (readingCase, error) {
	var c readingCase
	var hasAppeal bool
	err := row.Scan(&c.ID, &c.owner, &c.Revision, &c.state, &c.until, &c.CreatedAt, &c.UpdatedAt, &c.resolved, &hasAppeal, &c.now)
	if err != nil {
		return c, safe(err)
	}
	c.CreatedAt, c.UpdatedAt, c.now = c.CreatedAt.UTC(), c.UpdatedAt.UTC(), c.now.UTC()
	c.Stage = readingCaseStage(c.resolved.Valid, hasAppeal)
	c.Restriction = effectiveReadingState(c.ID, c.state, c.until, c.now)
	if c.Restriction.State != "clear" {
		c.Restriction.SetAppealPath()
	}
	c.AllowedActions = []string{}
	return c, nil
}

func readingCaseStage(resolved, appealed bool) string {
	switch {
	case resolved:
		return "resolved"
	case appealed:
		return "appealed"
	default:
		return "awaiting_review"
	}
}

func effectiveReadingState(id, state string, until sql.NullTime, now time.Time) m.ReadingState {
	out := m.ReadingState{State: "clear"}
	if state == "permanent" || state == "temporary" && until.Time.After(now) {
		out.CaseID, out.State = id, state
		if until.Valid {
			at := until.Time.UTC()
			out.Until = &at
		}
	}
	return out
}

func readCurrentState(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, owner string) (m.ReadingState, error) {
	var id, state string
	var until sql.NullTime
	var now time.Time
	err := db.QueryRowContext(ctx, `SELECT id,state,until_at,statement_timestamp() FROM reviews.reading_cases
 WHERE owner=$1 AND (state='permanent' OR state='temporary' AND until_at>statement_timestamp())
 ORDER BY created_at DESC,id DESC LIMIT 1`, owner).Scan(&id, &state, &until, &now)
	if errors.Is(err, sql.ErrNoRows) {
		return m.ReadingState{State: "clear"}, nil
	}
	out := effectiveReadingState(id, state, until, now)
	out.SetAppealPath()
	return out, safe(err)
}

func (r *Repository) CurrentReadingState(ctx context.Context, owner string) (m.ReadingState, error) {
	return readCurrentState(ctx, r.DB, owner)
}

func (r *Repository) TakeReadingQuota(ctx context.Context, owner string, limit int) (int, error) {
	var seconds int
	err := r.DB.QueryRowContext(ctx, `SELECT reviews.take_reading_quota($1,$2)`, owner, limit).Scan(&seconds)
	return seconds, safe(err)
}

func (r *Repository) OwnReadingRestriction(ctx context.Context, owner string) (m.ReadingRestriction, error) {
	var id, state string
	var until, resolved, submitted sql.NullTime
	var appealID sql.NullString
	var now time.Time
	err := r.DB.QueryRowContext(ctx, `SELECT c.id,c.state,c.until_at,c.resolved_at,a.id,a.submitted_at,statement_timestamp()
 FROM (
 SELECT id,state,until_at,resolved_at FROM reviews.reading_cases WHERE owner=$1
 ORDER BY (state='permanent' OR state='temporary' AND until_at>statement_timestamp()) DESC,created_at DESC,id DESC LIMIT 1
 ) c LEFT JOIN LATERAL (
 SELECT id,submitted_at FROM reviews.reading_appeals WHERE case_id=c.id ORDER BY submitted_at DESC,id DESC LIMIT 1
 ) a ON true`, owner).Scan(&id, &state, &until, &resolved, &appealID, &submitted, &now)
	if errors.Is(err, sql.ErrNoRows) {
		return m.ReadingRestriction{ReadingState: m.ReadingState{State: "clear"}}, nil
	}
	if err != nil {
		return m.ReadingRestriction{}, safe(err)
	}
	out := m.ReadingRestriction{
		ReadingState: effectiveReadingState(id, state, until, now),
		CaseStage:    readingCaseStage(resolved.Valid, appealID.Valid),
	}
	out.CaseID = id
	if appealID.Valid {
		out.Appeal = &m.ReadingAppealReceipt{ID: appealID.String, SubmittedAt: submitted.Time.UTC()}
	}
	if state != "clear" && out.CaseStage != "appealed" {
		out.SetAppealPath()
	}
	return out, nil
}

func (r *Repository) RecordReadingCoverage(ctx context.Context, owner, keyVersion, digest string) error {
	_, err := r.DB.ExecContext(ctx, `INSERT INTO reviews.reading_coverage(owner,window_start,key_version,object_digest)
 VALUES ($1,date_bin(interval '1 minute',statement_timestamp(),timestamptz '2000-01-01 UTC'),$2,$3) ON CONFLICT DO NOTHING`, owner, keyVersion, digest)
	return safe(err)
}

func (t *transaction) lockReadingAccount(owner string) error {
	_, err := t.tx.ExecContext(t.ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 880746731))`, owner)
	return safe(err)
}

func (t *transaction) readingAudit(id, actor, action, reason string) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO reviews.reading_case_audit(id,case_id,actor,action,reason,recorded_at)
 VALUES ($1,nullif($2,''),$3,$4,$5,clock_timestamp())`, rand.Text(), id, actor, action, reason)
	return safe(err)
}

func (t *transaction) readingEvent(id, actor, action, reason string, revision int64, at time.Time) error {
	if err := t.readingAudit(id, actor, action, reason); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Revision int64  `json:"revision"`
		Action   string `json:"action"`
	}{revision, action})
	if err != nil {
		return m.ErrUnavailable
	}
	return t.saveEnvelope(m.Envelope{
		SpecVersion: "1.0", ID: rand.Text(), Source: "reviews", Subject: "reading-case/" + id,
		Type: "reviews.reading_case_changed.v1", Time: at, Data: data,
	})
}

func (r *Repository) RecordReadingHit(ctx context.Context, owner, keyVersion string) (state m.ReadingState, created bool, err error) {
	state.State = "clear"
	err = r.Transaction(ctx, func(tx m.Transaction) error {
		t := tx.(*transaction)
		if e := t.lockReadingAccount(owner); e != nil {
			return e
		}
		current, e := readCurrentState(ctx, t.tx, owner)
		if e != nil || current.State != "clear" {
			state = current
			return e
		}
		var now time.Time
		if e = t.tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
			return safe(e)
		}

		// Only prior successful, authorized community detail responses contribute.
		var coverage int
		if e = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT DISTINCT object_digest FROM reviews.reading_coverage WHERE owner=$1 AND key_version=$3
 AND window_start >= date_bin(interval '1 minute',$2::timestamptz,timestamptz '2000-01-01 UTC')-interval '9 minutes'
 AND window_start > COALESCE((
 SELECT date_bin(interval '1 minute',max(recorded_at),timestamptz '2000-01-01 UTC') FROM reviews.reading_evidence
 WHERE owner=$1 AND recorded_at>$2-interval '10 minutes'),'-infinity'::timestamptz)
 AND window_start <= $2 LIMIT 60) AS observed`, owner, now, keyVersion).Scan(&coverage); e != nil {
			return safe(e)
		}
		if coverage < 60 {
			return nil
		}
		inserted, e := t.tx.ExecContext(ctx, `INSERT INTO reviews.reading_evidence(owner,window_start,recorded_at,coverage,key_version)
 VALUES ($1,date_bin(interval '5 minutes',$2::timestamptz,timestamptz '2000-01-01 UTC'),$2,$3,$4)
 ON CONFLICT DO NOTHING`, owner, now, coverage, keyVersion)
		if e != nil {
			return safe(e)
		}
		n, e := inserted.RowsAffected()
		if e != nil || n == 0 {
			return safe(e)
		}
		var windows int
		if e = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM reviews.reading_evidence
 WHERE owner=$1 AND recorded_at>$2 AND NOT retired AND case_id IS NULL`, owner, now.Add(-24*time.Hour)).Scan(&windows); e != nil {
			return safe(e)
		}
		if windows < 3 {
			return nil
		}
		id := rand.Text()
		until := now.UTC().Add(24 * time.Hour)
		if _, e = t.tx.ExecContext(ctx, `INSERT INTO reviews.reading_cases(id,owner,revision,state,until_at,created_at,updated_at)
 VALUES ($1,$2,1,'temporary',$3,$4,$4)`, id, owner, until, now); e != nil {
			return safe(e)
		}
		if _, e = t.tx.ExecContext(ctx, `UPDATE reviews.reading_evidence SET case_id=$3
 WHERE owner=$1 AND recorded_at>$2 AND NOT retired AND case_id IS NULL`, owner, now.Add(-24*time.Hour), id); e != nil {
			return safe(e)
		}
		if e = t.readingEvent(id, "", "automatic", "", 1, now); e != nil {
			return e
		}
		state = effectiveReadingState(id, "temporary", sql.NullTime{Time: until, Valid: true}, now)
		state.SetAppealPath()
		created = true
		return nil
	})
	return state, created && err == nil, err
}

func (r *Repository) ListReadingCases(ctx context.Context, actor, stage, after string, limit int) (page m.ReadingCasePage, err error) {
	page.Items = []m.ReadingCase{}
	err = r.Transaction(ctx, func(tx m.Transaction) error {
		t := tx.(*transaction)
		rows, e := t.tx.QueryContext(ctx, `SELECT `+caseColumns+` FROM reviews.reading_cases c
 WHERE c.id COLLATE "C">$1 AND (c.resolved_at IS NULL)=($2='open') ORDER BY c.id COLLATE "C" LIMIT $3`, after, stage, limit+1)
		if e != nil {
			return safe(e)
		}
		defer rows.Close()
		for rows.Next() {
			if len(page.Items) == limit {
				page.NextCursor = page.Items[limit-1].ID
				break
			}
			row, e := scanReadingCase(rows)
			if e != nil {
				return e
			}
			page.Items = append(page.Items, row.ReadingCase)
		}
		if e = rows.Err(); e != nil {
			return safe(e)
		}
		if e = rows.Close(); e != nil {
			return safe(e)
		}
		return t.readingAudit("", actor, "list", "")
	})
	return page, err
}

func (r *Repository) InspectReadingCase(ctx context.Context, actor, id string) (result m.ReadingCase, err error) {
	err = r.Transaction(ctx, func(tx m.Transaction) error {
		t := tx.(*transaction)
		c, e := scanReadingCase(t.tx.QueryRowContext(ctx, `SELECT `+caseColumns+` FROM reviews.reading_cases c WHERE c.id=$1 FOR SHARE`, id))
		if e != nil {
			return e
		}
		result = c.ReadingCase
		if e = t.readingCaseDetail(&result); e != nil {
			return e
		}
		return t.readingAudit(id, actor, "inspect", "")
	})
	return result, err
}

func (t *transaction) readingCaseDetail(c *m.ReadingCase) error {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT window_start,coverage FROM reviews.reading_evidence WHERE case_id=$1 ORDER BY window_start`, c.ID)
	if err != nil {
		return safe(err)
	}
	for rows.Next() {
		item := m.ReadingEvidenceSummary{Signal: m.ReadingEvidenceRule}
		if err = rows.Scan(&item.Window, &item.Coverage); err != nil {
			rows.Close()
			return safe(err)
		}
		item.Window = item.Window.UTC()
		c.Evidence = append(c.Evidence, item)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return safe(err)
	}
	var appeal m.ReadingAppeal
	err = t.tx.QueryRowContext(t.ctx, `SELECT id,submitted_at,message FROM reviews.reading_appeals
 WHERE case_id=$1 ORDER BY submitted_at DESC,id DESC LIMIT 1`, c.ID).Scan(&appeal.ID, &appeal.SubmittedAt, &appeal.Message)
	switch {
	case err == nil:
		appeal.SubmittedAt = appeal.SubmittedAt.UTC()
		c.Appeal = &appeal
	case !errors.Is(err, sql.ErrNoRows):
		return safe(err)
	}
	rows, err = t.tx.QueryContext(t.ctx, `SELECT action,recorded_at,
 CASE WHEN action='appeal' THEN '' ELSE actor END,reason FROM reviews.reading_case_audit
 WHERE case_id=$1 ORDER BY recorded_at DESC,id DESC LIMIT 50`, c.ID)
	if err != nil {
		return safe(err)
	}
	defer rows.Close()
	for rows.Next() {
		var item m.ReadingCaseAudit
		if err = rows.Scan(&item.Action, &item.At, &item.Actor, &item.Reason); err != nil {
			return safe(err)
		}
		item.At = item.At.UTC()
		c.Audit = append(c.Audit, item)
	}
	return safe(rows.Err())
}

func (t *transaction) readingCaseForUpdate(id, owner string) (readingCase, error) {
	if err := t.tx.QueryRowContext(t.ctx, `SELECT owner FROM reviews.reading_cases WHERE id=$1 AND ($2='' OR owner=$2)`,
		id, owner).Scan(&owner); err != nil {
		return readingCase{}, safe(err)
	}
	if err := t.lockReadingAccount(owner); err != nil {
		return readingCase{}, err
	}
	return scanReadingCase(t.tx.QueryRowContext(t.ctx, `SELECT `+caseColumns+` FROM reviews.reading_cases c WHERE c.id=$1 AND c.owner=$2 FOR UPDATE`, id, owner))
}

func (r *Repository) MakeReadingDecision(ctx context.Context, actor, id, key string, in m.ReadingDecision) (result m.ReadingCase, err error) {
	payload, _ := json.Marshal(in)
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])
	err = r.Transaction(ctx, func(tx m.Transaction) error {
		t := tx.(*transaction)
		c, e := t.readingCaseForUpdate(id, "")
		if e != nil {
			return e
		}
		var previous string
		var raw []byte
		e = t.tx.QueryRowContext(ctx, `SELECT request_digest,result FROM reviews.reading_decisions WHERE case_id=$1 AND actor=$2 AND request_key=$3`, id, actor, key).Scan(&previous, &raw)
		switch {
		case e == nil:
			if previous != digest {
				return m.NewErrorDetail(m.ErrConflict, "idempotency_mismatch", "", nil)
			}
			if json.Unmarshal(raw, &result) != nil {
				return m.ErrUnavailable
			}
			return nil
		case !errors.Is(e, sql.ErrNoRows):
			return safe(e)
		}
		if c.Revision != in.ExpectedRevision {
			return m.NewErrorDetail(m.ErrConflict, "stale_revision", "", &c.Revision)
		}
		if !slices.Contains(c.Actions(), in.Action) {
			return m.NewErrorDetail(m.ErrConflict, "invalid_transition", "", nil)
		}
		if in.Action == "permanent" {
			current, e := readCurrentState(ctx, t.tx, c.owner)
			if e != nil {
				return e
			}
			if current.CaseID != "" && current.CaseID != id {
				return m.NewErrorDetail(m.ErrConflict, "invalid_transition", "", nil)
			}
			c.state, c.until = "permanent", sql.NullTime{}
		}
		if in.Action == "lift" {
			c.state, c.until = "clear", sql.NullTime{}
			if _, e = t.tx.ExecContext(ctx, `UPDATE reviews.reading_evidence SET retired=true WHERE owner=$1 AND (case_id IS NULL OR case_id=$2) AND NOT retired`, c.owner, id); e != nil {
				return safe(e)
			}
			if _, e = t.tx.ExecContext(ctx, `DELETE FROM reviews.reading_coverage WHERE owner=$1`, c.owner); e != nil {
				return safe(e)
			}
		}
		c.Revision++
		c.Stage, c.UpdatedAt = "resolved", c.now
		c.Restriction = effectiveReadingState(c.ID, c.state, c.until, c.now)
		if _, e = t.tx.ExecContext(ctx, `UPDATE reviews.reading_cases SET state=$2,until_at=$3,revision=$4,updated_at=$5,resolved_at=$5 WHERE id=$1`, id, c.state, c.until, c.Revision, c.now); e != nil {
			return safe(e)
		}
		if e = t.readingEvent(id, actor, in.Action, in.Reason, c.Revision, c.now); e != nil {
			return e
		}
		result = c.ReadingCase
		return t.save(`INSERT INTO reviews.reading_decisions(case_id,actor,request_key,request_digest,result) VALUES ($1,$2,$3,$4,$5)`, result, id, actor, key, digest)
	})
	return result, err
}

func (r *Repository) SubmitReadingAppeal(ctx context.Context, owner, id, key, message string) (result m.ReadingAppealReceipt, err error) {
	if owner == "" {
		return result, m.ErrUnauthenticated
	}
	err = r.Transaction(ctx, func(tx m.Transaction) error {
		t := tx.(*transaction)
		c, e := t.readingCaseForUpdate(id, owner)
		if e != nil {
			return e
		}
		var stored string
		e = t.tx.QueryRowContext(ctx, `SELECT id,submitted_at,message FROM reviews.reading_appeals WHERE case_id=$1 AND request_key=$2`, id, key).Scan(&result.ID, &result.SubmittedAt, &stored)
		switch {
		case e == nil:
			if stored != message {
				return m.NewErrorDetail(m.ErrConflict, "idempotency_mismatch", "", nil)
			}
			result.SubmittedAt = result.SubmittedAt.UTC()
			return nil
		case !errors.Is(e, sql.ErrNoRows):
			return safe(e)
		}
		if c.Stage == "appealed" || c.state == "clear" {
			return m.NewErrorDetail(m.ErrConflict, "invalid_transition", "", nil)
		}
		result = m.ReadingAppealReceipt{ID: rand.Text(), SubmittedAt: c.now.UTC()}
		if _, e = t.tx.ExecContext(ctx, `INSERT INTO reviews.reading_appeals(id,case_id,request_key,message,submitted_at) VALUES ($1,$2,$3,$4,$5)`, result.ID, id, key, message, c.now); e != nil {
			return safe(e)
		}
		if _, e = t.tx.ExecContext(ctx, `UPDATE reviews.reading_cases SET resolved_at=NULL,updated_at=$2,revision=revision+1 WHERE id=$1`, id, c.now); e != nil {
			return safe(e)
		}
		return t.readingEvent(id, owner, "appeal", "", c.Revision+1, c.now)
	})
	return result, err
}

func (r *Repository) ReadingCaseBacklog(ctx context.Context) (int64, error) {
	var count int64
	err := r.DB.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT 1 FROM reviews.reading_cases WHERE resolved_at IS NULL LIMIT 10000) AS pending`).Scan(&count)
	return count, safe(err)
}

// A migration-owned function performs bounded cleanup while the runtime role
// retains append-only access to case audit and no direct case deletion rights.
func (r *Repository) PruneReadingAccess(ctx context.Context, limit int) error {
	_, err := r.DB.ExecContext(ctx, `SELECT reviews.prune_reading_access($1)`, limit)
	return safe(err)
}
