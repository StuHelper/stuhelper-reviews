package reviews_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

func TestRatingRatioHTTP(t *testing.T) {
	f, _ := uiReviewFixture(t)
	f.service.Config.MinSamples = 3
	for i, ratings := range [][5]int{{5, 1, 1, 4, 3}, {5, 1, 2, 4, 3}, {5, 1, 2, 3, 3}} {
		in := input("a-course", "autumn", 5)
		in.Ratings = ratings
		createAs(t, f, r.Principal{Subject: fmt.Sprintf("author-%d", i)}, "autumn", in)
	}
	in := input("b-course", "spring", 1)
	in.Ratings = [5]int{1, 5, 3, 2, 4}
	create(t, f, "spring", in)
	in.TermID = "autumn"
	in.Ratings[2] = 4
	createAs(t, f, r.Principal{Subject: "another-author"}, "autumn-b", in)

	h := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) { return student, nil }}.Routes()
	get := func(path string, out any) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/reviews/"+path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	type dimensions []struct {
		Level int             `json:"level"`
		Ratio json.RawMessage `json:"ratio"`
	}
	check := func(label string, got dimensions, want ...string) {
		t.Helper()
		if len(got) != 5 || len(want) != 5 {
			t.Fatalf("%s: expected five dimensions, got %d", label, len(got))
		}
		for i, expected := range want {
			if string(got[i].Ratio) != expected || (got[i].Level == 0) != (expected == "") {
				t.Errorf("%s dimension %d: level=%d ratio=%q, want ratio=%q", label, i, got[i].Level, got[i].Ratio, expected)
			}
		}
	}
	courseRatios := []string{"1", "0", "0.17", "0.67", "0.5"}
	teacherRatios := []string{"0.5", "0.5", "0.4", "0.46", "0.63"}
	teacherAutumnRatios := []string{"0.5", "0.5", "0.46", "0.46", "0.63"}
	insufficient := make([]string, 5)

	type statistics struct {
		Dimensions dimensions `json:"dimensions"`
		Courses    []struct {
			CourseID   string     `json:"course_id"`
			Dimensions dimensions `json:"dimensions"`
		} `json:"courses"`
	}
	var courseStats, teacherStats statistics
	get("statistics?kind=course&target_id=a-course", &courseStats)
	check("course statistics", courseStats.Dimensions, courseRatios...)
	get("statistics?kind=teacher&target_id=teacher-a", &teacherStats)
	check("teacher statistics", teacherStats.Dimensions, teacherRatios...)
	if len(teacherStats.Courses) != 2 || teacherStats.Courses[0].CourseID != "a-course" || teacherStats.Courses[1].CourseID != "b-course" {
		t.Fatalf("teacher course statistics: %+v", teacherStats.Courses)
	}
	check("teacher's a-course statistics", teacherStats.Courses[0].Dimensions, courseRatios...)
	check("teacher's b-course statistics", teacherStats.Courses[1].Dimensions, insufficient...)

	for _, test := range []struct {
		query, target, label string
		ratio                []string
		terms                map[string][]string
	}{
		{"kind=course&ids=a-course", "a-course", "course", courseRatios, map[string][]string{"autumn": courseRatios}},
		{"kind=course&ids=b-course", "b-course", "insufficient course", insufficient, map[string][]string{"autumn": insufficient, "spring": insufficient}},
		{"kind=teacher&ids=teacher-a", "teacher-a", "teacher", teacherRatios, map[string][]string{"autumn": teacherAutumnRatios, "spring": insufficient}},
	} {
		var summaries struct {
			Items []struct {
				TargetID   string     `json:"target_id"`
				Dimensions dimensions `json:"dimensions"`
				Terms      []struct {
					TermID     string     `json:"term_id"`
					Dimensions dimensions `json:"dimensions"`
				} `json:"terms"`
			} `json:"items"`
		}
		get("summaries?include_charts=true&"+test.query, &summaries)
		if len(summaries.Items) != 1 || summaries.Items[0].TargetID != test.target || len(summaries.Items[0].Terms) != len(test.terms) {
			t.Fatalf("%s summaries: %+v", test.label, summaries)
		}
		check(test.label+" summary", summaries.Items[0].Dimensions, test.ratio...)
		for _, term := range summaries.Items[0].Terms {
			check(test.label+" "+term.TermID+" term summary", term.Dimensions, test.terms[term.TermID]...)
			delete(test.terms, term.TermID)
		}
	}
}
