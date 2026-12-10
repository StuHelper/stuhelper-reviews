package postgres

import (
	"encoding/json"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (t *transaction) ReplyDisclosureCandidates(roots []string, viewer string, now time.Time) ([]r.Entry, error) {
	start := time.Now()
	rows, err := t.q.ListReplyDisclosureCandidates(t.ctx, db.ListReplyDisclosureCandidatesParams{
		Column1:   roots,
		Owner:     viewer,
		ExpiresAt: ts(now),
	})
	entries, err := decodeMany[r.Entry](t, "list", start, rows, err)
	if len(entries) > 1000 {
		return nil, r.ErrUnavailable
	}
	return entries, err
}

func (t *transaction) ReplyPreviews(roots []string, viewer string, now time.Time, allowed []r.DiscussionAuthor) (r.ReplyBatch, error) {
	out := r.ReplyBatch{Counts: map[string]int{}, Entries: []r.Entry{}}
	if err := t.q.SetTxRepeatableReadOnly(t.ctx); err != nil {
		return out, safe(err)
	}
	raw, err := json.Marshal(allowed)
	if err != nil {
		return out, r.ErrInput
	}
	counts, err := t.q.CountReplyPreviews(t.ctx, db.CountReplyPreviewsParams{
		Column1:   roots,
		Column2:   viewer,
		ExpiresAt: ts(now),
		Column4:   raw,
	})
	if err != nil {
		return out, safe(err)
	}
	for _, row := range counts {
		out.Counts[row.RootID] = int(row.Count)
	}
	entryRows, err := t.q.ListReplyPreviewEntries(t.ctx, db.ListReplyPreviewEntriesParams{
		Column1:   roots,
		Subject:   viewer,
		ExpiresAt: ts(now),
		Column4:   raw,
		Column5:   int64(r.ReplyPreviewLimit),
	})
	if err != nil {
		return out, safe(err)
	}
	out.Entries = make([]r.Entry, 0, len(entryRows))
	for _, row := range entryRows {
		var entry r.Entry
		projection := &r.Projection{
			Upvotes:   int(row.Upvotes),
			Downvotes: int(row.Downvotes),
			MyVote:    int(row.MyVote),
		}
		if json.Unmarshal(row.EntryData, &entry) != nil || json.Unmarshal(row.IdentityData, &projection.Identity) != nil {
			return out, r.ErrUnavailable
		}
		entry.Projection = projection
		out.Entries = append(out.Entries, entry)
	}
	return out, nil
}
