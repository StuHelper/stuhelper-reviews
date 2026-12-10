package reviews

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/StuHelper/stuhelper-platform/transport"
)

type TeacherNoteText struct {
	Assessment  string `json:"assessment"`
	References  string `json:"references"`
	OfficeHours string `json:"office_hours"`
}

type TeacherNoteInput struct {
	TeacherNoteText
	Revision int64 `json:"revision"`
}

type TeacherNote struct {
	TeacherNoteInput
	TeacherID   string    `json:"teacher_id"`
	TeacherName string    `json:"teacher_name"`
	UpdatedAt   time.Time `json:"updated_at"`
	Mine        bool      `json:"mine"`
}

type TeacherNotePage struct {
	Items   []TeacherNote `json:"items"`
	CanEdit bool          `json:"can_edit"`
	Next    string        `json:"next"`
}

type TeacherNoteRecord struct {
	TeacherNoteInput
	TeacherID, Owner string
	UpdatedAt        time.Time
	Deleted          bool
}

type TeacherNotePosition struct {
	Owner     string
	UpdatedAt time.Time
}

type TeacherNoteTransaction interface {
	TeacherNotes(school string, courses []string, viewer string, after TeacherNotePosition, limit int) ([]TeacherNoteRecord, error)
	OwnTeacherNote(school string, courses []string, owner string) (TeacherNoteRecord, error)
	SaveTeacherNote(school, course string, aliases []string, note TeacherNoteRecord) error
}

func (s *Service) teacherNoteCourse(ctx context.Context, p Principal, course string) (Target, []string, error) {
	if !validID(course) {
		return Target{}, nil, ErrInput
	}
	school, err := s.contentScope(ctx, p, "")
	if err != nil {
		return Target{}, nil, err
	}
	target, err := s.catalogTarget(ctx, "course", course)
	if err != nil {
		return Target{}, nil, err
	}
	if target.Inactive || target.Kind != "course" {
		return Target{}, nil, ErrNotFound
	}
	if target.SchoolID != school {
		return Target{}, nil, ErrForbidden
	}
	courses, err := s.equivalentIDs(ctx, "course", target.ID)
	return target, courses, err
}

func (s *Service) teacherNoteIdentity(ctx context.Context, p Principal, target Target) (string, []string, error) {
	facts, err := s.disclosureContext(ctx, p, target.SchoolID, target.ID, "", false)
	if err != nil || !facts.teacher || !facts.permits([]string{"real_name", "teacher"}) {
		return "", nil, err
	}
	for _, option := range facts.options {
		if option.Key == "real_name" {
			return option.Value, facts.teachers, nil
		}
	}
	return "", nil, nil
}

func (s *Service) teachesNoteCourse(ctx context.Context, teachers []string, course string) (bool, error) {
	if len(teachers) == 0 {
		return false, nil
	}
	catalog, ok := s.Catalog.(TeachingCatalog)
	if !ok {
		return false, ErrUnavailable
	}
	return s.catalogHasTaught(ctx, catalog, teachers, course)
}

func (s *Service) ListTeacherNotes(ctx context.Context, p Principal, course, after string, limit int) (TeacherNotePage, error) {
	out := TeacherNotePage{Items: []TeacherNote{}}
	if limit < 1 || limit > 100 {
		return out, ErrInput
	}
	target, aliases, err := s.teacherNoteCourse(ctx, p, course)
	if err != nil {
		return out, err
	}
	scope := hash([]string{"teacher-notes", p.Subject, target.SchoolID, target.ID})
	aead, err := s.communityCursorCipher(ctx)
	if err != nil {
		return out, err
	}
	defer aead.close()
	cursor, err := openCommunityCursor(aead, scope, after)
	if err != nil {
		return out, err
	}
	var position TeacherNotePosition
	if cursor.After != "" && (json.Unmarshal([]byte(cursor.After), &position) != nil || position.Owner == "" || position.UpdatedAt.IsZero()) {
		return out, ErrInput
	}
	var notes []TeacherNoteRecord
	err = s.Repo.Transaction(ctx, func(t Transaction) error {
		port, ok := t.(TeacherNoteTransaction)
		if !ok {
			return ErrUnavailable
		}
		var err error
		notes, err = port.TeacherNotes(target.SchoolID, aliases, p.Subject, position, limit+1)
		return err
	})
	if err != nil {
		return out, err
	}
	if len(notes) > limit {
		notes = notes[:limit]
		last := notes[limit-1]
		raw, err := json.Marshal(TeacherNotePosition{Owner: last.Owner, UpdatedAt: last.UpdatedAt})
		if err != nil {
			return out, ErrUnavailable
		}
		out.Next, err = sealCommunityCursor(aead, scope, string(raw), cursor.Pages+1)
		if err != nil {
			return out, err
		}
	}
	reader := s.withReadCache()
	_, actingTeachers, err := reader.teacherNoteIdentity(ctx, p, target)
	if err != nil {
		return out, err
	}
	if len(actingTeachers) > 0 {
		if _, err = s.authorize(ctx, p, "reply_teacher", target.SchoolID); err == nil {
			out.CanEdit, err = s.teachesNoteCourse(ctx, actingTeachers, target.ID)
		}
		if err != nil && !errors.Is(err, ErrForbidden) {
			return out, err
		}
	}
	for _, note := range notes {
		name, ids, err := reader.teacherNoteIdentity(ctx, Principal{Subject: note.Owner}, target)
		if err != nil {
			return out, err
		}
		if !slices.Contains(ids, note.TeacherID) {
			continue
		}
		taught, err := reader.teachesNoteCourse(ctx, []string{note.TeacherID}, target.ID)
		if err != nil {
			return out, err
		}
		if taught {
			out.Items = append(out.Items, note.view(name, note.Owner == p.Subject))
		}
	}
	return out, nil
}

// ListTeacherNotesEncoded serves GET /api/v1/reviews/courses/{course_id}/teacher-notes
// via live course authorization followed by L3 read-through EncodedPayload caching.
func (s *Service) ListTeacherNotesEncoded(ctx context.Context, p Principal, course, after string, limit int) (transport.EncodedPayload, error) {
	if limit < 1 || limit > 100 {
		return transport.EncodedPayload{}, ErrInput
	}
	target, _, err := s.teacherNoteCourse(ctx, p, course)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	key := "tn:" + hash([]any{p.Subject, target.SchoolID, target.ID, after, limit})
	return s.LoadReadPayload(ctx, key, func(loadCtx context.Context) (any, error) {
		return s.ListTeacherNotes(loadCtx, p, course, after, limit)
	})
}

func (s *Service) PutTeacherNote(ctx context.Context, p Principal, course, key string, in TeacherNoteInput) (TeacherNote, error) {
	in.Assessment = strings.TrimSpace(in.Assessment)
	in.References = strings.TrimSpace(in.References)
	in.OfficeHours = strings.TrimSpace(in.OfficeHours)
	if in.Revision < 0 || in.TeacherNoteText == (TeacherNoteText{}) ||
		!textOK(in.Assessment, 2000) || !textOK(in.References, 2000) || !textOK(in.OfficeHours, 2000) {
		return TeacherNote{}, ErrInput
	}
	return s.writeTeacherNote(ctx, p, course, key, in, false)
}

func (s *Service) DeleteTeacherNote(ctx context.Context, p Principal, course, key string, revision int64) error {
	if revision < 1 {
		return ErrInput
	}
	_, err := s.writeTeacherNote(ctx, p, course, key, TeacherNoteInput{Revision: revision}, true)
	return err
}

func (s *Service) writeTeacherNote(ctx context.Context, p Principal, course, key string, in TeacherNoteInput, remove bool) (TeacherNote, error) {
	if !ValidIdempotencyKey(key) {
		return TeacherNote{}, inputFieldErr("invalid_idempotency_key", "idempotency_key")
	}
	target, aliases, err := s.teacherNoteCourse(ctx, p, course)
	if err != nil {
		return TeacherNote{}, err
	}
	if _, err = s.authorize(ctx, p, "reply_teacher", target.SchoolID); err != nil {
		return TeacherNote{}, err
	}
	name, ids, err := s.teacherNoteIdentity(ctx, p, target)
	if err != nil {
		return TeacherNote{}, err
	}
	taught, err := s.teachesNoteCourse(ctx, ids, target.ID)
	if err != nil {
		return TeacherNote{}, err
	}
	if !taught {
		return TeacherNote{}, ErrForbidden
	}
	// Catalog validates a set of verified IDs. Narrow to a single ID that
	// actually taught this course before displaying its teacher badge.
	id, err := s.selectTeacherNoteID(ctx, ids, target.ID)
	if err != nil {
		return TeacherNote{}, err
	}
	receiptKey := hash([]string{p.Subject, "teacher_note", target.ID, key})
	digest := hash(struct {
		Input  TeacherNoteInput
		Remove bool
	}{in, remove})
	var saved TeacherNoteRecord
	err = s.Repo.Transaction(ctx, func(t Transaction) error {
		if err := lockOpenOwner(t, p.Subject); err != nil {
			return err
		}
		now := s.now().UTC().Truncate(time.Microsecond)
		prior, err := t.Replay(receiptKey)
		if err == nil && now.Before(prior.Until) {
			if prior.Digest != digest {
				return idempotencyConflictErr()
			}
			if prior.TeacherNote == nil {
				return ErrUnavailable
			}
			saved = *prior.TeacherNote
			return nil
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		port, ok := t.(TeacherNoteTransaction)
		if !ok {
			return ErrUnavailable
		}
		current, err := port.OwnTeacherNote(target.SchoolID, aliases, p.Subject)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		expected := current.Revision
		if current.Deleted {
			expected = 0
		}
		if in.Revision != expected {
			return revisionConflictErr(expected)
		}
		saved = TeacherNoteRecord{TeacherNoteInput: in, Owner: p.Subject, TeacherID: id, UpdatedAt: now, Deleted: remove}
		saved.Revision = current.Revision + 1
		if err = port.SaveTeacherNote(target.SchoolID, target.ID, aliases, saved); err != nil {
			return err
		}
		return t.SaveReplay(receiptKey, Replay{
			Owner: p.Subject, Digest: digest, ObjectID: target.ID, TeacherNote: &saved, Until: now.Add(24 * time.Hour),
		})
	})
	if err != nil {
		return TeacherNote{}, err
	}
	s.invalidateSummaryCache()
	// A receipt cannot surface a teacher ID removed from the current identity.
	if !remove && !slices.Contains(ids, saved.TeacherID) {
		return TeacherNote{}, ErrForbidden
	}
	return saved.view(name, true), nil
}

func (s *Service) selectTeacherNoteID(ctx context.Context, ids []string, course string) (string, error) {
	ids = slices.Sorted(slices.Values(ids))
	for len(ids) > 1 {
		middle := len(ids) / 2
		taught, err := s.teachesNoteCourse(ctx, ids[:middle], course)
		if err != nil {
			return "", err
		}
		if taught {
			ids = ids[:middle]
		} else {
			ids = ids[middle:]
		}
	}
	return ids[0], nil
}

func (n TeacherNoteRecord) view(name string, mine bool) TeacherNote {
	return TeacherNote{TeacherNoteInput: n.TeacherNoteInput, TeacherID: n.TeacherID, TeacherName: name, UpdatedAt: n.UpdatedAt, Mine: mine}
}
