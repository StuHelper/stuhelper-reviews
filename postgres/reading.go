package postgres

import (
	"encoding/json"
	"slices"
	"time"

	sq "github.com/Masterminds/squirrel"
	reviews "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (t *transaction) List(f reviews.Filter) ([]reviews.Entry, error) {
	pageBuilder := sq.Select("e.id", "e.root_id", "e.owner", "e.data", "e.upvotes", "e.created_at").
		From("reviews.entries e")

	if f.Owner == "" {
		pageBuilder = pageBuilder.Where(sq.Eq{"e.state": "published"})
	} else {
		pageBuilder = pageBuilder.
			Where(sq.Eq{"e.owner": f.Owner}).
			Where("e.state IN ('published','pending','hidden','deleted')")
	}
	pageBuilder = pageBuilder.Where(sq.Expr("(e.expires_at IS NULL OR e.expires_at > ?)", f.Now))

	publishedRootExists := existsSubquery(
		sq.Select("1").
			From("reviews.entries root").
			Where("root.id = e.root_id").
			Where("root.state = 'published'").
			Where(sq.Expr("(root.expires_at IS NULL OR root.expires_at > ?)", f.Now)),
	)
	pageBuilder = pageBuilder.Where(sq.Or{
		sq.Expr("e.id = e.root_id"),
		publishedRootExists,
	})

	if f.Kind != "" {
		pageBuilder = pageBuilder.Where(sq.Eq{"e.kind": f.Kind})
	}
	if f.TargetID != "" {
		targets := append([]string{f.TargetID}, f.EquivalentTargets...)
		slices.Sort(targets)
		targets = slices.Compact(targets)
		if len(targets) == 1 {
			pageBuilder = pageBuilder.Where(sq.Eq{"e.target_id": targets[0]})
		} else {
			pageBuilder = pageBuilder.Where(sq.Expr("e.target_id = ANY(?::text[])", targets))
		}
	}
	if f.TermID != "" {
		pageBuilder = pageBuilder.Where(sq.Eq{"e.term_id": f.TermID})
	}
	if f.RootID != "" {
		pageBuilder = pageBuilder.Where(sq.Eq{"e.root_id": f.RootID})
	}
	if f.TeacherID != "" {
		teachers := append([]string{f.TeacherID}, f.EquivalentTeachers...)
		slices.Sort(teachers)
		teachers = slices.Compact(teachers)
		pageBuilder = pageBuilder.
			Where("e.kind = 'course'").
			Where(sq.Expr("(e.data->'teacher_ids') ??| ?::text[]", teachers))
	}
	if f.SchoolID != "" {
		pageBuilder = pageBuilder.Where(sq.Eq{"e.school_id": f.SchoolID})
	}
	if f.Featured != nil {
		pageBuilder = pageBuilder.Where(sq.Expr("COALESCE((e.data->>'featured')::boolean, false) = ?", *f.Featured))
	}
	if f.RatingGroup != "" {
		rating := "(e.data->'input'->'ratings'->>0)::int"
		switch f.RatingGroup {
		case "low":
			pageBuilder = pageBuilder.Where("e.kind = 'course' AND " + rating + " IN (1,2)")
		case "mid":
			pageBuilder = pageBuilder.Where("e.kind = 'course' AND " + rating + " = 3")
		case "high":
			pageBuilder = pageBuilder.Where("e.kind = 'course' AND " + rating + " IN (4,5)")
		default:
			return nil, reviews.ErrInput
		}
	}
	if f.HasTeacherReply != nil {
		pageBuilder = pageBuilder.Where("e.id = e.root_id AND e.kind IN ('course','mentor')")
		if *f.HasTeacherReply {
			notClosed := existsSubquery(
				sq.Select("1").
					From("reviews.closed_owners c").
					Where("c.owner = tr.owner"),
			)
			notClosedSQL, _, err := notClosed.ToSql()
			if err != nil {
				return nil, reviews.ErrUnavailable
			}
			teacherReplyExists := existsSubquery(
				sq.Select("1").
					From("reviews.entries tr").
					Where("tr.root_id = e.id").
					Where("tr.kind = 'reply'").
					Where("tr.state = 'published'").
					Where(sq.Expr("(tr.expires_at IS NULL OR tr.expires_at > ?)", f.Now)).
					Where("COALESCE((tr.data->>'teacher_reply')::boolean, false)").
					Where("NOT " + notClosedSQL),
			)
			pageBuilder = pageBuilder.Where(teacherReplyExists)
		}
	}

	downvotesSubSQL, _, err := sq.Select("count(*)").
		From("reviews.votes v").
		Where("v.id = e.id").
		Where("v.value = -1").
		Prefix("(").Suffix(")").
		ToSql()
	if err != nil {
		return nil, reviews.ErrUnavailable
	}

	order := []string{"e.id"}
	switch f.Sort {
	case "newest":
		order = []string{"e.created_at DESC", "e.id DESC"}
		if f.CursorTime != nil {
			pageBuilder = pageBuilder.Where(sq.Expr("(e.created_at, e.id) < (?, ?)", *f.CursorTime, f.CursorID))
		}
	case "oldest":
		order = []string{"e.created_at", "e.id"}
		if f.CursorTime != nil {
			pageBuilder = pageBuilder.Where(sq.Expr("(e.created_at, e.id) > (?, ?)", *f.CursorTime, f.CursorID))
		}
	case "upvotes":
		order = []string{"e.upvotes DESC", "e.created_at DESC", "e.id DESC"}
		if f.CursorVotes != nil && f.CursorTime != nil {
			pageBuilder = pageBuilder.Where(sq.Expr("(e.upvotes, e.created_at, e.id) < (?, ?, ?)", *f.CursorVotes, *f.CursorTime, f.CursorID))
		}
	case "recommended":
		featured := "(CASE WHEN COALESCE((e.data->>'featured')::boolean, false) THEN 1 ELSE 0 END)"
		score := "(e.upvotes - " + downvotesSubSQL + ")"
		pageBuilder = pageBuilder.
			Column(featured + " AS featured_rank").
			Column(score + " AS net_score")
		order = []string{"featured_rank DESC", "net_score DESC", "e.upvotes DESC", "e.created_at DESC", "e.id DESC"}
		if f.CursorFeatured != nil && f.CursorScore != nil && f.CursorVotes != nil && f.CursorTime != nil {
			pageBuilder = pageBuilder.Where(sq.Expr(
				"("+featured+", "+score+", e.upvotes, e.created_at, e.id) < (?, ?, ?, ?, ?)",
				*f.CursorFeatured, *f.CursorScore, *f.CursorVotes, *f.CursorTime, f.CursorID,
			))
		}
	default:
		if f.After != "" {
			pageBuilder = pageBuilder.Where(sq.Gt{"e.id": f.After})
		}
	}

	pageSQL, pageArgs, err := pageBuilder.OrderBy(order...).Limit(uint64(f.Limit + 1)).ToSql()
	if err != nil {
		return nil, reviews.ErrUnavailable
	}

	myVoteExpr := sq.Select("value").
		From("reviews.votes v").
		Where("v.id = e.id").
		Where(sq.Eq{"v.subject": f.Viewer}).
		Prefix("COALESCE((").
		Suffix("), 0)")

	query, args, err := psql.Select("e.data", "i.data", "e.upvotes").
		Column(downvotesSubSQL).
		Column(myVoteExpr).
		From("page e").
		Join("reviews.identities i ON i.root_id = e.root_id AND i.subject = e.owner").
		OrderBy(order...).
		Prefix("WITH page AS MATERIALIZED ("+pageSQL+")", pageArgs...).
		ToSql()
	if err != nil {
		return nil, reviews.ErrUnavailable
	}
	return t.projected(query, args...)
}

func (t *transaction) AdminEntries(school, kind, state, after string, limit int, now time.Time) ([]reviews.Entry, error) {
	return t.AdminEntriesFiltered(reviews.AdminFilter{
		SchoolID: school,
		Kind:     kind,
		State:    state,
		Sort:     "id",
		After:    after,
		Limit:    limit,
		Now:      now,
	})
}

func (t *transaction) AdminEntriesFiltered(f reviews.AdminFilter) ([]reviews.Entry, error) {
	sb := psql.Select("e.data", "i.data", "0", "0", "0").
		From("reviews.entries e").
		Join("reviews.entries root ON root.id = e.root_id").
		Join("reviews.identities i ON i.root_id = e.root_id AND i.subject = e.owner").
		Where(sq.Eq{"e.school_id": f.SchoolID}).
		Where("e.state <> 'withdrawn'").
		Where("root.state <> 'withdrawn'").
		Where(sq.Expr("(e.expires_at IS NULL OR e.expires_at > ?)", f.Now)).
		Where(sq.Expr("(root.expires_at IS NULL OR root.expires_at > ?)", f.Now))

	if f.Kind != "" {
		sb = sb.Where(sq.Eq{"e.kind": f.Kind})
	}
	if f.State != "" {
		sb = sb.Where(sq.Eq{"e.state": f.State})
	}
	if f.TargetID != "" {
		sb = sb.Where(sq.Expr("(e.target_id = ? OR e.target_id = ANY(?::text[]))", f.TargetID, f.EquivalentTargets))
	}
	if f.RootID != "" {
		sb = sb.Where(sq.Eq{"e.root_id": f.RootID})
	}
	if f.ReviewRequested != nil {
		revReqExpr := "(COALESCE((e.data->>'review_requested')::boolean, false) AND e.state IN ('pending','published'))"
		sb = sb.Where(sq.Expr(revReqExpr+" = ?", *f.ReviewRequested))
	}
	if f.Featured != nil {
		sb = sb.Where(sq.Expr("COALESCE((e.data->>'featured')::boolean, false) = ?", *f.Featured))
	}

	switch f.Sort {
	case "newest":
		if f.CursorTime != nil {
			sb = sb.Where(sq.Expr("(e.created_at, e.id) < (?, ?)", *f.CursorTime, f.CursorID))
		}
		sb = sb.OrderBy("e.created_at DESC", "e.id DESC")
	case "oldest":
		if f.CursorTime != nil {
			sb = sb.Where(sq.Expr("(e.created_at, e.id) > (?, ?)", *f.CursorTime, f.CursorID))
		}
		sb = sb.OrderBy("e.created_at", "e.id")
	default:
		sb = sb.Where(sq.Gt{"e.id": f.After}).OrderBy("e.id")
	}

	query, args, err := sb.Limit(uint64(f.Limit)).ToSql()
	if err != nil {
		return nil, reviews.ErrUnavailable
	}
	return t.projected(query, args...)
}

func (t *transaction) IdentityByHandle(root, handle string) (reviews.Identity, error) {
	start := time.Now()
	rawRows, err := t.q.ListIdentityByHandle(t.ctx, db.ListIdentityByHandleParams{
		RootID:  root,
		Column2: handle,
	})
	rows, err := decodeMany[reviews.Identity](t, "list", start, rawRows, err)
	if err != nil {
		return reviews.Identity{}, err
	}
	if len(rows) == 0 {
		return reviews.Identity{}, reviews.ErrNotFound
	}
	if len(rows) != 1 {
		return reviews.Identity{}, reviews.ErrConflict
	}
	return rows[0], nil
}

func (t *transaction) AuditRead(event reviews.Event) error {
	raw, err := json.Marshal(event)
	if err != nil {
		return reviews.ErrInput
	}
	start := time.Now()
	return t.repo.safeOp(t.ctx, "save", start, t.q.InsertAudit(t.ctx, db.InsertAuditParams{
		ID:     event.ID,
		Reason: event.Reason,
		Data:   raw,
	}))
}
