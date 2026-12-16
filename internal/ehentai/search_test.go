package ehentai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type searchTransport func(*http.Request) (*http.Response, error)

func (f searchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func searchTestClient(t *testing.T, handler searchTransport) *Client {
	t.Helper()
	c, err := New(Config{RequestInterval: time.Millisecond, Cookie: "ipb_member_id=123"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = &cookieTransport{base: handler, cookie: c.cfg.Cookie}
	return c
}

func searchResponse(r *http.Request, body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: r}
}

func TestSearchQueryCategoryAndPagination(t *testing.T) {
	calls := 0
	c := searchTestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		q := r.URL.Query()
		if r.URL.Host != "e-hentai.org" || q.Get("f_search") != `artist:"a & b"` || q.Get("f_cats") != "1019" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		if !strings.Contains(r.Header.Get("Cookie"), "ipb_member_id=123") {
			t.Error("cookie missing")
		}
		if calls == 2 && q.Get("next") != "12345" {
			t.Errorf("missing next cursor: %s", r.URL)
		}
		return searchResponse(r, `<html><a id="uprev" href="/?prev=20000">Prev</a><a id="unext" href="/?next=12345&amp;f_search=x">Next</a><table class="itg gltc"><tr><th>Title</th></tr><tr><td><div class="cn ct3">Manga</div></td><td><a href="/g/123/abcdef1234/"><div class="glink">Title &amp; More</div></a></td></tr></table></html>`), nil
	})
	opts := SearchOptions{Query: `artist:"a & b"`, Category: "Manga"}
	result, err := c.Search(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || !reflect.DeepEqual(result.Items[0], SearchItem{Title: "Title & More", URL: "https://e-hentai.org/g/123/abcdef1234/", Category: "Manga"}) || result.Next != "next:12345" || result.Prev != "prev:20000" {
		t.Fatalf("unexpected result: %+v", result)
	}
	opts.Cursor = result.Next
	if _, err := c.Search(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
}

func TestSearchEmptyAndInvalidPages(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"empty", `<html><p>No hits found</p></html>`, nil},
		{"banned", `<html><p>IP address has been banned</p></html>`, ErrForbidden},
		{"unknown", `<html><p>Something changed</p></html>`, ErrParse},
		{"broken table", `<table class="itg"><tr><td>unexpected</td></tr></table>`, ErrParse},
		{"foreign gallery", `<table class="itg"><tr><td><div class="cn">Manga</div></td><td><a href="https://evil.test/g/1/abcdef1234/"><div class="glink">Title</div></a></td></tr></table>`, ErrParse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := searchTestClient(t, func(r *http.Request) (*http.Response, error) { return searchResponse(r, tc.body), nil })
			result, err := c.Search(context.Background(), SearchOptions{})
			if tc.want == nil && (err != nil || len(result.Items) != 0) {
				t.Fatalf("got %+v, %v", result, err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v; want %v", err, tc.want)
			}
		})
	}
}

func TestSearchRejectsUntrustedInputAndNavigation(t *testing.T) {
	c := searchTestClient(t, func(r *http.Request) (*http.Response, error) {
		return searchResponse(r, `<a id="unext" href="https://evil.test/?next=123">Next</a><p>No hits found</p>`), nil
	})
	for _, opts := range []SearchOptions{{Category: "invalid"}, {Cursor: "https://evil.test/"}, {Cursor: "next:123&f_search=x"}, {Cursor: "prev:-1"}} {
		if _, err := c.Search(context.Background(), opts); err == nil {
			t.Errorf("accepted %+v", opts)
		}
	}
	result, err := c.Search(context.Background(), SearchOptions{})
	if err != nil || result.Next != "" {
		t.Fatalf("unsafe navigation: %+v, %v", result, err)
	}
}

func TestSearchThumbnails(t *testing.T) {
	for _, tc := range []struct {
		name, image, want string
	}{
		{"image src", `<img src="https://ehgt.org/t/a.jpg">`, "https://ehgt.org/t/a.jpg"},
		{"lazy image", `<img src="data:image/gif;base64,AA" data-src="//s.ehgt.org/t/a.jpg">`, "https://s.ehgt.org/t/a.jpg"},
		{"relative image", `<img src="/thumb/a.jpg">`, "https://e-hentai.org/thumb/a.jpg"},
		{"css background", `<div style="width:120px; background: transparent url('https://ehgt.org/t/a.jpg') no-repeat"></div>`, "https://ehgt.org/t/a.jpg"},
		{"css background image", `<div style="background-image: url(&quot;//s.ehgt.org/t/a.jpg&quot;)"></div>`, "https://s.ehgt.org/t/a.jpg"},
		{"missing", ``, ""},
		{"foreign", `<img src="https://evil.test/a.jpg">`, ""},
		{"lookalike", `<img src="https://ehgt.org.evil.test/a.jpg">`, ""},
		{"insecure", `<img src="http://ehgt.org/a.jpg">`, ""},
		{"credentials", `<img src="https://user@ehgt.org/a.jpg">`, ""},
		{"port", `<img src="https://ehgt.org:443/a.jpg">`, ""},
		{"unsafe css", `<div style="background:url(https://evil.test/a.jpg)"></div>`, ""},
		{"script url", `<img src="javascript:alert(1)">`, ""},
		{"malformed url", `<img src="https://ehgt.org:invalid/a.jpg">`, ""},
		{"background position only", `<div style="background-position: url(https://ehgt.org/a.jpg)"></div>`, ""},
		{"fallback", `<img data-src="https://evil.test/a.jpg" src="https://ehgt.org/a.jpg">`, "https://ehgt.org/a.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := searchTestClient(t, func(r *http.Request) (*http.Response, error) {
				return searchResponse(r, `<table class="itg"><tr><td>`+tc.image+`</td><td><div class="cn">Manga</div><a href="/g/123/abcdef1234/"><div class="glink">Title</div></a></td></tr></table>`), nil
			})
			result, err := c.Search(context.Background(), SearchOptions{})
			if err != nil || len(result.Items) != 1 || result.Items[0].Thumb != tc.want {
				t.Fatalf("got %+v, %v; want thumbnail %q", result, err, tc.want)
			}
		})
	}
}

func TestSearchThumbnailsStayWithTheirRows(t *testing.T) {
	c := searchTestClient(t, func(r *http.Request) (*http.Response, error) {
		return searchResponse(r, `<table class="itg">
			<tr><td><img src="https://ehgt.org/first.jpg"></td><td><div class="cn">Manga</div><a href="/g/1/abcdef1234/"><div class="glink">First</div></a></td></tr>
			<tr><td></td><td><div class="cn">Manga</div><a href="/g/2/abcdef1234/"><div class="glink">Second</div></a></td></tr>
			<tr><td><img src="https://ehgt.org/third.jpg"></td><td><div class="cn">Manga</div><a href="/g/3/abcdef1234/"><div class="glink">Third</div></a></td></tr>
		</table>`), nil
	})
	result, err := c.Search(context.Background(), SearchOptions{})
	if err != nil || len(result.Items) != 3 {
		t.Fatalf("got %+v, %v", result, err)
	}
	for i, want := range []string{"https://ehgt.org/first.jpg", "", "https://ehgt.org/third.jpg"} {
		if result.Items[i].Thumb != want {
			t.Errorf("item %d: got thumbnail %q; want %q", i, result.Items[i].Thumb, want)
		}
	}
}
