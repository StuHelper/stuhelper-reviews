package postgres

import (
	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (t *transaction) TeacherNotes(school string, courses []string, viewer string, after r.TeacherNotePosition, limit int) ([]r.TeacherNoteRecord, error) {
	rows, err := t.q.ListTeacherNotes(t.ctx, db.ListTeacherNotesParams{
		SchoolID:  school,
		Column2:   courses,
		Column3:   viewer,
		Column4:   after.Owner,
		UpdatedAt: ts(after.UpdatedAt),
		Limit:     int32(limit),
	})
	if err != nil {
		return nil, safe(err)
	}
	out := make([]r.TeacherNoteRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, r.TeacherNoteRecord{
			Owner:       row.Owner,
			TeacherID:   row.TeacherID,
			Revision:    row.Revision,
			Assessment:  row.Assessment,
			References:  row.ReferencesText,
			OfficeHours: row.OfficeHours,
			UpdatedAt:   row.UpdatedAt.Time.UTC(),
			Deleted:     row.Deleted,
		})
	}
	return out, nil
}

func (t *transaction) OwnTeacherNote(school string, courses []string, owner string) (r.TeacherNoteRecord, error) {
	row, err := t.q.GetOwnTeacherNote(t.ctx, db.GetOwnTeacherNoteParams{
		SchoolID: school,
		Column2:  courses,
		Owner:    owner,
	})
	if err != nil {
		return r.TeacherNoteRecord{}, safe(err)
	}
	return r.TeacherNoteRecord{
		Owner:       row.Owner,
		TeacherID:   row.TeacherID,
		Revision:    row.Revision,
		Assessment:  row.Assessment,
		References:  row.ReferencesText,
		OfficeHours: row.OfficeHours,
		UpdatedAt:   row.UpdatedAt.Time.UTC(),
		Deleted:     row.Deleted,
	}, nil
}

func (t *transaction) SaveTeacherNote(school, course string, aliases []string, note r.TeacherNoteRecord) error {
	// The account lock spans all course aliases. Updating the canonical row
	// retires any older rows for the same account left by directory merges.
	if err := t.q.DeleteAliasTeacherNotes(t.ctx, db.DeleteAliasTeacherNotesParams{
		SchoolID: school,
		Column2:  aliases,
		CourseID: course,
		Owner:    note.Owner,
	}); err != nil {
		return safe(err)
	}
	return safe(t.q.UpsertTeacherNote(t.ctx, db.UpsertTeacherNoteParams{
		SchoolID:       school,
		CourseID:       course,
		Owner:          note.Owner,
		TeacherID:      note.TeacherID,
		Revision:       note.Revision,
		Assessment:     note.Assessment,
		ReferencesText: note.References,
		OfficeHours:    note.OfficeHours,
		UpdatedAt:      ts(note.UpdatedAt),
		Deleted:        note.Deleted,
	}))
}
