package reviews

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/StuHelper/stuhelper-platform/transport"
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
	scope := hash([]any{"statistics", school, kind, object.ID, from, until})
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

type conditionalRevisionReader interface {
	CommunityListRevision(ctx context.Context, school, kind string, targets []string, includeReplies bool) (string, error)
	EntryRevision(ctx context.Context, school, id string) (string, bool, error)
}

// CommunityListRevision returns a lightweight revision token for GET /api/v1/reviews
// conditional ETag short-circuiting. Returns ok=false when the query needs full validation
// or the repository does not support lightweight revision probing.
func (s *Service) CommunityListRevision(ctx context.Context, school string, f Filter) (string, bool, error) {
	port, ok := s.Repo.(conditionalRevisionReader)
	if !ok {
		return "", false, nil
	}
	if f.Limit < 1 || f.Limit > 100 || f.After != "" || f.TeacherID != "" || f.TermID != "" || f.RatingGroup != "" || (f.Sort != "" && f.Sort != "newest" && f.Sort != "oldest" && f.Sort != "upvotes" && f.Sort != "id" && f.Sort != "recommended") {
		return "", false, nil
	}
	if f.Kind != "" && f.Kind != "course" && f.Kind != "mentor" && f.Kind != "reply" {
		return "", false, nil
	}
	var targets []string
	if f.TargetID != "" {
		if f.Kind != "course" && f.Kind != "mentor" {
			return "", false, nil
		}
		kind := f.Kind
		if kind == "mentor" {
			kind = "teacher"
		}
		target, err := s.catalogTarget(ctx, kind, f.TargetID)
		if err != nil || target.SchoolID != school {
			return "", false, nil
		}
		ids, err := s.equivalentIDs(ctx, kind, target.ID)
		if err != nil {
			return "", false, nil
		}
		targets = ids
	} else if f.RootID != "" {
		if f.Kind != "" && f.Kind != "reply" {
			return "", false, nil
		}
		targets = []string{f.RootID}
	}
	rev, err := port.CommunityListRevision(ctx, school, f.Kind, targets, f.IncludeReplyPreview)
	if err != nil {
		return "", false, err
	}
	pres, err := s.Presentation(ctx, school)
	if err != nil {
		return "", false, err
	}
	rev += ":" + hash(pres)
	return rev, true, nil
}

// EntryRevision returns a lightweight revision token for GET /api/v1/reviews/{id}
// when the entry is currently published in the caller's school.
func (s *Service) EntryRevision(ctx context.Context, p Principal, school, id string) (string, bool, error) {
	port, ok := s.Repo.(conditionalRevisionReader)
	if !ok {
		return "", false, nil
	}
	return port.EntryRevision(ctx, school, id)
}

// AuthorizeCommunityRead verifies live school read access before conditional
// ETag or L3 cache lookup. CourseReading is a publication-only FAQ gate and
// must never block community reads.
func (s *Service) AuthorizeCommunityRead(ctx context.Context, p Principal, _ string) (string, error) {
	return s.contentScope(ctx, p, "")
}

// ReadStatsPageEncoded serves GET /api/v1/reviews/statistics via live school
// and target authorization followed by L3 read-through EncodedPayload caching.
func (s *Service) ReadStatsPageEncoded(ctx context.Context, p Principal, kind, target string, from, until *time.Time, after string, limit int) (transport.EncodedPayload, error) {
	school, e := s.contentScope(ctx, p, "")
	if e != nil {
		return transport.EncodedPayload{}, e
	}
	object, e := s.catalogTarget(ctx, kind, target)
	if e != nil {
		return transport.EncodedPayload{}, e
	}
	if object.SchoolID != school {
		return transport.EncodedPayload{}, ErrForbidden
	}
	targets, e := s.equivalentIDs(ctx, kind, object.ID)
	if e != nil {
		return transport.EncodedPayload{}, e
	}
	rev := ""
	q := SummaryQuery{Kind: kind, SchoolID: school, Targets: targets, ExpandedTargets: targets, From: from, Until: until, Now: s.now()}
	if err := s.Repo.Transaction(ctx, func(t Transaction) error {
		if sr, ok := t.(SummaryStampTransaction); ok {
			stamp, err := sr.SummaryStamp(q)
			if err != nil {
				return err
			}
			rev = fmt.Sprintf("st:%d:%d:%d", stamp.Count, stamp.RevisionSum, stamp.Digest)
		}
		return nil
	}); err != nil {
		return transport.EncodedPayload{}, err
	}
	if rev == "" {
		if port, ok := s.Repo.(conditionalRevisionReader); ok {
			r, err := port.CommunityListRevision(ctx, school, "", nil, false)
			if err != nil {
				return transport.EncodedPayload{}, err
			}
			rev = r
		}
	}
	key := "stats:" + rev + ":" + hash([]any{school, kind, object.ID, from, until, after, limit})
	return s.LoadReadPayload(ctx, key, func(loadCtx context.Context) (any, error) {
		return s.ReadStatsPage(loadCtx, p, kind, target, from, until, after, limit)
	})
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
