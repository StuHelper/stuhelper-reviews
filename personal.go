package reviews

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

func (s *Service) SaveDraft(ctx context.Context, p Principal, id, key string, in Input, revision int64) (Result, error) {
	var out Result
	if p.Subject == "" {
		return out, ErrForbidden
	}
	if !ValidIdempotencyKey(key) {
		return out, inputFieldErr("invalid_idempotency_key", "idempotency_key")
	}
	if in.Kind == "reply" && !validID(in.ParentID) {
		return out, inputFieldErr("invalid_parent_id", "parent_id")
	}
	if err := validate(in, true); err != nil {
		return out, err
	}
	if revision < 0 {
		return out, inputFieldErr("invalid_revision", "revision")
	}
	in = in.sortedTeachers()
	if id == "" {
		id = hash([]string{p.Subject, "draft", key})
	} else if !validID(id) {
		return out, inputFieldErr("invalid_id", "id")
	}
	rk := hash([]string{p.Subject, "save_draft", id, key})
	h := hash(struct {
		Input    Input
		Revision int64
	}{in, revision})
	if in.Kind == "course" && in.TermID != "" {
		var replayed bool
		err := s.Repo.Transaction(ctx, func(t Transaction) error {
			var err error
			out, replayed, err = replay(t, rk, h, s.now())
			return err
		})
		if err != nil || replayed {
			return out, err
		}
		if len(in.TeacherIDs) == 0 {
			// Saving text can retain an unverified reference, but a known earlier
			// term is rejected even when the author selects no teachers.
			if _, err := s.catalogTargetFor(ctx, "prepare_term", "term", in.TermID); err != nil && !errors.Is(err, ErrNotFound) {
				return out, err
			}
		} else {
			school, err := s.contentScope(ctx, p, "")
			if err != nil {
				return out, err
			}
			target, err := s.catalogTarget(ctx, "course", in.TargetID)
			if err != nil {
				return out, err
			}
			if target.SchoolID != school {
				return out, ErrForbidden
			}
			if _, _, err := s.courseAttribution(ctx, target, in); err != nil {
				return out, err
			}
		}
	}
	var draftRootID string
	if in.Kind == "reply" {
		if len(in.Disclosures) > 0 {
			if err := s.requirePublicDisclosure(ctx, in.ParentID); err != nil {
				return out, err
			}
		}
		var base, root Entry
		var foundParent bool
		err := s.Repo.Transaction(ctx, func(t Transaction) error {
			b, err := s.accessible(t, in.ParentID)
			if errors.Is(err, ErrNotFound) {
				if len(in.Disclosures) > 0 {
					return err
				}
				return nil
			}
			if err != nil {
				return err
			}
			r, err := s.accessible(t, b.RootID)
			if errors.Is(err, ErrNotFound) {
				if len(in.Disclosures) > 0 {
					return err
				}
				return nil
			}
			if err != nil {
				return err
			}
			draftRootID = b.RootID
			base = b
			root = r
			foundParent = true
			return nil
		})
		if err != nil {
			return out, err
		}
		if foundParent && !s.sameTarget(ctx, root.Input.Kind, base.Input.TargetID, in.TargetID) {
			return out, ErrInput
		}
		if len(in.Disclosures) > 0 && foundParent {
			course, term := "", ""
			if root.Input.Kind == "course" {
				course = root.Input.TargetID
				term = root.Input.TermID
			}
			if _, err := s.validateDisclosures(ctx, p, root.SchoolID, course, term, in); err != nil {
				return out, err
			}
		}
	} else if len(in.Disclosures) > 0 {
		kind := "course"
		course := in.TargetID
		if in.Kind == "mentor" {
			kind = "teacher"
			course = ""
		}
		target, err := s.catalogTarget(ctx, kind, in.TargetID)
		if err != nil {
			return out, err
		}
		if _, err = s.validateDisclosures(ctx, p, target.SchoolID, course, in.TermID, in); err != nil {
			return out, err
		}
	}
	verified, referenceState := s.verifyDraftReferences(ctx, p, in)
	if err := ctx.Err(); err != nil {
		return out, err
	}
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		if e := t.Lock("draft-owner:" + p.Subject); e != nil {
			return e
		}
		if e := t.Lock("draft:" + id); e != nil {
			return e
		}
		r, ok, e := replay(t, rk, h, s.now())
		if e != nil {
			return e
		}
		if ok {
			out = r
			return nil
		}
		old, e := t.Draft(id)
		if e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
		isNew := errors.Is(e, ErrNotFound)
		if !isNew && old.Owner != p.Subject {
			return ErrNotFound
		}
		if old.Revision != revision {
			return revisionConflictErr(old.Revision)
		}
		if isNew {
			// A mixed draft listing must distinguish a draft key from a
			// withdrawn entry's public ID. Existing draft keys remain valid.
			if ValidPublicID(id) {
				return inputFieldErr("invalid_id", "id")
			}
			if port, ok := t.(PersonalContextTransaction); ok {
				count, err := port.DraftCount(p.Subject)
				if err != nil {
					return err
				}
				maxDrafts, err := s.maxDraftsFor(ctx)
				if err != nil {
					return err
				}
				if count >= maxDrafts {
					return ErrConflict
				}
			}
		}
		if draftRootID == "" && !isNew && old.Input.ParentID == in.ParentID {
			draftRootID = old.RootID
		}
		v := Draft{RootID: draftRootID, ID: id, Revision: old.Revision + 1, Owner: p.Subject, Input: in, UpdatedAt: s.now()}
		v.ReferenceIDs, v.ReferenceState = mergeDraftReferences(old.ReferenceIDs, verified, in, referenceState)
		if e = t.SaveDraft(v); e != nil {
			return e
		}
		out = Result{ID: id, State: "draft", Revision: v.Revision}
		return t.SaveReplay(rk, Replay{Owner: p.Subject, Digest: h, Result: out, Until: s.now().Add(24 * time.Hour), ObjectID: id})
	})
	return out, err
}

func (s *Service) GetDraft(ctx context.Context, p Principal, id string) (DraftView, error) {
	return s.getDraft(ctx, p, id, true)
}

// GetOrdinaryDraft reads an unpublished draft without interpreting id as a
// withdrawn evaluation or reply.
func (s *Service) GetOrdinaryDraft(ctx context.Context, p Principal, id string) (DraftView, error) {
	return s.getDraft(ctx, p, id, false)
}

func (s *Service) getDraft(ctx context.Context, p Principal, id string, includeWithdrawal bool) (DraftView, error) {
	var out DraftView
	if p.Subject == "" {
		return out, ErrForbidden
	}
	if !validID(id) {
		return out, ErrInput
	}
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		draft, err := t.Draft(id)
		if err == nil {
			if draft.Owner != p.Subject {
				return ErrNotFound
			}
			out = draftView(draft)
			return nil
		}
		if !includeWithdrawal || !errors.Is(err, ErrNotFound) {
			return err
		}
		entry, err := t.Entry(id)
		if err != nil {
			return err
		}
		if entry.Owner != p.Subject || entry.State != "withdrawn" || entry.ExpiresAt == nil || !s.now().Before(*entry.ExpiresAt) {
			return ErrNotFound
		}
		identity, err := t.Identity(entry.RootID, p.Subject)
		if err != nil {
			return err
		}
		entry.Input.Signed = identity.Signed
		out = DraftView{ID: entry.ID, Revision: entry.Revision, Input: entry.Input, ReferenceIDs: draftReferenceIDs(entry.Input), ReferenceState: "verified", ExpiresAt: entry.ExpiresAt, Withdrawn: true, RootID: entry.RootID, ParentID: entry.ParentID}
		return nil
	})
	return out, err
}
func (s *Service) DeleteDraft(ctx context.Context, p Principal, id, key string, revision int64) (Result, error) {
	var out Result
	if p.Subject == "" {
		return out, ErrForbidden
	}
	if !validID(id) {
		return out, inputFieldErr("invalid_id", "id")
	}
	if !ValidIdempotencyKey(key) {
		return out, inputFieldErr("invalid_idempotency_key", "idempotency_key")
	}
	rk := hash([]string{p.Subject, "delete_draft", id, key})
	h := hash(revision)
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		if e := t.Lock("draft:" + id); e != nil {
			return e
		}
		if e := t.Lock("closure-owner:" + p.Subject); e != nil {
			return e
		}
		closed, e := t.ClosedOwners([]string{p.Subject})
		if e != nil {
			return e
		}
		if closed[p.Subject] {
			return ErrForbidden
		}
		r, ok, e := replay(t, rk, h, s.now())
		if e != nil {
			return e
		}
		if ok {
			out = r
			return nil
		}
		draft, e := t.Draft(id)
		if e != nil {
			return e
		}
		if draft.Owner != p.Subject {
			return ErrNotFound
		}
		if draft.Revision != revision {
			return revisionConflictErr(draft.Revision)
		}
		if e = t.DeleteDraft(id); e != nil {
			return e
		}
		out = Result{ID: id, State: "deleted", Revision: revision + 1}
		return t.SaveReplay(rk, Replay{Owner: p.Subject, Digest: h, Result: out, Until: s.now().Add(24 * time.Hour), ObjectID: id})
	})
	return out, err
}
func (s *Service) Drafts(ctx context.Context, p Principal, after string, limit int) ([]DraftView, error) {
	if p.Subject == "" {
		return nil, ErrForbidden
	}
	if limit < 1 || limit > 100 || after != "" && !validID(after) {
		return nil, ErrInput
	}
	now := s.now()
	out := []DraftView{}
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		ordinary, e := t.Drafts(p.Subject, after, limit)
		if e != nil {
			return e
		}
		withdrawn, e := t.Withdrawals(p.Subject, after, limit, now)
		if e != nil {
			return e
		}
		for _, v := range ordinary {
			out = append(out, draftView(v))
		}
		for _, v := range withdrawn {
			if v.ExpiresAt != nil && now.Before(*v.ExpiresAt) {
				out = append(out, DraftView{ID: v.ID, Revision: v.Revision, Input: v.Input, ReferenceIDs: draftReferenceIDs(v.Input), ReferenceState: "verified", ExpiresAt: v.ExpiresAt, Withdrawn: true, RootID: v.RootID, ParentID: v.ParentID})
			}
		}
		return nil
	})
	slices.SortFunc(out, func(a, b DraftView) int { return strings.Compare(a.ID, b.ID) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, err
}
func (s *Service) MyVotes(ctx context.Context, p Principal, after string, limit int) ([]OwnVote, error) {
	if p.Subject == "" {
		return nil, ErrUnauthenticated
	}
	if limit < 1 || limit > 100 || after != "" && !validID(after) {
		return nil, ErrInput
	}
	out := []OwnVote{}
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		rows, e := t.Voted(p.Subject, after, limit, s.now())
		if e != nil {
			return e
		}
		for _, entry := range rows {
			value, e := t.Vote(entry.ID, p.Subject)
			if errors.Is(e, ErrNotFound) {
				continue
			}
			if e != nil {
				return e
			}
			if value != 1 && value != -1 {
				return ErrUnavailable
			}
			out = append(out, OwnVote{ID: entry.ID, RootID: entry.RootID, SchoolID: entry.SchoolID, Kind: entry.Input.Kind, TargetID: entry.Input.TargetID, TermID: entry.Input.TermID, MyVote: value})
		}
		return nil
	})
	return out, err
}

// Sweep is bounded and idempotent; read paths independently enforce expiry.
func (s *Service) Sweep(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 100 {
		return 0, ErrInput
	}
	var entries []Entry
	if err := s.Repo.Transaction(ctx, func(t Transaction) error {
		var e error
		entries, e = t.Expired(s.now(), limit)
		return e
	}); err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		deleted := false
		err := s.Repo.Transaction(ctx, func(t Transaction) error {
			if e := t.Lock(entry.RootID); e != nil {
				return e
			}
			current, e := t.Entry(entry.ID)
			if errors.Is(e, ErrNotFound) {
				return nil
			}
			if e != nil {
				return e
			}
			now := s.now()
			if (current.State != "withdrawn" && current.State != "pending") || current.ExpiresAt == nil || now.Before(*current.ExpiresAt) {
				return nil
			}
			if e = t.DeleteEntry(current); e != nil {
				return e
			}
			if e = t.Event(Event{ID: hash([]string{"expire", current.ID}), Type: "reviews.expired.v1", Subject: "entry/" + current.ID, SchoolID: current.SchoolID, Revision: current.Revision + 1, At: now}); e != nil {
				return e
			}
			deleted = true
			return nil
		})
		if err != nil {
			return count, err
		}
		if deleted {
			count++
		}
	}
	return count, nil
}
