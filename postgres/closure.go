package postgres

import (
	"github.com/StuHelper/stuhelper-platform/account"
	"slices"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (t *transaction) ClosedOwners(owners []string) (map[string]bool, error) {
	rows, e := t.q.ListClosedOwners(t.ctx, owners)
	if e != nil {
		return nil, safe(e)
	}
	out := make(map[string]bool, len(rows))
	for _, owner := range rows {
		out[owner] = true
	}
	return out, nil
}

func (t *transaction) CloseOwner(owner, id string, now time.Time) error {
	t.metricsChanged = true
	if e := t.Lock("closure-owner:" + owner); e != nil {
		return e
	}
	if e := t.q.InsertClosedOwner(t.ctx, db.InsertClosedOwnerParams{Owner: owner, ClosureID: id}); e != nil {
		return safe(e)
	}
	saved, e := t.q.GetClosedOwnerClosureID(t.ctx, owner)
	if e != nil {
		return safe(e)
	}
	if saved != id {
		return r.ErrConflict
	}
	// Each retained vote gets an independent random identity, with no account mapping.
	if e = t.q.AnonymizeOwnerVotes(t.ctx, owner); e != nil {
		return safe(e)
	}
	if e = t.q.DeleteOwnerReplays(t.ctx, owner); e != nil {
		return safe(e)
	}
	if e = t.q.DeleteOwnerDrafts(t.ctx, owner); e != nil {
		return safe(e)
	}
	if e = t.q.DeleteOwnerTeacherNotes(t.ctx, owner); e != nil {
		return safe(e)
	}
	start := time.Now()
	withdrawnRows, e := t.q.ListOwnerWithdrawnEntries(t.ctx, owner)
	withdrawn, e := decodeMany[r.Entry](t, "list", start, withdrawnRows, e)
	if e != nil {
		return e
	}
	for _, entry := range withdrawn {
		if e = t.DeleteEntry(entry); e != nil {
			return e
		}
	}
	start = time.Now()
	replyRows, e := t.q.ListOwnerTeacherReplies(t.ctx, owner)
	teacherReplies, e := decodeMany[r.Entry](t, "list", start, replyRows, e)
	if e != nil {
		return e
	}
	for i := range teacherReplies {
		entry := &teacherReplies[i]
		entry.State = "hidden"
		entry.UpdatedAt = now
		entry.ChangeOrigin = "closure"
		entry.ChangeReason = ""
		entry.ReviewRequested = false
		entry.Revision++
	}
	// Author writes share this account lock. Refresh the affected discussion
	// counts with the same persistence path used by moderation.
	if e = t.SaveEntryBatch(teacherReplies); e != nil {
		return e
	}
	if e = t.q.ClearOwnerIdentitySigned(t.ctx, owner); e != nil {
		return safe(e)
	}
	if e = t.q.ClearOwnerEntryDisclosures(t.ctx, db.ClearOwnerEntryDisclosuresParams{Owner: owner, ClosedNickname: account.ClosedNickname(id)}); e != nil {
		return safe(e)
	}
	return nil
}

func (t *transaction) closedEntry(e *r.Entry) error {
	if err := t.Lock("closure-owner:" + e.Owner); err != nil {
		return err
	}
	closed, err := t.ClosedOwners([]string{e.Owner})
	if err != nil {
		return err
	}
	if closed[e.Owner] {
		exists, err := t.q.EntryExists(t.ctx, e.ID)
		if err != nil {
			return safe(err)
		}
		if !exists || e.ChangeOrigin == "author" {
			return r.NewErrorDetail(r.ErrForbidden, "account_closed", "", nil)
		}
		e.Input.Signed = false
		e.Input.Disclosures = nil
	}
	// Closure erases these selections. A later moderation action cannot
	// restore a teacher reply whose required disclosures were removed.
	if e.TeacherReply && e.State == "published" &&
		(!slices.Contains(e.Input.Disclosures, "real_name") || !slices.Contains(e.Input.Disclosures, "teacher")) {
		return r.NewErrorDetail(r.ErrConflict, "teacher_disclosure_required", "disclosures", nil)
	}
	return nil
}
