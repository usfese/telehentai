package ehentai

import (
	"context"
	"errors"
	"io"
	"net/http"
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
	if len(result.Items) != 1 || result.Items[0] != (SearchItem{Title: "Title & More", URL: "https://e-hentai.org/g/123/abcdef1234/", Category: "Manga"}) || result.Next != "next:12345" || result.Prev != "prev:20000" {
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
