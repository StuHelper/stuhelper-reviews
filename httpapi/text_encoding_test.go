package httpapi

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	reviews "github.com/StuHelper/stuhelper-reviews"
)

func TestReviewTextEncodingV1Vectors(t *testing.T) {
	first := reviewTextEncoding{seed: reviewTextStream{0x03020100, 0x07060504, 0x0b0a0908, 0x0f0e0d0c}}
	second := reviewTextEncoding{seed: reviewTextStream{0xfcfdfeff, 0xf8f9fafb, 0xf4f5f6f7, 0xf0f1f2f3}}
	for _, v := range []struct {
		encoding              reviewTextEncoding
		selector, plain, wire string
	}{
		{first, "review-1:title", "课程评价", "xRWf4WA60J4qWJrd"},
		{first, "reply-7:body", "你好 👩🏽‍💻", "K77w8OG3adLTlPmJzryq1YeNPD2ing"},
		{first, "append-9:append", "العربية 中文 🧪", "ccictFjbhLbywZzWwen_eLThGhGWVqD8z-U"},
		{first, "reply-7:title", "", ""},
		{second, "reply-7:body", "你好 👩🏽‍💻", "01kPDx5Ili0rcwZ2MUNVKliKA8JigQ"},
		{first, "review-1:body", "\uFEFF正文\nline", "0lkb2GVNW5857sg7u-Y"},
	} {
		if got := v.encoding.text(v.plain, v.selector); got != v.wire {
			t.Errorf("%q produced %q, want %q", v.selector, got, v.wire)
		}
	}
}

func BenchmarkReviewTextResponse(b *testing.B) {
	for _, size := range []int{20, 100} {
		page := reviews.Page{Items: make([]reviews.View, size), Next: "next-page"}
		for i := range page.Items {
			id := fmt.Sprintf("review-%d", i)
			replies := make([]reviews.View, 3)
			for j := range replies {
				replies[j] = reviews.View{ID: fmt.Sprintf("%s-reply-%d", id, j), Body: strings.Repeat("合成回复 🙂 ", 18)}
			}
			page.Items[i] = reviews.View{
				ID: id, Title: "合成课程评价", Body: strings.Repeat("合成课程正文 العربية 🧪 ", 42),
				ReplyPreview: &replies, Appends: []reviews.Append{{ID: id + "-append", Body: strings.Repeat("合成追评 📝 ", 24)}},
			}
		}
		for _, header := range []string{"plaintext", reviewTextEncodingV1} {
			b.Run(fmt.Sprintf("%d/%s", size, header), func(b *testing.B) {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/reviews", nil)
				if header == reviewTextEncodingV1 {
					req.Header.Set(reviewTextEncodingHeader, header)
				}
				sample := httptest.NewRecorder()
				respondReviewPage(sample, req, page, nil)
				b.ReportAllocs()
				for b.Loop() {
					respondReviewPage(httptest.NewRecorder(), req, page, nil)
				}
				b.ReportMetric(float64(sample.Body.Len()), "wire-B/op")
			})
		}
	}
}

func TestReviewTextEncodingDoesNotModifyViewSlices(t *testing.T) {
	nonce := [16]byte{0, 1, 2, 3}
	encoding := reviewTextEncoding{seed: reviewTextStream{x: binary.LittleEndian.Uint32(nonce[:])}}
	reply := []reviews.View{{ID: "r1", Body: "明文回复"}}
	items := []reviews.View{{
		ID: "review", Body: "明文课程评价", ReplyPreview: &reply, Appends: []reviews.Append{{ID: "append", Body: "明文追评"}},
	}}
	masked := encoding.views(items)
	if masked[0].Body == items[0].Body || (*masked[0].ReplyPreview)[0].Body == reply[0].Body ||
		masked[0].Appends[0].Body == items[0].Appends[0].Body {
		t.Fatal("encoding modified the source views or emitted plaintext")
	}
}
