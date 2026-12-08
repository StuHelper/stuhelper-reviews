package httpapi

import (
	"net/http"

	reviews "github.com/StuHelper/stuhelper-reviews"
)

const teacherNotesPath = "/api/v1/reviews/courses/{course_id}/teacher-notes"

func (h Handler) listTeacherNotes(w http.ResponseWriter, req *http.Request) {
	p, ok := h.communityReader(w, req)
	if !ok {
		return
	}
	q := req.URL.Query()
	n := 100
	if q.Has("limit") {
		var err error
		n, err = limit(req)
		if err != nil {
			respond(w, nil, err)
			return
		}
	}
	var school string
	out, err := h.Service.ListTeacherNotes(reviews.WithResolvedSchool(req.Context(), &school), p, req.PathValue("course_id"), q.Get("after"), n)
	respondConditional(w, req, "reviews/teacher-notes:"+p.Subject+":"+school+":"+req.PathValue("course_id")+":"+req.URL.RawQuery, out, out, err)
}

func (h Handler) saveTeacherNote(w http.ResponseWriter, req *http.Request) {
	p, ok := h.principal(w, req, true)
	if !ok {
		return
	}
	var in struct {
		Revision    *int64  `json:"revision"`
		Assessment  *string `json:"assessment"`
		References  *string `json:"references"`
		OfficeHours *string `json:"office_hours"`
	}
	if err := decode(w, req, &in); err != nil {
		respond(w, nil, err)
		return
	}
	if in.Revision == nil || in.Assessment == nil || in.References == nil || in.OfficeHours == nil {
		respond(w, nil, reviews.ErrInput)
		return
	}
	out, err := h.Service.PutTeacherNote(req.Context(), p, req.PathValue("course_id"), req.Header.Get("Idempotency-Key"),
		reviews.TeacherNoteInput{Revision: *in.Revision, TeacherNoteText: reviews.TeacherNoteText{
			Assessment: *in.Assessment, References: *in.References, OfficeHours: *in.OfficeHours,
		}})
	respond(w, out, err)
}

func (h Handler) deleteTeacherNote(w http.ResponseWriter, req *http.Request) {
	p, ok := h.principal(w, req, true)
	if !ok {
		return
	}
	var in struct {
		Revision int64 `json:"revision"`
	}
	if err := decode(w, req, &in); err != nil {
		respond(w, nil, err)
		return
	}
	if err := h.Service.DeleteTeacherNote(req.Context(), p, req.PathValue("course_id"), req.Header.Get("Idempotency-Key"), in.Revision); err != nil {
		respond(w, nil, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
