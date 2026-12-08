package reviews

import (
	"context"
	"errors"
	"time"
)

// CommunityReadAdmission keeps the current school grant available to the
// activity and object reads performed on the same request.
func (s *Service) CommunityReadAdmission(ctx context.Context, p Principal) (context.Context, error) {
	school, err := s.contentScope(ctx, p, "")
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, readingAdmissionKey{}, readingAdmission{s, p, school}), nil
}

type readingAdmissionKey struct{}
type readingAdmission struct {
	service *Service
	p       Principal
	school  string
}

type resolvedSchoolContextKey struct{}

// WithResolvedSchool attaches an output slot that receives the school ID
// resolved by live Access authorization during a read operation.
func WithResolvedSchool(ctx context.Context, out *string) context.Context {
	if out == nil {
		return ctx
	}
	return context.WithValue(ctx, resolvedSchoolContextKey{}, out)
}

func recordResolvedSchool(ctx context.Context, school string) {
	if slot, ok := ctx.Value(resolvedSchoolContextKey{}).(*string); ok && slot != nil {
		*slot = school
	}
}

func (s *Service) contentScope(ctx context.Context, p Principal, school string) (string, error) {
	if p.Subject == "" {
		return "", ErrUnauthenticated
	}
	if school != "" && !validID(school) {
		return "", ErrInput
	}
	if grant, ok := ctx.Value(readingAdmissionKey{}).(readingAdmission); ok && grant.service == s && grant.p == p {
		if school != "" && school != grant.school {
			return "", ErrForbidden
		}
		recordResolvedSchool(ctx, grant.school)
		return grant.school, nil
	}
	grant, e := s.authorize(ctx, p, "read_full", school)
	if e != nil {
		if errors.Is(e, ErrForbidden) {
			return "", eligibilityError(grant, "admission_required")
		}
		return "", e
	}
	if !validID(grant.SchoolID) {
		return "", ErrUnavailable
	}
	if school != "" && school != grant.SchoolID {
		return "", ErrForbidden
	}
	recordResolvedSchool(ctx, grant.SchoolID)
	return grant.SchoolID, nil
}
func (s *Service) ReadStatsPage(ctx context.Context, p Principal, kind, target string, from, until *time.Time, after string, limit int) (Statistics, error) {
	school, e := s.contentScope(ctx, p, "")
	if e != nil {
		return Statistics{}, e
	}
	object, e := s.catalogTarget(ctx, kind, target)
	if e != nil {
		return Statistics{}, e
	}
	if object.SchoolID != school {
		return Statistics{}, ErrForbidden
	}
	scope := hash([]any{"statistics", p.Subject, school, kind, object.ID, from, until})
	aead, e := s.communityCursorCipher(ctx)
	if e != nil {
		return Statistics{}, e
	}
	defer aead.close()
	cursor, e := openCommunityCursor(aead, scope, after)
	if e != nil {
		return Statistics{}, e
	}
	out, e := s.statsPage(ctx, kind, object.ID, from, until, cursor.After, limit, school)
	if e != nil {
		return Statistics{}, e
	}
	out.Next, e = sealCommunityCursor(aead, scope, out.Next, cursor.Pages+1)
	return out, e
}
func (s *Service) ReadPresentation(ctx context.Context, p Principal, school string) (PresentationView, error) {
	if !validID(school) {
		return PresentationView{}, ErrInput
	}
	scope, e := s.contentScope(ctx, p, school)
	if e != nil {
		return PresentationView{}, e
	}
	return s.Presentation(ctx, scope)
}
