package ehentai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestSearchTagsMapsResponseByGallery(t *testing.T) {
	calls := 0
	c := searchTestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.String() != apiEndpoint || r.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
		}
		var payload struct {
			Method string `json:"method"`
			GIDList [][]any `json:"gidlist"`
			Namespace int `json:"namespace"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		want := [][]any{{float64(1), "aaaaaaaa"}, {float64(2), "bbbbbbbb"}}
		if payload.Method != "gdata" || payload.Namespace != 1 || !reflect.DeepEqual(payload.GIDList, want) {
			t.Fatalf("unexpected payload: %+v", payload)
		}
		return searchResponse(r, `{"gmetadata":[{"gid":2,"token":"bbbbbbbb","tags":["female:two"]},{"gid":1,"token":"aaaaaaaa","tags":["artist:one"]}]}`), nil
	})
	items := []SearchItem{{URL: "https://e-hentai.org/g/1/aaaaaaaa/"}, {URL: "https://e-hentai.org/g/2/bbbbbbbb/"}, {URL: "https://e-hentai.org/g/1/aaaaaaaa/"}}
	if err := c.SearchTags(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !reflect.DeepEqual(items[0].Tags, []string{"artist:one"}) || !reflect.DeepEqual(items[1].Tags, []string{"female:two"}) || !reflect.DeepEqual(items[2].Tags, items[0].Tags) {
		t.Fatalf("calls=%d items=%+v", calls, items)
	}
}

func TestSearchTagsFailuresDoNotModifyItems(t *testing.T) {
	cases := []struct {
		name, body string
		want error
	}{
		{"malformed", `{`, ErrParse},
		{"top-level error", `{"error":"failed"}`, ErrNotFound},
		{"gallery error", `{"gmetadata":[{"error":"gone"}]}`, ErrNotFound},
		{"missing gallery", `{"gmetadata":[{"gid":1,"token":"aaaaaaaa","tags":[]}]}`, ErrNotFound},
		{"missing tags", `{"gmetadata":[{"gid":1,"token":"aaaaaaaa"}]}`, ErrParse},
		{"wrong token", `{"gmetadata":[{"gid":1,"token":"cccccccc","tags":[]}]}`, ErrParse},
		{"duplicate", `{"gmetadata":[{"gid":1,"token":"aaaaaaaa","tags":[]},{"gid":1,"token":"aaaaaaaa","tags":[]}]}`, ErrParse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := searchTestClient(t, func(r *http.Request) (*http.Response, error) { return searchResponse(r, tc.body), nil })
			items := []SearchItem{{URL: "https://e-hentai.org/g/1/aaaaaaaa/", Tags: []string{"old"}}, {URL: "https://e-hentai.org/g/2/bbbbbbbb/"}}
			if err := c.SearchTags(context.Background(), items); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if !reflect.DeepEqual(items[0].Tags, []string{"old"}) || items[1].Tags != nil {
				t.Fatalf("items modified: %+v", items)
			}
		})
	}
}

func TestSearchTagsBatchesAndLimitsTags(t *testing.T) {
	calls := 0
	c := searchTestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		var payload struct { GIDList [][]any `json:"gidlist"` }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil { t.Fatal(err) }
		if len(payload.GIDList) > 25 { t.Fatalf("too many galleries: %d", len(payload.GIDList)) }
		metadata := make([]map[string]any, 0, len(payload.GIDList))
		for _, pair := range payload.GIDList {
			metadata = append(metadata, map[string]any{"gid": pair[0], "token": pair[1], "tags": strings.Split(strings.Repeat("tag,", 101), ",")})
		}
		body, err := json.Marshal(map[string]any{"gmetadata": metadata})
		if err != nil { t.Fatal(err) }
		return searchResponse(r, string(body)), nil
	})
	items := make([]SearchItem, 26)
	for i := range items { items[i].URL = fmt.Sprintf("https://e-hentai.org/g/%d/aaaaaaaa/", i+1) }
	if err := c.SearchTags(context.Background(), items); err != nil { t.Fatal(err) }
	if calls != 2 { t.Fatalf("calls=%d, want 2", calls) }
	for _, item := range items { if len(item.Tags) != 100 { t.Fatalf("tag count=%d", len(item.Tags)) } }
}

func TestSearchTagsEmptyAndInvalidInput(t *testing.T) {
	c := searchTestClient(t, func(r *http.Request) (*http.Response, error) { t.Fatal("unexpected request"); return nil, nil })
	if err := c.SearchTags(context.Background(), nil); err != nil { t.Fatal(err) }
	if err := c.SearchTags(context.Background(), []SearchItem{{URL: "https://example.com/g/1/aaaaaaaa/"}}); !errors.Is(err, ErrParse) {
		t.Fatalf("invalid URL: %v", err)
	}
}

func TestSearchTagsLaterBatchFailureIsAtomic(t *testing.T) {
	calls := 0
	c := searchTestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("network failure")
		}
		var payload struct {
			GIDList [][]any `json:"gidlist"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		metadata := make([]map[string]any, 0, len(payload.GIDList))
		for _, pair := range payload.GIDList {
			metadata = append(metadata, map[string]any{"gid": pair[0], "token": pair[1], "tags": []string{"new"}})
		}
		body, err := json.Marshal(map[string]any{"gmetadata": metadata})
		if err != nil {
			t.Fatal(err)
		}
		return searchResponse(r, string(body)), nil
	})
	items := make([]SearchItem, 26)
	for i := range items {
		items[i] = SearchItem{URL: fmt.Sprintf("https://e-hentai.org/g/%d/aaaaaaaa/", i+1), Tags: []string{"old"}}
	}
	if err := c.SearchTags(context.Background(), items); err == nil {
		t.Fatal("expected network failure")
	}
	for _, item := range items {
		if !reflect.DeepEqual(item.Tags, []string{"old"}) {
			t.Fatalf("items modified: %+v", item)
		}
	}
}
