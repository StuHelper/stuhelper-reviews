package postgres

import (
	"encoding/json"
	"errors"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

var _ r.PersonalContextTransaction = (*transaction)(nil)

func (t *transaction) DraftCount(owner string) (int, error) {
	count, err := t.q.GetDraftCount(t.ctx, owner)
	return int(count), safe(err)
}

func (t *transaction) ParentSummaries(ids []string) (map[string]r.ParentSummary, error) {
	out := map[string]r.ParentSummary{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := t.q.ListParentSummaries(t.ctx, ids)
	if err != nil {
		return nil, safe(err)
	}
	for _, row := range rows {
		var entry r.Entry
		if json.Unmarshal(row.EntryData, &entry) != nil {
			return nil, r.ErrUnavailable
		}
		out[entry.ID] = r.ParentSummary{Entry: entry, Handle: row.Handle, Closed: row.Closed}
	}
	return out, nil
}

func (t *transaction) OwnComposerContext(owner, kind, parent string, targets, terms []string, now time.Time) (string, []string, error) {
	if terms == nil {
		terms = []string{}
	}
	var draftID string
	var err error
	if kind == "reply" {
		draftID, err = t.q.GetOwnReplyDraft(t.ctx, db.GetOwnReplyDraftParams{
			Owner:     owner,
			Column2:   parent,
			ExpiresAt: ts(now),
		})
	} else {
		draftID, err = t.q.GetOwnRootDraft(t.ctx, db.GetOwnRootDraftParams{
			Owner:     owner,
			Column2:   kind,
			Column3:   targets,
			Column4:   terms,
			ExpiresAt: ts(now),
		})
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", nil, safe(err)
	}

	var entryIDs []string
	if kind == "reply" {
		entryIDs, err = t.q.ListOwnReplyEntries(t.ctx, db.ListOwnReplyEntriesParams{
			Owner:     owner,
			Column2:   parent,
			ExpiresAt: ts(now),
		})
	} else {
		entryIDs, err = t.q.ListOwnRootEntries(t.ctx, db.ListOwnRootEntriesParams{
			Owner:     owner,
			Column2:   kind,
			Column3:   targets,
			Column4:   terms,
			ExpiresAt: ts(now),
		})
	}
	if err != nil {
		return "", nil, safe(err)
	}
	return draftID, entryIDs, nil
}
