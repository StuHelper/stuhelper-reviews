package reviews_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
	"github.com/StuHelper/stuhelper-reviews/sdk"
)

const reviewTextHeader = "X-Review-Text-Encoding"
const reviewTextMedia = "application/vnd.stuhelper.review-text.v1+json"

func TestCommunityReviewTextEncodingHTTP(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	input := input("course", "autumn", 4)
	input.Title = "合成评价标题 🧪"
	input.Body = "合成评价正文\nالعربية 👩🏽‍💻"
	root := create(t, f, "encoding-review", input)
	replyBody := "合成回复 متن 🪄"
	reply, err := f.service.Reply(ctx, student, root.ID, "encoding-reply", r.Input{
		Kind: "reply", TargetID: "course", Body: replyBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(6 * time.Minute)
	appendBody := strings.Repeat("🧪", 4000)
	if _, err := f.service.Action(ctx, student, root.ID, "encoding-append", r.Action{
		Action: "append", Revision: root.Revision, Body: appendBody,
	}); err != nil {
		t.Fatal(err)
	}
	draft, err := f.service.SaveDraft(ctx, student, "", "encoding-draft", input, 0)
	if err != nil {
		t.Fatal(err)
	}
	actor := student
	handler := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) {
		return actor, nil
	}}.Routes()
	request := func(method, path string, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		for _, value := range header {
			req.Header.Add(reviewTextHeader, value)
		}
		rec := httptest.NewRecorder()
		// Hold the request ID constant for byte-for-byte error comparisons.
		rec.Header().Set("X-Request-ID", "encoding-comparison")
		handler.ServeHTTP(rec, req)
		return rec
	}
	get := func(path string, header ...string) *httptest.ResponseRecorder {
		t.Helper()
		rec := request(http.MethodGet, path, header...)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", path, rec.Code, rec.Body)
		}
		return rec
	}

	rootPublic := publicEntryID(t, f.service, root.ID)
	replyPublic := publicEntryID(t, f.service, reply.ID)
	const api = "/api/v1/reviews"
	listOptions := "?kind=course&include_appends=true&include_reply_preview=true"
	detailOptions := "?include_appends=true"
	cases := []struct {
		name, path   string
		page         bool
		visibleTexts []string
	}{
		{"community list", api + listOptions, true, []string{input.Title, "合成评价正文", replyBody, appendBody}},
		{"community detail", api + "/" + rootPublic + detailOptions, false, []string{input.Title, "合成评价正文", appendBody}},
		{"reply list", api + "?root_id=" + rootPublic, true, []string{replyBody}},
		{"reply detail", api + "/" + replyPublic, false, []string{replyBody}},
		{"own list", api + "/me/entries" + listOptions, true, []string{input.Title, "合成评价正文", replyBody, appendBody}},
		{"own detail", api + "/me/entries/" + rootPublic + detailOptions, false, []string{input.Title, "合成评价正文", appendBody}},
		{"own reply", api + "/me/entries/" + replyPublic, false, []string{replyBody}},
		{"empty page", api + "?kind=course&target_id=other", true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plaintext, encoded := get(tc.path), get(tc.path, "v1")
			var meta struct {
				TextEncoding string `json:"text_encoding"`
				Nonce        string `json:"nonce"`
			}
			if err := json.Unmarshal(encoded.Body.Bytes(), &meta); err != nil || meta.TextEncoding != "v1" {
				t.Fatalf("missing v1 response metadata: %v", err)
			}
			nonce, err := base64.RawURLEncoding.Strict().DecodeString(meta.Nonce)
			if err != nil || len(nonce) != 16 || bytes.Count(encoded.Body.Bytes(), []byte(`"nonce"`)) != 1 ||
				bytes.Count(encoded.Body.Bytes(), []byte(`"text_encoding"`)) != 1 {
				t.Fatalf("want one response-level 16-byte nonce: %v", err)
			}
			for _, text := range tc.visibleTexts {
				if !strings.Contains(plaintext.Body.String(), text) || strings.Contains(encoded.Body.String(), text) {
					t.Fatalf("text is missing from plaintext or present on the encoded wire: %.30s", text)
				}
			}
			if strings.HasPrefix(tc.path, api+"/me/") {
				if plaintext.Header().Get("Cache-Control") != "no-store" || plaintext.Header().Get("Vary") != reviewTextHeader {
					t.Fatalf("own response negotiation headers: %v", plaintext.Header())
				}
			} else {
				if plaintext.Header().Get("Cache-Control") != "private, no-cache" || !strings.Contains(plaintext.Header().Get("Vary"), reviewTextHeader) || plaintext.Header().Get("ETag") == "" {
					t.Fatalf("community plaintext negotiation headers: %v", plaintext.Header())
				}
			}
			if encoded.Header().Get("Cache-Control") != "no-store" || encoded.Header().Get("Vary") != reviewTextHeader {
				t.Fatalf("encoded response negotiation headers: %v", encoded.Header())
			}
			if !strings.HasPrefix(plaintext.Header().Get("Content-Type"), "application/json") || encoded.Header().Get("Content-Type") != reviewTextMedia {
				t.Fatal("incorrect media types for the two representations")
			}
			switch tc.name {
			case "community list":
				v, err := sdk.ParseListReviewsResponse(encoded.Result())
				if err != nil || v.JSON200 != nil || v.ApplicationvndStuhelperReviewTextV1JSON200 == nil ||
					v.ApplicationvndStuhelperReviewTextV1JSON200.Nonce == nil ||
					*v.ApplicationvndStuhelperReviewTextV1JSON200.Nonce != meta.Nonce {
					t.Fatalf("generated Go SDK did not read encoded list: %v", err)
				}
			case "community detail":
				v, err := sdk.ParseGetReviewResponse(encoded.Result())
				if err != nil || v.JSON200 != nil || v.ApplicationvndStuhelperReviewTextV1JSON200 == nil ||
					v.ApplicationvndStuhelperReviewTextV1JSON200.Nonce == nil ||
					*v.ApplicationvndStuhelperReviewTextV1JSON200.Nonce != meta.Nonce {
					t.Fatalf("generated Go SDK did not read encoded detail: %v", err)
				}
			}
			parse := func(rec *httptest.ResponseRecorder) []r.View {
				t.Helper()
				if tc.page {
					var page r.Page
					if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
						t.Fatal(err)
					}
					return page.Items
				}
				var view r.View
				if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
					t.Fatal(err)
				}
				return []r.View{view}
			}
			views := parse(encoded)
			for i := range views {
				decodeReviewView(t, &views[i], nonce)
			}
			if !reflect.DeepEqual(parse(plaintext), views) {
				t.Fatal("decoded views differ from plaintext")
			}
			if !bytes.Equal(plaintext.Body.Bytes(), get(tc.path).Body.Bytes()) ||
				strings.Contains(plaintext.Body.String(), `"text_encoding"`) || strings.Contains(plaintext.Body.String(), `"nonce"`) {
				t.Fatal("legacy response changed")
			}
			again := get(tc.path, "v1")
			if strings.Contains(again.Body.String(), meta.Nonce) {
				t.Fatal("response nonce was reused")
			}
			if len(tc.visibleTexts) > 0 && reflect.DeepEqual(parse(again), parse(encoded)) {
				t.Fatal("repeated request returned identical encoded fields")
			}
		})
	}

	path := api + "/" + rootPublic + detailOptions
	plain := get(path).Body.String()
	if get(path, "v2").Body.String() != plain || get(path, "v1", "v1").Body.String() != plain {
		t.Fatal("unknown or repeated header changed the legacy response")
	}
	for _, tc := range cases {
		for _, header := range [][]string{nil, {"v1"}, {"v2"}} {
			selected := get(tc.path, header...)
			head := request(http.MethodHead, tc.path, header...)
			if head.Code != selected.Code || head.Body.Len() != 0 {
				t.Fatalf("%s HEAD returned %d with %d body bytes", tc.name, head.Code, head.Body.Len())
			}
			for _, name := range []string{"Content-Type", "Vary", "Cache-Control"} {
				if head.Header().Get(name) != selected.Header().Get(name) {
					t.Errorf("%s HEAD and GET select different %s for %q", tc.name, name, header)
				}
			}
		}
	}
	draftPath := api + "/me/drafts/" + draft.ID
	if a, b := get(draftPath), get(draftPath, "v1"); a.Body.String() != b.Body.String() ||
		!strings.Contains(b.Body.String(), input.Title) || b.Header().Get("Vary") != "" {
		t.Fatal("encoding affected the own draft detail")
	}

	actor = r.Principal{Subject: "admin"}
	for _, path := range []string{
		api + "/admin/entries?school_id=school&include_appends=true",
		api + "/admin/entries/" + rootPublic + detailOptions,
		api + "/admin/entries/" + rootPublic + "/history",
	} {
		a, b := get(path), get(path, "v1")
		if a.Body.String() != b.Body.String() || !strings.Contains(b.Body.String(), input.Title) || b.Header().Get("Vary") != "" {
			t.Fatalf("encoding affected %s", path)
		}
	}

	for _, denied := range []struct {
		actor r.Principal
		code  int
	}{
		{r.Principal{}, http.StatusUnauthorized},
		{r.Principal{Subject: "member"}, http.StatusForbidden},
	} {
		actor = denied.actor
		a, b := request(http.MethodGet, api+"/"+rootPublic), request(http.MethodGet, api+"/"+rootPublic, "v1")
		if a.Code != denied.code || b.Code != denied.code || a.Body.String() != b.Body.String() ||
			a.Header().Get("Content-Type") != "application/problem+json" || b.Header().Get("Content-Type") != "application/problem+json" ||
			!strings.Contains(a.Body.String(), `"request_id":"encoding-comparison"`) {
			t.Fatalf("encoding changed access decision: %d, %d; want %d", a.Code, b.Code, denied.code)
		}
	}
}

func decodeReviewView(t *testing.T, v *r.View, nonce []byte) {
	t.Helper()
	decode := func(value, id, field string) string {
		t.Helper()
		text, err := decodeReviewText(value, nonce, id+":"+field)
		if err != nil {
			t.Fatalf("could not decode %s for %s: %v", field, id, err)
		}
		return text
	}
	v.Title = decode(v.Title, v.ID, "title")
	v.Body = decode(v.Body, v.ID, "body")
	for i := range v.Appends {
		item := &v.Appends[i]
		item.Body = decode(item.Body, item.ID, "append")
	}
	if v.ReplyPreview != nil {
		for i := range *v.ReplyPreview {
			decodeReviewView(t, &(*v.ReplyPreview)[i], nonce)
		}
	}
}

func decodeReviewText(value string, nonce []byte, selector string) (string, error) {
	data, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return "", err
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(selector))
	x, y, z, w := binary.LittleEndian.Uint32(nonce), binary.LittleEndian.Uint32(nonce[4:]),
		binary.LittleEndian.Uint32(nonce[8:]), binary.LittleEndian.Uint32(nonce[12:])^hash.Sum32()
	if x|y|z|w == 0 {
		x = 1
	}
	for offset := 0; offset < len(data); offset += 4 {
		t := x ^ (x << 11)
		x, y, z, w = y, z, w, w^(w>>19)^t^(t>>8)
		for i := 0; i < 4 && offset+i < len(data); i++ {
			data[offset+i] ^= byte(w >> (8 * i))
		}
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("invalid UTF-8 after decoding")
	}
	return string(data), nil
}
