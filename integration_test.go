package reviews_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

type catalog struct {
	missing, failed bool
	schools         map[string]string
}

func (c *catalog) Target(_ context.Context, kind, id string) (r.Target, error) {
	if c.failed {
		return r.Target{}, r.ErrUnavailable
	}
	if id == "missing" {
		return r.Target{}, r.ErrNotFound
	}
	school := "school"
	if kind == "teacher" && strings.Contains(id, ":teacher-") {
		school = strings.SplitN(id, ":", 2)[0]
	}
	if c.schools[id] != "" {
		school = c.schools[id]
	}
	return r.Target{ID: id, Kind: kind, SchoolID: school}, nil
}
func (c *catalog) Evidence(_ context.Context, p r.Principal, course, term string) ([]r.Evidence, error) {
	if c.failed {
		return nil, r.ErrUnavailable
	}
	if c.missing || p.Subject == "unregistered" {
		return []r.Evidence{}, nil
	}
	if term == "" {
		term = "autumn"
	}
	teachers, _ := c.CourseTermTeachers(context.Background(), course, term)
	return []r.Evidence{{ID: "enrollment-" + term, TermID: term, TeacherIDs: teachers, SourceID: "approved", Revision: 2, FetchedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}, nil
}

func (c *catalog) CourseTermTeachers(_ context.Context, course, term string) ([]string, error) {
	teachers := []string{"teacher-a", "teacher-b"}
	if school := c.schools[course]; school != "" && school != "school" {
		teachers = []string{school + ":teacher-a", school + ":teacher-b"}
	}
	if term == "spring" {
		teachers = []string{"teacher-a", "teacher-c"}
	}
	return teachers, nil
}

func (c *catalog) CourseOfferingTerms(context.Context, string) ([]r.CourseOfferingTerm, error) {
	if c.failed {
		return nil, r.ErrUnavailable
	}
	return []r.CourseOfferingTerm{
		{ID: "autumn", Name: "Autumn", TermOrderKey: 20263},
		{ID: "spring", Name: "Spring", TermOrderKey: 20261},
	}, nil
}

type access struct{ revoked, failed bool }

func (a *access) Authorize(_ context.Context, p r.Principal, action, school string) (r.Grant, error) {
	g := r.Grant{SchoolID: "school", RuleVersion: "rule-1"}
	if a.failed {
		return g, r.ErrUnavailable
	}
	switch action {
	case "moderate", "configure":
		if p.Subject != "admin" || school != "school" {
			return g, r.ErrForbidden
		}
		return g, nil
	}
	if action == "read_full" && school != "" && school != "school" {
		return g, r.ErrForbidden
	}
	if a.revoked || p.Subject == "" {
		return g, r.ErrForbidden
	}
	if p.Subject == "member" {
		return g, r.ErrForbidden
	}
	return g, nil
}

type moderation struct {
	outcome string
	failed  bool
}

func (m *moderation) Check(context.Context, r.Candidate) (string, error) {
	if m.failed {
		return "", r.ErrUnavailable
	}
	if m.outcome == "" {
		return "published", nil
	}
	return m.outcome, nil
}

type profiles struct{}

func (profiles) Lookup(_ context.Context, subject string) (r.Profile, error) {
	return r.Profile{Name: "Platform nickname", Avatar: "https://example.test/avatar.png"}, nil
}

type fixtureState struct {
	service    *r.Service
	catalog    *catalog
	access     *access
	moderation *moderation
	now        time.Time
}

func fixture(t *testing.T) *fixtureState {
	t.Helper()
	repo, _ := database(t)
	c := &catalog{}
	a := &access{}
	m := &moderation{}
	s, e := r.New(repo, c, a, m, profiles{}, r.DefaultConfig())
	if e != nil {
		t.Fatal(e)
	}
	f := &fixtureState{s, c, a, m, time.Now().UTC()}
	s.Clock = func() time.Time { return f.now }
	s.Disclosures = ordinaryDisclosures{}
	return f
}

var student = r.Principal{Subject: "student"}

func TestPersonalPendingStatesAndBoundedDraftPages(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	f.moderation.outcome = "pending"
	pending := create(t, f, "pending", input("course", "autumn", 3))
	mine, err := f.service.List(ctx, student, r.Filter{Owner: student.Subject, Limit: 20})
	if err != nil || len(mine.Items) != 1 || mine.Items[0].ID != pending.ID || mine.Items[0].State != "pending" || mine.Items[0].CanEdit {
		t.Fatal("pending owner status missing", err)
	}
	public, err := f.service.List(ctx, r.Principal{Subject: "reader"}, r.Filter{Limit: 20})
	if err != nil || len(public.Items) != 0 {
		t.Fatal("pending review exposed")
	}
	f.moderation.outcome = "published"
	published := create(t, f, "public", input("other", "autumn", 5))
	view, err := f.service.Get(ctx, student, published.ID)
	if err != nil || !view.CanEdit {
		t.Fatal("editing capability missing")
	}
	if _, err = f.service.Action(ctx, student, published.ID, "withdraw", r.Action{Action: "withdraw", Revision: 1}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err = f.service.SaveDraft(ctx, student, "", fmt.Sprintf("draft-%d", i), input("course", "autumn", 3), 0); err != nil {
			t.Fatal(err)
		}
	}
	first, err := f.service.Drafts(ctx, student, "", 2)
	if err != nil || len(first) != 2 || first[0].ID >= first[1].ID {
		t.Fatal("draft page is not bounded and ordered")
	}
	second, err := f.service.Drafts(ctx, student, first[1].ID, 2)
	if err != nil || len(second) != 2 || second[0].ID <= first[1].ID {
		t.Fatal("draft pagination lost or duplicated a draft")
	}
}

func TestTeacherCourseStatisticsPaginationPreservesOverallWeights(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	create(t, f, "one", input("a-course", "autumn", 1))
	create(t, f, "two", input("b-course", "autumn", 5))
	first, err := f.service.ReadStatsPage(ctx, student, "teacher", "teacher-a", nil, nil, "", 1)
	if err != nil || len(first.Courses) != 1 || first.Next == "" || first.Next == "a-course" || first.Dimensions[0].Level != 3 {
		t.Fatal("incorrect first statistics page", err)
	}
	if _, err := f.service.ReadStatsPage(ctx, student, "teacher", "teacher-b", nil, nil, first.Next, 1); !errors.Is(err, r.ErrInput) {
		t.Fatalf("statistics cursor accepted for a different target: %v", err)
	}
	second, err := f.service.ReadStatsPage(ctx, student, "teacher", "teacher-a", nil, nil, first.Next, 1)
	if err != nil || len(second.Courses) != 1 || second.Courses[0].CourseID != "b-course" || second.Courses[0].Dimensions[0].Level != 5 || !reflect.DeepEqual(second.Dimensions, first.Dimensions) {
		t.Fatal("pagination changed equal-course aggregate", err)
	}
}

func input(course, term string, score int) r.Input {
	return r.Input{Kind: "course", TargetID: course, TermID: term, Title: "Useful course", Body: "First line of the course experience.\nSecond line is protected content.", Ratings: [5]int{score, score, score, score, score}}
}
func create(t *testing.T, f *fixtureState, key string, in r.Input) r.Result {
	t.Helper()
	return createAs(t, f, student, key, in)
}

func createAs(t *testing.T, f *fixtureState, author r.Principal, key string, in r.Input) r.Result {
	t.Helper()
	v, e := f.service.Create(context.Background(), author, key, in)
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func TestCourseTermEligibilityAndImmutableTeacherAttribution(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	bad := input("course", "autumn", 4)
	bad.TeacherIDs = []string{"teacher-c"}
	if _, e := f.service.Create(ctx, student, "bad", bad); !errors.Is(e, r.ErrForbidden) {
		t.Fatal("other term teacher accepted")
	}
	v := create(t, f, "all", input("course", "autumn", 4))
	for _, teacher := range []string{"teacher-a", "teacher-b"} {
		s, e := f.service.ReadStatsPage(ctx, student, "teacher", teacher, nil, nil, "", 20)
		if e != nil || s.Dimensions[0].Samples != 1 {
			t.Fatal("co-teacher missing", e)
		}
	}
	s, e := f.service.ReadStatsPage(ctx, student, "teacher", "teacher-c", nil, nil, "", 20)
	if e != nil || s.Dimensions[0].Samples != 0 {
		t.Fatal("cross-term attribution")
	}
	withdrawn, e := f.service.Action(ctx, student, v.ID, "withdraw", r.Action{Action: "withdraw", Revision: 1})
	if e != nil {
		t.Fatal(e)
	}
	changed := input("course", "spring", 5)
	if _, e = f.service.Action(ctx, student, v.ID, "switch", r.Action{Action: "republish", Revision: withdrawn.Revision, Input: &changed}); !errors.Is(e, r.ErrInput) {
		t.Fatal("republish changed attribution")
	}
	f.catalog.missing = true
	if _, e = f.service.Create(ctx, student, "missing-enrollment", input("course", "autumn", 4)); e != nil {
		t.Fatal("missing record blocked publication", e)
	}
	mentor := r.Input{Kind: "mentor", TargetID: "teacher-c", Title: "Mentoring", Body: "A freely edited comment without template sections."}
	if _, e = f.service.Create(ctx, student, "mentor", mentor); e != nil {
		t.Fatal("mentor incorrectly requires enrollment", e)
	}
	if _, e = f.service.Create(ctx, r.Principal{Subject: "another-author"}, "optional", input("course", "autumn", 3)); e != nil {
		t.Fatal(e)
	}
	s, e = f.service.ReadStatsPage(ctx, student, "teacher", "teacher-a", nil, nil, "", 20)
	if e != nil || s.Dimensions[0].Samples != 2 {
		t.Fatal("public teachers did not receive both reviews without enrollment", s, e)
	}
}
func TestContentAdmissionAndCurrentAccessCannotLeakIdentity(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	v := create(t, f, "review", input("course", "autumn", 4))
	guest, e := f.service.Get(ctx, r.Principal{}, v.ID)
	if !errors.Is(e, r.ErrUnauthenticated) || guest.Body != "" {
		t.Fatal("guest content leaked", e)
	}
	member, e := f.service.Get(ctx, r.Principal{Subject: "member"}, v.ID)
	if !errors.Is(e, r.ErrForbidden) || member.Body != "" {
		t.Fatal("unverified content leaked", e)
	}
	full, e := f.service.Get(ctx, r.Principal{Subject: "reader"}, v.ID)
	if e != nil || !strings.Contains(full.Body, "Second line") {
		t.Fatal("qualified read failed", e)
	}
	b, _ := json.Marshal(full)
	for _, secret := range []string{"student", "enrollment-", `"evidence"`, "approved", "source_id", "owner"} {
		if strings.Contains(string(b), secret) {
			t.Fatal("private field leaked", secret)
		}
	}
	f.access.revoked = true
	after, e := f.service.Get(ctx, student, v.ID)
	if !errors.Is(e, r.ErrForbidden) || after.Body != "" {
		t.Fatal("revoked facts reused", e)
	}
	own, e := f.service.GetOwn(ctx, student, v.ID)
	if e != nil || own.Body != full.Body {
		t.Fatal("own content no longer manageable", e)
	}
	f.access.failed = true
	if _, e = f.service.Get(ctx, student, v.ID); !errors.Is(e, r.ErrUnavailable) {
		t.Fatal("failed dependency became success", e)
	}
	if _, e = f.service.GetOwn(ctx, student, v.ID); e != nil {
		t.Fatal("own record incorrectly depends on admission", e)
	}
}
func TestConcurrentCreateReplayAndNewReviewsRemainAllowed(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	in := input("course", "autumn", 4)
	var wg sync.WaitGroup
	results := make(chan r.Result, 16)
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() { v, e := f.service.Create(ctx, student, "same", in); results <- v; errs <- e })
	}
	wg.Wait()
	close(results)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	id := ""
	for v := range results {
		if id != "" && id != v.ID {
			t.Fatal("duplicate effects")
		}
		id = v.ID
	}
	in.Body = "Different payload"
	if _, e := f.service.Create(ctx, student, "same", in); !errors.Is(e, r.ErrConflict) {
		t.Fatal("key reuse accepted")
	}
	create(t, f, "new-review", in)
	list, e := f.service.List(ctx, student, r.Filter{Kind: "course", TargetID: "course", Limit: 20})
	if e != nil || len(list.Items) != 2 {
		t.Fatalf("multiple reviews: %+v %v", list, e)
	}
}
func TestTeacherEqualCourseWeightsAndBandBoundaries(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	for i := range 9 {
		createAs(t, f, r.Principal{Subject: fmt.Sprintf("author-%d", i)}, "many", input("course-many", "autumn", 5))
	}
	create(t, f, "one", input("course-one", "spring", 1))
	s, e := f.service.ReadStatsPage(ctx, student, "teacher", "teacher-a", nil, nil, "", 20)
	if e != nil || s.Dimensions[0].Level != 3 || s.Dimensions[0].Samples != 10 || s.Dimensions[0].Courses != 2 {
		t.Fatalf("unequal course weighting: %+v %v", s, e)
	}
	for low := 1; low <= 4; low++ {
		course := fmt.Sprintf("boundary-%d", low)
		create(t, f, course+"a", input(course, "autumn", low))
		createAs(t, f, r.Principal{Subject: "another-author"}, course+"b", input(course, "autumn", low+1))
		v, e := f.service.ReadStatsPage(ctx, student, "course", course, nil, nil, "", 20)
		if e != nil || v.Dimensions[0].Level != low+1 {
			t.Fatal("boundary must round upward", v, e)
		}
	}
	create(t, f, "mentor", r.Input{Kind: "mentor", TargetID: "teacher-a", Title: "Guide", Body: "Mentor text"})
	same, e := f.service.ReadStatsPage(ctx, student, "teacher", "teacher-a", nil, nil, "", 20)
	if e != nil || same.Dimensions[0].Samples != 18 {
		t.Fatal("mentor affected score", same, e)
	}
}
func TestWithdrawalWindowExpiryVotesAndPermanentDeletion(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	v := create(t, f, "root", input("course", "autumn", 4))
	reply, e := f.service.Reply(ctx, r.Principal{Subject: "other"}, v.ID, "reply", r.Input{Kind: "reply", TargetID: "course", Body: "Reply"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.service.Action(ctx, r.Principal{Subject: "qualified-voter"}, v.ID, "vote", r.Action{Action: "vote", Vote: 1}); e != nil {
		t.Fatal(e)
	}
	f.now = f.now.Add(4 * time.Minute)
	withdrawn, e := f.service.Action(ctx, student, v.ID, "withdraw", r.Action{Action: "withdraw", Revision: 1})
	if e != nil || withdrawn.ExpiresAt == nil {
		t.Fatal(e)
	}
	for _, id := range []string{v.ID, reply.ID} {
		if _, e = f.service.Get(ctx, student, id); !errors.Is(e, r.ErrNotFound) {
			t.Fatal("withdrawn discussion visible")
		}
	}
	s, e := f.service.ReadStatsPage(ctx, student, "course", "course", nil, nil, "", 20)
	if e != nil || s.Dimensions[0].Samples != 0 {
		t.Fatal("withdrawn entry counted")
	}
	retry, e := f.service.Action(ctx, student, v.ID, "withdraw", r.Action{Action: "withdraw", Revision: 1})
	if e != nil || !retry.ExpiresAt.Equal(*withdrawn.ExpiresAt) {
		t.Fatal("retry extended expiry")
	}
	f.now = f.now.Add(10 * time.Minute)
	in := input("course", "autumn", 5)
	republished, e := f.service.Action(ctx, student, v.ID, "republish", r.Action{Action: "republish", Revision: withdrawn.Revision, Input: &in})
	if e != nil {
		t.Fatal(e)
	}
	got, e := f.service.Get(ctx, student, v.ID)
	if e != nil || got.Upvotes != 1 {
		t.Fatal("republish lost votes", e)
	}
	if _, e = f.service.Action(ctx, student, v.ID, "again", r.Action{Action: "withdraw", Revision: republished.Revision}); !errors.Is(e, r.ErrWindow) {
		t.Fatal("publish reset window")
	}
	other := create(t, f, "expires", input("course", "spring", 3))
	expired, e := f.service.Action(ctx, student, other.ID, "withdraw-expiry", r.Action{Action: "withdraw", Revision: 1})
	if e != nil {
		t.Fatal(e)
	}
	f.now = *expired.ExpiresAt
	if _, e = f.service.Get(ctx, student, other.ID); !errors.Is(e, r.ErrNotFound) {
		t.Fatal("expired content readable")
	}
	if _, e = f.service.Action(ctx, student, other.ID, "late", r.Action{Action: "republish", Revision: 2, Input: &in}); !errors.Is(e, r.ErrNotFound) {
		t.Fatal("expired draft republished")
	}
	n, e := f.service.Sweep(ctx, 20)
	if e != nil || n != 1 {
		t.Fatal("expiry sweep", n, e)
	}
	n, e = f.service.Sweep(ctx, 20)
	if e != nil || n != 0 {
		t.Fatal("expiry replay", n, e)
	}
	deleted := create(t, f, "delete", input("other-course", "autumn", 4))
	if _, e = f.service.Action(ctx, student, deleted.ID, "delete", r.Action{Action: "delete", Revision: 1}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.service.Get(ctx, student, deleted.ID); !errors.Is(e, r.ErrNotFound) {
		t.Fatal("deleted content readable")
	}
	if e = f.service.Repo.Transaction(ctx, func(tx r.Transaction) error { _, e := tx.Entry(deleted.ID); return e }); !errors.Is(e, r.ErrNotFound) {
		t.Fatal("permanent deletion kept record")
	}
}
func TestDiscussionIdentityVotingDraftConflictsAndModeration(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	v := create(t, f, "root", input("course", "autumn", 4))
	other := r.Principal{Subject: "other"}
	reply, e := f.service.Reply(ctx, other, v.ID, "one", r.Input{Kind: "reply", TargetID: "course", Body: "First", Signed: true})
	if e != nil {
		t.Fatal(e)
	}
	reply2, e := f.service.Reply(ctx, other, v.ID, "two", r.Input{Kind: "reply", TargetID: "course", Body: "Second", Signed: false})
	if e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{reply.ID, reply2.ID} {
		got, e := f.service.Get(ctx, student, id)
		if e != nil || got.Author.Anonymous || got.Author.Profile == nil {
			t.Fatal("discussion identity changed", e)
		}
	}
	admin := r.Principal{Subject: "admin"}
	decision := r.Decision{ID: "switch", ObjectID: v.ID, Revision: 1, Action: "identity", Subject: "other", Signed: false, Reason: "privacy request"}
	if _, e = f.service.Apply(ctx, admin, decision); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{reply.ID, reply2.ID} {
		got, e := f.service.Get(ctx, student, id)
		if e != nil || !got.Author.Anonymous || got.Author.Profile != nil {
			t.Fatal("identity switch missed reply", e)
		}
	}
	for i, vote := range []int{1, -1, 0} {
		if _, e = f.service.Action(ctx, other, v.ID, fmt.Sprintf("vote-%d", i), r.Action{Action: "vote", Vote: vote}); e != nil {
			t.Fatal(e)
		}
		got, e := f.service.Get(ctx, other, v.ID)
		if e != nil || got.MyVote != vote || got.Upvotes+got.Downvotes > 1 {
			t.Fatal("vote state", got, e)
		}
	}
	unfinished := r.Input{Kind: "course", TargetID: "course", Body: "Unfinished notes"}
	draft, e := f.service.SaveDraft(ctx, student, "", "draft", unfinished, 0)
	if e != nil {
		t.Fatal(e)
	}
	stored, e := f.service.Drafts(ctx, student, "", 20)
	if e != nil || len(stored) != 1 || !reflect.DeepEqual(stored[0].Input, unfinished) {
		t.Fatal("unfinished draft lost", stored, e)
	}
	if _, e = f.service.Create(ctx, student, "unfinished-publish", unfinished); !errors.Is(e, r.ErrInput) {
		t.Fatal("unfinished draft bypassed publish validation", e)
	}
	if _, e = f.service.SaveDraft(ctx, student, draft.ID, "edit", input("course", "autumn", 4), draft.Revision); e != nil {
		t.Fatal(e)
	}
	if _, e = f.service.SaveDraft(ctx, student, draft.ID, "conflict", input("course", "autumn", 5), draft.Revision); !errors.Is(e, r.ErrConflict) {
		t.Fatal("draft silently overwritten")
	}
	if _, e = f.service.DeleteDraft(ctx, other, draft.ID, "steal", 2); !errors.Is(e, r.ErrNotFound) {
		t.Fatal("other user's draft deleted")
	}
	decision = r.Decision{ID: "hide", ObjectID: v.ID, Revision: 2, Action: "hide", Reason: "reviewing report"}
	if _, e = f.service.Apply(ctx, other, decision); !errors.Is(e, r.ErrForbidden) {
		t.Fatal("unauthorized moderation")
	}
	if _, e = f.service.Apply(ctx, admin, decision); e != nil {
		t.Fatal(e)
	}
	if _, e = f.service.Get(ctx, student, reply.ID); !errors.Is(e, r.ErrNotFound) {
		t.Fatal("hidden root reply visible")
	}
	if _, e = f.service.Apply(ctx, admin, r.Decision{ID: "stale", ObjectID: v.ID, Revision: 1, Action: "restore", Reason: "stale"}); !errors.Is(e, r.ErrConflict) {
		t.Fatal("stale decision applied")
	}
}
func TestStrictHTTPInputsAndUnavailableModerationRollback(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	f.moderation.failed = true
	if _, e := f.service.Create(ctx, student, "fail", input("course", "autumn", 3)); !errors.Is(e, r.ErrUnavailable) {
		t.Fatal(e)
	}
	list, e := f.service.List(ctx, student, r.Filter{Kind: "course", Limit: 20})
	if e != nil || len(list.Items) != 0 {
		t.Fatal("failed moderation published content")
	}
	h := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) { return student, nil }}.Routes()
	for _, body := range []string{`{"kind":"course","target_id":"course","term_id":"autumn","title":"T","body":"B","ratings":[1]}`, `{"kind":"course","target_id":"course","term_id":"autumn","title":"T","body":"B","ratings":[1,2,3,4,5],"owner":"admin"}`} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/reviews", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "test")
		h.ServeHTTP(w, req)
		if w.Code != 400 {
			t.Fatalf("malformed input accepted: %d", w.Code)
		}
	}
}

func TestHTTPWriteOriginAndJSON(t *testing.T) {
	f := fixture(t)
	h := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) { return student, nil }}.Routes()
	payload, err := json.Marshal(input("course", "autumn", 4))
	if err != nil {
		t.Fatal(err)
	}
	success := 0
	for i, tc := range []struct {
		origin, site, media string
		status              int
	}{
		{"http://example.test", "same-origin", "application/json", 403},
		{"", "cross-site", "application/json", 403},
		{"https://example.test", "same-origin", "text/plain", 400},
		{"", "", "", 400},
		{"https://example.test", "same-origin", "application/json; charset=utf-8", 200},
		{"", "", "application/json", 200},
	} {
		req := httptest.NewRequest("POST", "https://example.test/api/v1/reviews", strings.NewReader(string(payload)))
		req.Header.Set("Idempotency-Key", fmt.Sprint(i))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.site != "" {
			req.Header.Set("Sec-Fetch-Site", tc.site)
		}
		req.Header.Set("Content-Type", tc.media)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("case %d status %d, want %d", i, rec.Code, tc.status)
		}
		if tc.status == 200 {
			success++
		}
		page, err := f.service.List(context.Background(), student, r.Filter{Owner: student.Subject, Limit: 20})
		if err != nil || len(page.Items) != success {
			t.Errorf("case %d rows=%d want %d err=%v", i, len(page.Items), success, err)
		}
	}
}

func TestTrustedBrowserOriginBehindProxy(t *testing.T) {
	f := fixture(t)
	h := httpapi.Handler{Service: f.service, PublicOrigin: "https://example.test", Authenticate: func(*http.Request) (r.Principal, error) { return student, nil }}.Routes()
	raw, err := json.Marshal(input("course", "autumn", 4))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://internal.test/api/v1/reviews", strings.NewReader(string(raw)))
	req.Header.Set("Origin", "https://example.test")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "proxy")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
}

type schoolDataReviewCatalog struct {
	*catalog
	outcome error
	matched bool
}

func (s schoolDataReviewCatalog) Evidence(ctx context.Context, p r.Principal, course, term string) ([]r.Evidence, error) {
	if s.outcome != nil {
		return nil, s.outcome
	}
	if !s.matched {
		return []r.Evidence{}, nil
	}
	return s.catalog.Evidence(ctx, p, course, term)
}
func TestReviewEnrollmentStatusUsesOnlyCompleteReadsAndPreservesSnapshot(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name, status string
		matched      bool
		err          error
	}{
		{"active_match", "enrolled", true, nil}, {"active_empty", "not_enrolled", false, nil}, {"unauthorized", "unknown", false, r.ErrForbidden}, {"source_outage", "unknown", false, r.ErrUnavailable},
	} {
		f.service.Catalog = schoolDataReviewCatalog{f.catalog, tc.err, tc.matched}
		out, err := f.service.Create(ctx, student, tc.name, input("course", "autumn", 4))
		if err != nil {
			t.Fatal(tc.name, err)
		}
		f.service.Catalog = schoolDataReviewCatalog{f.catalog, r.ErrForbidden, false}
		view, err := f.service.GetWithOptions(ctx, student, out.ID, r.ViewOptions{IncludeTeacherIDs: true})
		teachers := []string{"teacher-a", "teacher-b"}
		if err != nil || view.EnrollmentStatus != tc.status || !slices.Equal(view.AttributedTeacherIDs, teachers) {
			t.Fatal(tc.name, view.EnrollmentStatus, view.AttributedTeacherIDs, err)
		}
	}
}
