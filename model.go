// Package reviews owns course reviews, mentor comments and discussion interactions.
package reviews

import (
	"context"
	"errors"
	"math"
	"time"
)

var (
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrInput           = errors.New("invalid_input")
	ErrNotFound        = errors.New("not_found")
	ErrForbidden       = errors.New("forbidden")
	ErrConflict        = errors.New("conflict")
	ErrUnavailable     = errors.New("unavailable")
	ErrWindow          = errors.New("edit_window_closed")
)

type Principal struct{ Subject string }
type Target struct {
	enrollmentStatus   string
	ID, SchoolID, Kind string
	Inactive           bool
}
type Evidence struct {
	ID         string    `json:"id"`
	TermID     string    `json:"term_id"`
	TeacherIDs []string  `json:"teacher_ids"`
	SourceID   string    `json:"source_id"`
	Revision   int64     `json:"revision"`
	FetchedAt  time.Time `json:"fetched_at"`
}

// Catalog returns only evidence for the authenticated subject and requested course/term.
type Catalog interface {
	Target(context.Context, string, string) (Target, error)
	Evidence(context.Context, Principal, string, string) ([]Evidence, error)
}

// Access evaluates the current action configuration and facts on every request.
type Grant struct {
	SchoolID     string
	RuleVersion  string
	Requirements []Requirement
}
type Requirement struct {
	Key   string `json:"key"`
	State string `json:"state"`
}
type CourseOfferingTerm struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	TermOrderKey int    `json:"term_order_key"`
}
type ComposerTerm struct {
	CourseOfferingTerm
	Enrolled bool `json:"enrolled"`
}
type ComposerTeacher struct {
	ID       string `json:"id"`
	Enrolled bool   `json:"enrolled"`
}
type Composer struct {
	OwnDraftID   string             `json:"own_draft_id,omitempty"`
	OwnEntryIDs  []string           `json:"own_entry_ids,omitempty"`
	Disclosures  []DisclosureOption `json:"disclosures,omitempty"`
	TeacherReply bool               `json:"teacher_reply,omitempty"`
	Allowed      bool               `json:"allowed"`
	State        string             `json:"state"`
	Requirements []Requirement      `json:"requirements"`
	Terms        []ComposerTerm     `json:"terms"`
	Teachers     []ComposerTeacher  `json:"teachers"`
	Identity     string             `json:"identity"`
	RuleVersion  string             `json:"rule_version"`
}
type PublishDraft struct {
	Revision int64 `json:"revision"`
	Input    Input `json:"input"`
}
type Access interface {
	Authorize(context.Context, Principal, string, string) (Grant, error)
}
type Candidate struct {
	ID, Kind, SchoolID, Subject, Title, Body string
	Revision                                 int64
}
type Moderation interface {
	Check(context.Context, Candidate) (string, error)
}
type Profile struct {
	Name   string `json:"name"`
	Avatar string `json:"avatar,omitempty"`
}
type Profiles interface {
	Lookup(context.Context, string) (Profile, error)
}

type Input struct {
	AssessmentMethod AssessmentMethod `json:"assessment_method,omitempty"`
	Disclosures      []string         `json:"disclosures,omitempty"`
	Kind             string           `json:"kind"`
	TargetID         string           `json:"target_id"`
	ParentID         string           `json:"parent_id,omitempty"`
	TermID           string           `json:"term_id,omitempty"`
	TeacherIDs       []string         `json:"teacher_ids,omitempty"`
	Grade            *Grade           `json:"grade,omitempty"`
	Title            string           `json:"title"`
	Body             string           `json:"body"`
	Ratings          [5]int           `json:"ratings"`
	Signed           bool             `json:"signed"`
}

// Entry is a private persistence model. Public responses always use View.
type Append struct {
	ReviewRequested bool      `json:"review_requested,omitempty"`
	ID              string    `json:"id"`
	Body            string    `json:"body"`
	State           string    `json:"state"`
	CreatedAt       time.Time `json:"created_at"`
}
type Entry struct {
	ClosedNickname       string      `json:"closed_nickname,omitempty"`
	EnrollmentStatus     string      `json:"enrollment_status,omitempty"`
	Appends              []Append    `json:"appends,omitempty"`
	ActivityTargetID     string      `json:"activity_target_id"`
	ChangeReason         string      `json:"change_reason,omitempty"`
	ChangeOrigin         string      `json:"change_origin,omitempty"`
	ModerationReasonCode string      `json:"moderation_reason_code,omitempty"`
	Featured             bool        `json:"featured,omitempty"`
	TeacherReply         bool        `json:"teacher_reply,omitempty"`
	DisclosureCourse     string      `json:"disclosure_course,omitempty"`
	DisclosureTerm       string      `json:"disclosure_term,omitempty"`
	ID                   string      `json:"id"`
	RootID               string      `json:"root_id"`
	ParentID             string      `json:"parent_id,omitempty"`
	Owner                string      `json:"owner"`
	SchoolID             string      `json:"school_id"`
	Input                Input       `json:"input"`
	TeacherIDs           []string    `json:"teacher_ids"`
	Evidence             []Evidence  `json:"evidence"`
	State                string      `json:"state"`
	Revision             int64       `json:"revision"`
	FirstPublishedAt     *time.Time  `json:"first_published_at"`
	CreatedAt            time.Time   `json:"created_at"`
	UpdatedAt            time.Time   `json:"updated_at"`
	ExpiresAt            *time.Time  `json:"expires_at"`
	RuleVersion          string      `json:"rule_version"`
	Projection           *Projection `json:"-"`
	ReviewRequested      bool        `json:"review_requested"`
	ParentAuthorHandle   string      `json:"parent_author_handle,omitempty"`
}
type Projection struct {
	Identity                   Identity
	Upvotes, Downvotes, MyVote int
}
type Identity struct {
	RootID, Subject, Handle string
	Signed                  bool
}
type Author struct {
	Disclosures []DisclosureOption `json:"disclosures,omitempty"`
	Anonymous   bool               `json:"anonymous"`
	Handle      string             `json:"handle"`
	Profile     *Profile           `json:"profile,omitempty"`
}
type View struct {
	AssessmentMethod     AssessmentMethod `json:"assessment_method,omitempty"`
	EnrollmentStatus     string           `json:"enrollment_status,omitempty"`
	Appends              []Append         `json:"appends,omitempty"`
	ModerationReasonCode string           `json:"moderation_reason_code,omitempty"`
	ReplyCount           *int             `json:"reply_count,omitempty"`
	ReplyPreview         *[]View          `json:"reply_preview,omitempty"`
	Featured             bool             `json:"featured,omitempty"`
	CanEdit              bool             `json:"can_edit"`
	State                string           `json:"state"`
	ID                   string           `json:"id"`
	RootID               string           `json:"root_id"`
	ParentID             string           `json:"parent_id,omitempty"`
	Kind                 string           `json:"kind"`
	SchoolID             string           `json:"school_id"`
	TargetID             string           `json:"target_id"`
	TermID               string           `json:"term_id,omitempty"`
	TeacherIDs           []string         `json:"teacher_ids,omitempty"`
	AttributedTeacherIDs []string         `json:"attributed_teacher_ids,omitempty"`
	Grade                *Grade           `json:"grade,omitempty"`
	Title                string           `json:"title"`
	Body                 string           `json:"body"`
	Ratings              [5]int           `json:"ratings"`
	Author               Author           `json:"author"`
	Revision             int64            `json:"revision"`
	PublishedAt          *time.Time       `json:"published_at"`
	Upvotes              int              `json:"upvotes"`
	Downvotes            int              `json:"downvotes"`
	MyVote               int              `json:"my_vote"`
	Mine                 bool             `json:"mine"`
	ParentAuthorHandle   string           `json:"parent_author_handle,omitempty"`
	ParentVisible        *bool            `json:"parent_visible,omitempty"`
}
type Result struct {
	ID        string     `json:"id"`
	State     string     `json:"state,omitempty"`
	Revision  int64      `json:"revision,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}
type Action struct {
	Action   string `json:"action"`
	Revision int64  `json:"revision"`
	Input    *Input `json:"input,omitempty"`
	Body     string `json:"body,omitempty"`
	Vote     int    `json:"vote,omitempty"`
}
type Draft struct {
	ReferenceIDs   []string  `json:"trusted_reference_ids,omitempty"`
	ReferenceState string    `json:"reference_state,omitempty"`
	RootID         string    `json:"root_id,omitempty"`
	ID             string    `json:"id"`
	Revision       int64     `json:"revision"`
	Owner          string    `json:"owner"`
	Input          Input     `json:"input"`
	UpdatedAt      time.Time `json:"updated_at"`
}
type DraftView struct {
	ReferenceIDs   []string   `json:"reference_ids"`
	ReferenceState string     `json:"reference_state"`
	ID             string     `json:"id"`
	Revision       int64      `json:"revision"`
	Input          Input      `json:"input"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	Withdrawn      bool       `json:"withdrawn"`
	RootID         string     `json:"root_id,omitempty"`
	ParentID       string     `json:"parent_id,omitempty"`
}

// ViewOptions controls detail visibility and optional fields.
type ViewOptions struct {
	IncludeAppends bool
	// Own restricts the result to an entry belonging to the requester.
	Own                  bool
	IncludeTeacherIDs    bool
	IncludeParentSummary bool
}

type Filter struct {
	IncludeAppends                                       bool
	IncludeParentSummary                                 bool
	IncludeTeacherIDs                                    bool
	IncludeReplyPreview                                  bool
	Featured, HasTeacherReply                            *bool
	RatingGroup                                          string
	SchoolID                                             string
	EquivalentTargets, EquivalentTeachers                []string
	Kind, TargetID, TermID, RootID, Owner, Viewer, After string
	TeacherID, Sort, CursorID                            string
	CursorTime                                           *time.Time
	CursorVotes, CursorFeatured, CursorScore             *int
	Now                                                  time.Time
	Limit                                                int
}
type Page struct {
	Items                 []View `json:"items"`
	Next                  string `json:"next"`
	LowScoreFoldThreshold *int   `json:"low_score_fold_threshold,omitempty"`
}
type AdminEntry struct {
	Appends              []Append   `json:"appends,omitempty"`
	ChangeReason         string     `json:"change_reason,omitempty"`
	ChangeOrigin         string     `json:"change_origin,omitempty"`
	ModerationReasonCode string     `json:"moderation_reason_code,omitempty"`
	ReviewRequested      bool       `json:"review_requested,omitempty"`
	Featured             bool       `json:"featured,omitempty"`
	ID                   string     `json:"id"`
	RootID               string     `json:"root_id"`
	ParentID             string     `json:"parent_id,omitempty"`
	SchoolID             string     `json:"school_id"`
	Input                Input      `json:"input"`
	AuthorHandle         string     `json:"author_handle"`
	Anonymous            bool       `json:"anonymous"`
	State                string     `json:"state"`
	Revision             int64      `json:"revision"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            *time.Time `json:"updated_at,omitempty"`
	PublishedAt          *time.Time `json:"published_at"`
}
type AdminFilter struct {
	SchoolID, Kind, State, TargetID, RootID, Sort, After, CursorID string
	EquivalentTargets                                              []string
	ReviewRequested, Featured                                      *bool
	CursorTime                                                     *time.Time
	Now                                                            time.Time
	Limit                                                          int
}
type AdminBatchItem struct {
	ObjectID string `json:"object_id"`
	Revision int64  `json:"revision"`
}
type AdminBatchApproveRequest struct {
	SchoolID string           `json:"school_id"`
	Items    []AdminBatchItem `json:"items"`
}
type AdminBatchItemResult struct {
	ObjectID string `json:"object_id"`
	Status   string `json:"status"`
	State    string `json:"state,omitempty"`
	Revision int64  `json:"revision,omitempty"`
}
type AdminBatchApproveResponse struct {
	Items []AdminBatchItemResult `json:"items"`
}
type AdminPage struct {
	Items []AdminEntry `json:"items"`
	Next  string       `json:"next"`
}
type Band struct {
	Ratio   *float64 `json:"ratio,omitempty"`
	Level   int      `json:"level"`
	Samples int      `json:"samples"`
	Courses int      `json:"courses"`
}

func (b *Band) setMean(mean float64) {
	b.Level = int(math.Floor(mean + 0.5))
	// Round before subtracting 25 to avoid cancellation near half-hundredths.
	// Allow one ULP for a midpoint represented just below its exact value.
	ratio := (math.Round(math.Nextafter(mean*25, math.Inf(1))) - 25) / 100
	b.Ratio = &ratio
}

type CourseStatistic struct {
	CourseID   string  `json:"course_id"`
	Dimensions [5]Band `json:"dimensions"`
}
type Statistics struct {
	Courses    []CourseStatistic `json:"courses"`
	Next       string            `json:"next"`
	Dimensions [5]Band           `json:"dimensions"`
	From       *time.Time        `json:"from"`
	Until      *time.Time        `json:"until"`
}
type Replay struct {
	InheritedRatingTexts map[string][][]string `json:",omitempty"`
	Owner                string
	Digest               string
	Result               Result
	Until                time.Time
	ObjectID             string
	Batch                *AdminBatchApproveResponse `json:"batch,omitempty"`
	TeacherNote          *TeacherNoteRecord         `json:"teacher_note,omitempty"`
}
type Event struct {
	Reason                             string `json:"-"`
	ID, Type, Subject, SchoolID, Actor string
	Revision                           int64
	At                                 time.Time
}
type Inspection struct {
	PendingAppendIDs          []string
	ReviewRequested           bool
	ID, Kind, SchoolID, Owner string
	Revision                  int64
	Visible                   bool
}
type Decision struct {
	AppendID         string   `json:"append_id,omitempty"`
	TeacherIDs       []string `json:"teacher_ids,omitzero"`
	EvidenceRevision string   `json:"evidence_revision,omitempty"`
	ReasonCode       string   `json:"reason_code,omitempty"`
	ID               string   `json:"id"`
	ObjectID         string   `json:"object_id"`
	Revision         int64    `json:"revision"`
	Action           string   `json:"action"`
	Body             *string  `json:"body,omitempty"`
	Subject          string   `json:"subject,omitempty"`
	AuthorHandle     string   `json:"author_handle,omitempty"`
	Signed           bool     `json:"signed"`
	Reason           string   `json:"reason"`
}
type Repository interface {
	CommunityCursorKey(context.Context) ([]byte, error)
	Transaction(context.Context, func(Transaction) error) error
}
type Transaction interface {
	DiscoveryVotes(subject, school, after string, limit int, now time.Time) ([]DiscoveryVote, error)
	DiscoveryCurrent(string, []string, time.Time) ([]DiscoveryDocument, error)
	ActivityDisclosureCandidates([]string) ([]Entry, error)
	ClosedOwners([]string) (map[string]bool, error)
	CloseOwner(string, string, time.Time) error
	OwnedReferences(string, []string, time.Time) ([]string, error)
	History(string, int64, int) ([]Entry, error)
	Presentation(string) (Presentation, error)
	SavePresentation(Presentation) error
	Lock(string) error
	Entry(string) (Entry, error)
	EntryKeyByPublicID(string) (string, error)
	EntryKeysByPublicIDs([]string) (map[string]string, error)
	EntryPublicIDs([]string) (map[string]string, error)
	SaveEntry(Entry) error
	DeleteEntry(Entry) error
	List(Filter) ([]Entry, error)
	Expired(time.Time, int) ([]Entry, error)
	Identity(root, subject string) (Identity, error)
	IdentityByHandle(root, handle string) (Identity, error)
	SaveIdentity(Identity) error
	Vote(id, subject string) (int, error)
	SetVote(id, subject string, value int, at time.Time) error
	VoteCounts(id string) (int, int, error)
	Voted(subject, after string, limit int, now time.Time) ([]Entry, error)
	Draft(string) (Draft, error)
	SaveDraft(Draft) error
	DeleteDraft(string) error
	Drafts(subject, after string, limit int) ([]Draft, error)
	Withdrawals(subject, after string, limit int, now time.Time) ([]Entry, error)
	Replay(string) (Replay, error)
	SaveReplay(string, Replay) error
	Event(Event) error
	AuditRead(Event) error
	AdminEntries(school, kind, state, after string, limit int, now time.Time) ([]Entry, error)
}

// OwnVote is a receipt for the caller's action, not a projection of its target.
type OwnVote struct {
	ID       string `json:"id"`
	RootID   string `json:"root_id"`
	SchoolID string `json:"school_id"`
	Kind     string `json:"kind"`
	TargetID string `json:"target_id"`
	TermID   string `json:"term_id"`
	MyVote   int    `json:"my_vote"`
}
