package postgres

import r "github.com/StuHelper/stuhelper-reviews"

const teacherNoteColumns = `owner,teacher_id,revision,assessment,references_text,office_hours,updated_at,deleted`

func scanTeacherNote(row interface{ Scan(...any) error }) (r.TeacherNoteRecord, error) {
	var note r.TeacherNoteRecord
	err := row.Scan(&note.Owner, &note.TeacherID, &note.Revision, &note.Assessment, &note.References,
		&note.OfficeHours, &note.UpdatedAt, &note.Deleted)
	note.UpdatedAt = note.UpdatedAt.UTC()
	return note, safe(err)
}

func (t *transaction) TeacherNotes(school string, courses []string, viewer string, after r.TeacherNotePosition, limit int) ([]r.TeacherNoteRecord, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+teacherNoteColumns+` FROM (
 SELECT DISTINCT ON(owner) `+teacherNoteColumns+` FROM reviews.teacher_notes n
 WHERE n.school_id=$1 AND n.course_id=ANY($2)
 ORDER BY owner,revision DESC,updated_at DESC,course_id
 ) notes WHERE NOT deleted
 AND ($4='' OR (owner=$3)<($4=$3)
  OR ((owner=$3)=($4=$3) AND (updated_at<$5 OR (updated_at=$5 AND owner COLLATE "C">$4 COLLATE "C"))))
 ORDER BY (owner=$3) DESC,updated_at DESC,owner COLLATE "C" LIMIT $6`,
		school, courses, viewer, after.Owner, after.UpdatedAt, limit)
	if err != nil {
		return nil, safe(err)
	}
	defer rows.Close()
	out := []r.TeacherNoteRecord{}
	for rows.Next() {
		note, err := scanTeacherNote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, note)
	}
	return out, safe(rows.Err())
}

func (t *transaction) OwnTeacherNote(school string, courses []string, owner string) (r.TeacherNoteRecord, error) {
	return scanTeacherNote(t.tx.QueryRowContext(t.ctx, `SELECT `+teacherNoteColumns+` FROM reviews.teacher_notes
 WHERE school_id=$1 AND course_id=ANY($2) AND owner=$3 ORDER BY revision DESC,updated_at DESC,course_id LIMIT 1`,
		school, courses, owner))
}

func (t *transaction) SaveTeacherNote(school, course string, aliases []string, note r.TeacherNoteRecord) error {
	// The account lock spans all course aliases. Updating the canonical row
	// retires any older rows for the same account left by directory merges.
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM reviews.teacher_notes
 WHERE school_id=$1 AND course_id=ANY($2) AND course_id<>$3 AND owner=$4`, school, aliases, course, note.Owner); err != nil {
		return safe(err)
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO reviews.teacher_notes
 (school_id,course_id,owner,teacher_id,revision,assessment,references_text,office_hours,updated_at,deleted)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
 ON CONFLICT(school_id,course_id,owner) DO UPDATE SET
 teacher_id=excluded.teacher_id,revision=excluded.revision,assessment=excluded.assessment,
 references_text=excluded.references_text,office_hours=excluded.office_hours,updated_at=excluded.updated_at,deleted=excluded.deleted`,
		school, course, note.Owner, note.TeacherID, note.Revision, note.Assessment, note.References, note.OfficeHours, note.UpdatedAt, note.Deleted)
	return safe(err)
}
