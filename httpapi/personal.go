package httpapi

import (
	"errors"
	"net/http"

	reviews "github.com/StuHelper/stuhelper-reviews"
)

func (h Handler) compose(w http.ResponseWriter, r *http.Request) {
	p, ok := h.principal(w, r, true)
	if !ok {
		return
	}
	q := r.URL.Query()
	details, e := flagRequested(r, "include_own_context")
	if e != nil {
		respond(w, nil, e)
		return
	}
	ctx := r.Context()
	parent := q.Get("parent_id")
	if parent != "" {
		ctx, e = h.Service.CommunityReadAdmission(ctx, p)
		if e == nil {
			parent, e = h.Service.ResolvePublicID(ctx, parent)
		}
		if e != nil {
			respond(w, nil, e)
			return
		}
	}
	v, e := h.Service.Composer(ctx, p, q.Get("kind"), q.Get("target_id"), q.Get("term_id"), parent)
	if !details {
		v.OwnDraftID = ""
		v.OwnEntryIDs = nil
	} else if e == nil {
		e = h.publicComposerIDs(r.Context(), &v)
	}
	respond(w, v, e)
}
func (h Handler) ownEntry(w http.ResponseWriter, r *http.Request) {
	p, ok := h.principal(w, r, true)
	if !ok {
		return
	}
	appends, e := flagRequested(r, "include_appends")
	if e != nil {
		respond(w, nil, e)
		return
	}
	parentSummary, e := flagRequested(r, "include_parent_summary")
	if e != nil {
		respond(w, nil, e)
		return
	}
	teachers, e := flagRequested(r, "include_teacher_ids")
	if e != nil {
		respond(w, nil, e)
		return
	}
	includeDetails, e := flagRequested(r, "include_moderation_details")
	if e != nil {
		respond(w, nil, e)
		return
	}
	id, e := h.Service.ResolvePublicID(r.Context(), r.PathValue("id"))
	if e != nil {
		respond(w, nil, e)
		return
	}
	v, e := h.Service.GetWithOptions(r.Context(), p, id, reviews.ViewOptions{Own: true, IncludeAppends: appends, IncludeParentSummary: parentSummary, IncludeTeacherIDs: teachers})
	if !includeDetails {
		v.ModerationReasonCode = ""
	}
	h.respondEntryView(w, r, v, e)
}
func (h Handler) getDraft(w http.ResponseWriter, r *http.Request) {
	p, ok := h.principal(w, r, true)
	if !ok {
		return
	}
	requestID := r.PathValue("id")
	id, e := h.Service.ResolvePublicID(r.Context(), requestID)
	var v reviews.DraftView
	if e == nil {
		v, e = h.Service.GetDraft(r.Context(), p, id)
	}
	if errors.Is(e, reviews.ErrNotFound) {
		v, e = h.Service.GetOrdinaryDraft(r.Context(), p, requestID)
	}
	if e == nil {
		drafts := []reviews.DraftView{v}
		e = h.publicDraftViews(r.Context(), drafts)
		v = drafts[0]
	}
	respond(w, v, e)
}
func (h Handler) publishDraft(w http.ResponseWriter, r *http.Request) {
	p, ok := h.principal(w, r, true)
	if !ok {
		return
	}
	var in reviews.PublishDraft
	if e := decode(w, r, &in); e != nil {
		respond(w, nil, e)
		return
	}
	if e := h.resolveDraftInput(r.Context(), &in.Input); e != nil {
		respond(w, nil, e)
		return
	}
	v, e := h.Service.PublishDraft(r.Context(), p, r.PathValue("id"), r.Header.Get("Idempotency-Key"), in)
	h.respondEntryResult(w, r, v, e)
}
