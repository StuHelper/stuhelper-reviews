package reviews

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

var moderationReasonCodes = []string{
	"pending_review",
	"spam",
	"personal_attack",
	"privacy_leak",
	"wrong_teacher",
	"academic_integrity",
	"low_quality",
	"policy_violation",
	"other",
}

func validModerationReasonCode(code string) bool {
	return slices.Contains(moderationReasonCodes, code)
}

// Apply executes a moderation decision after authorization for this object/school.
// A decision ID and content revision fence every retry and stale delivery.
func (s *Service) Apply(ctx context.Context, p Principal, d Decision) (out Result, err error) {
	defer func() {
		if err == nil {
			s.invalidateSummaryCache()
		}
	}()
	if p.Subject == "" {
		return out, ErrForbidden
	}
	if !validID(d.ID) || !validID(d.ObjectID) || d.Revision < 1 || !textOK(d.Reason, 2000) || strings.TrimSpace(d.Reason) == "" || !slices.Contains([]string{"approve_append", "reject_append", "publish", "hide", "restore", "delete", "edit", "identity", "feature", "unfeature", "reassign"}, d.Action) {
		return out, ErrInput
	}
	isAppend := d.Action == "approve_append" || d.Action == "reject_append"
	if isAppend != (d.AppendID != "") || (isAppend && !validID(d.AppendID)) {
		return out, ErrInput
	}
	if d.ReasonCode != "" && !validModerationReasonCode(d.ReasonCode) {
		return out, ErrInput
	}
	if (d.Action == "reassign") != (d.TeacherIDs != nil) {
		return out, inputFieldErr("invalid_teacher_ids", "teacher_ids")
	}
	if err := validateTeacherSelection(d.TeacherIDs); err != nil {
		return out, err
	}
	d.TeacherIDs = slices.Clone(d.TeacherIDs)
	slices.Sort(d.TeacherIDs)
	var attribution AttributionPreview
	var preEntry Entry
	if err := s.Repo.Transaction(ctx, func(t Transaction) error {
		var e error
		preEntry, e = t.Entry(d.ObjectID)
		return e
	}); err != nil {
		return out, err
	}
	if _, err := s.authorize(ctx, p, "moderate", preEntry.SchoolID); err != nil {
		return out, err
	}
	rk := hash([]string{"moderation", d.ID})
	h := hash(d)
	if d.Action == "reassign" {
		var replayed bool
		err = s.Repo.Transaction(ctx, func(t Transaction) error {
			var err error
			out, replayed, err = replay(t, rk, h, s.now())
			return err
		})
		if err != nil || replayed {
			return out, err
		}
		attribution, err = s.attribution(ctx, p, d.ObjectID, d.TeacherIDs)
		if err != nil {
			return out, err
		}
		if d.EvidenceRevision != attribution.EvidenceRevision {
			return out, ErrConflict
		}
	}
	err = s.Repo.Transaction(ctx, func(t Transaction) error {
		entry, e := t.Entry(d.ObjectID)
		if e != nil {
			return e
		}
		if entry.SchoolID != preEntry.SchoolID {
			return ErrConflict
		}
		if e = t.Lock(entry.RootID); e != nil {
			return e
		}
		entry, e = t.Entry(d.ObjectID)
		if e != nil {
			return e
		}
		if entry.SchoolID != preEntry.SchoolID {
			return ErrConflict
		}
		cached, ok, e := replay(t, rk, h, s.now())
		if e != nil {
			return e
		}
		if ok {
			out = cached
			return nil
		}
		if entry.Revision != d.Revision {
			return revisionConflictErr(entry.Revision)
		}
		if entry.ExpiresAt != nil && !s.now().Before(*entry.ExpiresAt) {
			return ErrNotFound
		}
		switch d.Action {
		case "approve_append", "reject_append":
			idx := slices.IndexFunc(entry.Appends, func(a Append) bool { return a.ID == d.AppendID })
			if idx < 0 {
				return ErrNotFound
			}
			item := &entry.Appends[idx]
			if entry.State != "published" || (!item.ReviewRequested && ((item.State == "published" && d.Action == "approve_append") || (item.State == "rejected" && d.Action == "reject_append"))) {
				return ErrConflict
			}
			item.ReviewRequested = false
			if d.Action == "approve_append" {
				item.State = "published"
			} else {
				item.State = "rejected"
			}
		case "feature", "unfeature":
			if entry.State != "published" {
				return ErrConflict
			}
			entry.Featured = d.Action == "feature"
		case "reassign":
			if entry.Input.Kind != "course" || entry.State == "withdrawn" {
				return ErrConflict
			}
			if attribution.Revision != entry.Revision {
				return ErrConflict
			}
			entry.Input.TeacherIDs = d.TeacherIDs
			entry.TeacherIDs = attribution.TeacherIDs
			if d.ReasonCode != "" {
				entry.ModerationReasonCode = d.ReasonCode
			}

		case "publish":
			if entry.State != "pending" && !(entry.State == "published" && entry.ReviewRequested) {
				return ErrConflict
			}
			entry.State = "published"
			entry.ExpiresAt = nil
			entry.ReviewRequested = false
			entry.ModerationReasonCode = ""
			if entry.FirstPublishedAt == nil {
				now := s.now()
				entry.FirstPublishedAt = &now
			}
		case "hide":
			if entry.State != "published" {
				return ErrConflict
			}
			entry.State = "hidden"
			entry.ReviewRequested = false
			if d.ReasonCode != "" {
				entry.ModerationReasonCode = d.ReasonCode
			} else {
				entry.ModerationReasonCode = "policy_violation"
			}
			entry.ExpiresAt = nil
		case "restore":
			if entry.State != "hidden" && entry.State != "deleted" {
				return ErrConflict
			}
			entry.State = "published"
			entry.ExpiresAt = nil
			entry.ReviewRequested = false
			entry.ModerationReasonCode = ""
			if entry.FirstPublishedAt == nil {
				now := s.now()
				entry.FirstPublishedAt = &now
			}
		case "delete":
			if entry.State == "withdrawn" {
				return ErrConflict
			}
			entry.State = "deleted"
			entry.ReviewRequested = false
			if d.ReasonCode != "" {
				entry.ModerationReasonCode = d.ReasonCode
			} else {
				entry.ModerationReasonCode = "policy_violation"
			}
			entry.ExpiresAt = nil
		case "edit":
			if d.Body == nil || !textOK(*d.Body, 16000) || strings.TrimSpace(*d.Body) == "" {
				return ErrInput
			}
			if entry.State == "withdrawn" {
				return ErrConflict
			}
			entry.Input.Body = *d.Body
			entry.ReviewRequested = false
			if d.ReasonCode != "" {
				entry.ModerationReasonCode = d.ReasonCode
			}
		case "identity":
			if (d.Subject == "" && d.AuthorHandle == "") || (d.Subject != "" && d.AuthorHandle != "") {
				return ErrInput
			}
			var identity Identity
			var e error
			if d.AuthorHandle != "" {
				identity, e = t.IdentityByHandle(entry.RootID, d.AuthorHandle)
			} else {
				identity, e = t.Identity(entry.RootID, d.Subject)
			}
			if errors.Is(e, ErrNotFound) {
				return ErrNotFound
			}
			if e != nil {
				return e
			}
			identity.Signed = d.Signed
			if e = t.SaveIdentity(identity); e != nil {
				return e
			}
		}
		entry.ChangeOrigin = "moderator"
		entry.ChangeReason = d.Reason
		entry.Revision++
		entry.UpdatedAt = s.now()
		if e = t.SaveEntry(entry); e != nil {
			return e
		}
		out = result(entry)
		return s.record(t, rk, h, "moderated", p, entry, out)
	})
	return out, err
}

func (s *Service) BatchApprove(ctx context.Context, p Principal, key string, req AdminBatchApproveRequest) (AdminBatchApproveResponse, error) {
	return s.batchApprove(ctx, p, key, req, false)
}

// BatchApprovePublic accepts public evaluation and reply IDs for Admin HTTP.
func (s *Service) BatchApprovePublic(ctx context.Context, p Principal, key string, req AdminBatchApproveRequest) (AdminBatchApproveResponse, error) {
	out, err := s.batchApprove(ctx, p, key, req, true)
	if err != nil {
		return out, err
	}
	if len(out.Items) != len(req.Items) {
		return AdminBatchApproveResponse{}, ErrUnavailable
	}
	out.Items = slices.Clone(out.Items)
	for i := range out.Items {
		out.Items[i].ObjectID = req.Items[i].ObjectID
	}
	return out, nil
}

func (s *Service) batchApprove(ctx context.Context, p Principal, key string, req AdminBatchApproveRequest, public bool) (AdminBatchApproveResponse, error) {
	out := AdminBatchApproveResponse{Items: []AdminBatchItemResult{}}
	if p.Subject == "" {
		return out, ErrForbidden
	}
	if !ValidIdempotencyKey(key) || !validID(req.SchoolID) || len(req.Items) < 1 || len(req.Items) > 20 {
		return out, ErrInput
	}
	validObjectID := validID
	if public {
		validObjectID = ValidPublicID
	}
	seen := make(map[string]bool, len(req.Items))
	for _, item := range req.Items {
		if !validObjectID(item.ObjectID) || item.Revision < 1 || seen[item.ObjectID] {
			return out, ErrInput
		}
		seen[item.ObjectID] = true
	}
	_, err := s.authorize(ctx, p, "moderate", req.SchoolID)
	if err != nil {
		return out, err
	}
	rk := hash([]string{p.Subject, "batch_approve", req.SchoolID, key})
	h := hash(req)
	if public {
		// Hash the submitted identifiers so an unassigned code stays not_found
		// on replay even if a later write happens to allocate it.
		h = hash([]any{"public_entry_ids", req})
	}
	err = s.Repo.Transaction(ctx, func(t Transaction) error {
		if e := t.Lock(rk); e != nil {
			return e
		}
		now := s.now()
		oldReplay, e := t.Replay(rk)
		if e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
		hasReplay := e == nil && now.Before(oldReplay.Until)
		if hasReplay && oldReplay.Digest == h {
			if oldReplay.Batch == nil {
				return ErrConflict
			}
			out = *oldReplay.Batch
			return nil
		}
		items := req.Items
		if public {
			publicIDs := make([]string, len(items))
			for i, item := range items {
				publicIDs[i] = item.ObjectID
			}
			keys, err := t.EntryKeysByPublicIDs(publicIDs)
			if err != nil {
				return err
			}
			items = slices.Clone(items)
			for i, id := range publicIDs {
				items[i].ObjectID = keys[id]
			}
		}
		if hasReplay {
			// Receipts from before cutover use the internal item IDs.
			legacy := req
			legacy.Items = items
			if !public || oldReplay.Digest != hash(legacy) || oldReplay.Batch == nil {
				return ErrConflict
			}
			out = *oldReplay.Batch
			return nil
		}
		roots := make([]string, 0, len(items))
		for _, item := range items {
			if item.ObjectID == "" {
				continue
			}
			entry, err := t.Entry(item.ObjectID)
			if err == nil {
				roots = append(roots, entry.RootID)
			} else if !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		slices.Sort(roots)
		roots = slices.Compact(roots)
		for _, rootID := range roots {
			if err := t.Lock(rootID); err != nil {
				return err
			}
		}
		approved := make([]Entry, 0, len(items))
		results := make([]AdminBatchItemResult, 0, len(items))
		for _, item := range items {
			if item.ObjectID == "" {
				results = append(results, AdminBatchItemResult{Status: "not_found"})
				continue
			}
			entry, err := t.Entry(item.ObjectID)
			if errors.Is(err, ErrNotFound) {
				results = append(results, AdminBatchItemResult{ObjectID: item.ObjectID, Status: "not_found"})
				continue
			}
			if err != nil {
				return err
			}
			if entry.SchoolID != req.SchoolID {
				results = append(results, AdminBatchItemResult{ObjectID: item.ObjectID, Status: "forbidden"})
				continue
			}
			now := s.now()
			if entry.State == "withdrawn" || (entry.ExpiresAt != nil && !now.Before(*entry.ExpiresAt)) {
				results = append(results, AdminBatchItemResult{ObjectID: item.ObjectID, Status: "not_found"})
				continue
			}
			if entry.RootID != entry.ID {
				root, err := t.Entry(entry.RootID)
				if errors.Is(err, ErrNotFound) {
					results = append(results, AdminBatchItemResult{ObjectID: item.ObjectID, Status: "not_found"})
					continue
				}
				if err != nil {
					return err
				}
				if root.State == "withdrawn" || (root.ExpiresAt != nil && !now.Before(*root.ExpiresAt)) {
					results = append(results, AdminBatchItemResult{ObjectID: item.ObjectID, Status: "not_found"})
					continue
				}
			}
			if entry.Revision != item.Revision || (entry.State != "pending" && !(entry.State == "published" && entry.ReviewRequested)) {
				results = append(results, AdminBatchItemResult{ObjectID: item.ObjectID, Status: "conflict", State: entry.State, Revision: entry.Revision})
				continue
			}
			entry.State = "published"
			entry.ExpiresAt = nil
			entry.ReviewRequested = false
			entry.ModerationReasonCode = ""
			if entry.FirstPublishedAt == nil {
				publishedAt := now
				entry.FirstPublishedAt = &publishedAt
			}
			entry.ChangeOrigin = "moderator"
			entry.ChangeReason = "batch_approve"
			entry.Revision++
			entry.UpdatedAt = now
			approved = append(approved, entry)
			eventID := hash([]string{rk, entry.ID})
			if err := t.Event(Event{ID: eventID, Type: "reviews.moderated.v1", Reason: entry.ChangeReason, Subject: "entry/" + entry.ID, SchoolID: entry.SchoolID, Actor: p.Subject, Revision: entry.Revision, At: now}); err != nil {
				return err
			}
			results = append(results, AdminBatchItemResult{ObjectID: item.ObjectID, Status: "approved", State: entry.State, Revision: entry.Revision})
		}
		if len(approved) > 0 {
			writer, ok := t.(interface{ SaveEntryBatch([]Entry) error })
			if !ok {
				return ErrUnavailable
			}
			if err := writer.SaveEntryBatch(approved); err != nil {
				return err
			}
		}
		out = AdminBatchApproveResponse{Items: results}
		return t.SaveReplay(rk, Replay{Owner: p.Subject, Digest: h, Batch: &out, Until: s.now().Add(24 * time.Hour), ObjectID: req.SchoolID})
	})
	if err == nil {
		s.invalidateSummaryCache()
	}
	return out, err
}
