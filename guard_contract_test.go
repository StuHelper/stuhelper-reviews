package reviews_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestGuardReadContract(t *testing.T) {
	want := map[string]string{
		"/api/v1/reviews":                                   "review.read",
		"/api/v1/reviews/{id}":                              "review.read",
		"/api/v1/reviews/statistics":                        "review.read",
		"/api/v1/reviews/summaries":                         "review.read",
		"/api/v1/reviews/compose":                           "review.read",
		"/api/v1/reviews/presentation":                      "review.read",
		"/api/v1/reviews/courses/{course_id}/teacher-notes": "review.read",
	}
	var contract struct {
		Paths map[string]map[string]json.RawMessage
	}
	raw, err := os.ReadFile("contracts/reviews.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	for path, operations := range contract.Paths {
		if strings.Contains(path, "/reading-cases") || strings.HasSuffix(path, "/reading-restriction") {
			t.Errorf("Reviews must not serve Guard case path %s", path)
		}
		for _, method := range []string{"get", "head"} {
			operation, exists := operations[method]
			if !exists {
				continue
			}
			var read struct {
				Category string `json:"x-stuhelper-guard-category"`
				Object   string `json:"x-stuhelper-guard-object"`
			}
			if err := json.Unmarshal(operation, &read); err != nil {
				t.Fatal(err)
			}
			wantObject := ""
			if method == "get" && path == "/api/v1/reviews/{id}" {
				wantObject = "id"
			}
			if read.Object != wantObject {
				t.Errorf("%s %s Guard coverage object = %q, want %q", method, path, read.Object, wantObject)
			}
			if read.Category != want[path] {
				t.Errorf("%s %s category = %q, want %q", method, path, read.Category, want[path])
			}
		}
	}
	for path := range want {
		if _, exists := contract.Paths[path]["get"]; !exists {
			t.Errorf("missing guarded GET operation %s", path)
		}
	}
}
