package reviews_test

import (
	"testing"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
)

func TestLatestRatingSampleUsesCanonicalCourseAndTeacherAttribution(t *testing.T) {
	f, port := uiReviewFixture(t)
	ctx := t.Context()
	f.service.Config.Recommendations.MinimumSamples = 1
	publish := func(author r.Principal, course, term string, score int, teachers ...string) {
		t.Helper()
		f.now = f.now.Add(time.Second)
		in := input(course, term, score)
		in.TeacherIDs = teachers
		if _, err := f.service.Create(ctx, author, f.now.Format(time.RFC3339Nano), in); err != nil {
			t.Fatal(err)
		}
	}
	publish(student, "course-old", "autumn", 2, "teacher-a", "teacher-b")
	publish(student, "course-new", "spring", 5, "teacher-a")
	publish(r.Principal{Subject: "another-author"}, "course-new", "spring", 4, "teacher-c")
	f.moderation.outcome = "pending"
	publish(student, "course-new", "spring", 1, "teacher-a")
	port.aliases["course"] = map[string]string{"course-old": "course-new"}
	port.aliases["teacher"] = map[string]string{"teacher-a": "teacher-new", "teacher-b": "teacher-other", "teacher-c": "teacher-other"}
	for _, expected := range []struct {
		kind, id, statisticsID string
		level, samples         int
		chart                  [5]int
	}{
		{"course", "course-new", "course-new", 5, 2, [5]int{0, 0, 0, 20, 20}},
		{"teacher", "teacher-new", "teacher-new", 5, 1, [5]int{0, 0, 0, 0, 20}},
		{"teacher", "teacher-other", "teacher-other", 3, 2, [5]int{0, 20, 0, 20, 0}},
	} {
		stats, err := f.service.ReadStatsPage(ctx, student, expected.kind, expected.statisticsID, nil, nil, "", 20)
		if err != nil || len(stats.Courses) != 1 || stats.Courses[0].CourseID != "course-new" ||
			stats.Dimensions[0].Samples != expected.samples || stats.Dimensions[0].Level != expected.level {
			t.Errorf("statistics %s: %+v, %v", expected.id, stats, err)
		}
		summary, err := f.service.ReadSummaries(ctx, student, expected.kind, []string{expected.id}, true)
		if err != nil || len(summary.Items) != 1 {
			t.Fatalf("summary %s: %+v, %v", expected.id, summary, err)
		}
		item := summary.Items[0]
		if item.Dimensions[0].Samples != expected.samples || item.Dimensions[0].Level != expected.level ||
			len(item.Distribution) != 5 || item.Distribution[0].Weights != expected.chart {
			t.Errorf("summary %s: %+v", expected.id, item)
		}
		if expected.kind == "course" {
			if item.ReviewCount != 3 || len(item.Terms) != 2 {
				t.Fatalf("review or term count: %+v", item)
			}
			for _, term := range item.Terms {
				if term.TermID == "autumn" && term.Dimensions[0].Samples != 1 ||
					term.TermID == "spring" && term.Dimensions[0].Samples != 2 {
					t.Errorf("term should select the newest sample inside that term: %+v", term)
				}
			}
		}
	}
}
