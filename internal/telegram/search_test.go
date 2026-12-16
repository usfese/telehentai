package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/usfese/telehentai/internal/ehentai"
)

func TestSearchCommand(t *testing.T) {
	for input, want := range map[string]bool{
		"/search": true, "/search@bot": true, "/search@": false,
		"/searching": false, "/help": false,
	} {
		if got := isSearchCommand(input); got != want {
			t.Errorf("isSearchCommand(%q) = %v, want %v", input, got, want)
		}
	}
}

func TestSearchKeyboardUsesShortOpaqueCallbacks(t *testing.T) {
	id := strings.Repeat("a", 24)
	keyboard := searchKeyboard(id, ^uint64(0), ehentai.SearchOptions{Category: "Manga", Query: strings.Repeat("query", 100)}, ehentai.SearchResult{Prev: strings.Repeat("p", 1000), Next: strings.Repeat("n", 1000)})
	var actions []string
	for _, row := range keyboard.InlineKeyboard {
		for _, button := range row {
			if len(button.CallbackData) > 64 || !strings.HasPrefix(button.CallbackData, "s:"+id+":") {
				t.Fatalf("invalid callback data %q", button.CallbackData)
			}
			actions = append(actions, button.Text)
		}
	}
	if len(actions) != len(searchCategories)+2 || actions[0] != "上一页" || actions[1] != "下一页" {
		t.Fatalf("unexpected buttons: %v", actions)
	}
	if !strings.Contains(strings.Join(actions, ","), "✓ Manga") {
		t.Fatalf("selected category missing: %v", actions)
	}
}

func TestSearchTextEscapesAndKeepsGalleryLinks(t *testing.T) {
	result := ehentai.SearchResult{Items: []ehentai.SearchItem{
		{Title: "A <B> & C", URL: "https://e-hentai.org/g/123/abcdef1234/", Category: "Manga"},
		{Title: "unsafe", URL: "https://example.com/"},
	}}
	got := searchText(ehentai.SearchOptions{Query: "a & b"}, result)
	for _, want := range []string{"a &amp; b", "A &lt;B&gt; &amp; C", `href="https://e-hentai.org/g/123/abcdef1234/"`, "[Manga]"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "example.com") {
		t.Fatalf("unsafe link displayed: %s", got)
	}
}

func TestSearchTextLimitsMessage(t *testing.T) {
	result := ehentai.SearchResult{}
	for i := range 100 {
		result.Items = append(result.Items, ehentai.SearchItem{Title: strings.Repeat("界", 100), URL: fmt.Sprintf("https://e-hentai.org/g/%d/abcdef1234/", i+1)})
	}
	got := searchText(ehentai.SearchOptions{Query: "tag"}, result)
	if !strings.Contains(got, "部分结果未显示") {
		t.Fatal("expected truncation notice")
	}
}

type testSearchResolver struct {
	mu    sync.Mutex
	calls []ehentai.SearchOptions
}

func (r *testSearchResolver) ResolveRef(context.Context, ehentai.Link) (ehentai.GalleryRef, error) {
	return ehentai.GalleryRef{}, nil
}

func (r *testSearchResolver) Search(_ context.Context, options ehentai.SearchOptions) (ehentai.SearchResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, options)
	return ehentai.SearchResult{}, nil
}

func TestSearchCallbacksBoundAndSerialized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/editMessageText") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 7, "date": 1, "chat": map[string]any{"id": 9, "type": "private"}}})
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	api, err := bot.New("token", bot.WithSkipGetMe(), bot.WithServerURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	resolver := &testSearchResolver{}
	id := strings.Repeat("a", 24)
	session := &searchSession{userID: 1, chatID: 9, messageID: 7, expires: time.Now().Add(time.Hour), options: ehentai.SearchOptions{Query: "tag"}, result: ehentai.SearchResult{Next: "cursor"}}
	b := &Bot{cfg: Config{AllowAllUsers: true}, resolver: resolver, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), searches: map[string]*searchSession{id: session}}
	callback := func(user, chat int64, message int) *models.CallbackQuery {
		return &models.CallbackQuery{ID: "callback", From: models.User{ID: user}, Data: "s:" + id + ":0:n", Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: message, Chat: models.Chat{ID: chat}}}}
	}
	b.handleSearchCallback(context.Background(), api, callback(2, 9, 7))
	b.handleSearchCallback(context.Background(), api, callback(1, 10, 7))
	b.handleSearchCallback(context.Background(), api, callback(1, 9, 8))
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.handleSearchCallback(context.Background(), api, callback(1, 9, 7))
		}()
	}
	wg.Wait()
	if len(resolver.calls) != 1 || resolver.calls[0].Cursor != "cursor" {
		t.Fatalf("unexpected searches: %+v", resolver.calls)
	}
	b.cfg = Config{AllowedUserIDs: map[int64]struct{}{2: {}}}
	denied := callback(1, 9, 7)
	denied.Data = "s:" + id + ":1:c2"
	b.handleSearchCallback(context.Background(), api, denied)
	if len(resolver.calls) != 1 {
		t.Fatal("unauthorized callback performed a search")
	}
	b.cfg.AllowAllUsers = true
	b.handleSearchCallback(context.Background(), api, denied)
	if len(resolver.calls) != 2 || resolver.calls[1].Category != "Manga" || resolver.calls[1].Cursor != "" || resolver.calls[1].Query != "tag" {
		t.Fatalf("category search did not reset pagination: %+v", resolver.calls)
	}
}

func TestSearchPageLocalAndRemoteBoundaries(t *testing.T) {
	result := ehentai.SearchResult{Items: make([]ehentai.SearchItem, 12), Prev: "prev", Next: "next"}
	for _, tc := range []struct {
		offset, count int
		prev, next    string
	}{{0, 5, "prev", "local"}, {5, 5, "local", "local"}, {10, 2, "local", "next"}} {
		page := searchPage(result, tc.offset)
		if len(page.Items) != tc.count || page.Prev != tc.prev || page.Next != tc.next {
			t.Fatalf("offset %d: %+v", tc.offset, page)
		}
	}
}

func TestSearchMediaAlbumFailureFallsBackInTopic(t *testing.T) {
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		methods = append(methods, method)
		w.Header().Set("Content-Type", "application/json")
		if method == "sendMediaGroup" {
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"bad image"}`)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil || r.FormValue("message_thread_id") != "42" {
			t.Errorf("missing topic on %s: %v", method, err)
		}
		if method == "sendPhoto" && strings.Contains(r.FormValue("photo"), "bad") {
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"bad image"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":11,"date":1,"chat":{"id":9,"type":"supergroup"}}}`)
	}))
	defer server.Close()
	api, err := bot.New("token", bot.WithSkipGetMe(), bot.WithServerURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	b := &Bot{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	page := ehentai.SearchResult{Items: []ehentai.SearchItem{
		{Title: "one", URL: "https://e-hentai.org/g/1/abcdef1234/", Thumb: "https://example.com/good.jpg"},
		{Title: "two", URL: "https://e-hentai.org/g/2/abcdef1234/", Thumb: "https://example.com/bad.jpg"},
		{Title: "three", URL: "https://e-hentai.org/g/3/abcdef1234/"},
	}}
	ids := b.sendSearchMedia(context.Background(), api, 9, 42, page)
	if len(ids) != 1 || ids[0] != 11 || strings.Join(methods, ",") != "sendMediaGroup,sendPhoto,sendPhoto" {
		t.Fatalf("ids %v methods %v", ids, methods)
	}
	if text := searchText(ehentai.SearchOptions{Query: "test"}, page); !strings.Contains(text, "three") || !strings.Contains(text, "two") {
		t.Fatalf("fallback links missing: %s", text)
	}
}

func TestSearchCallbackPaginatesLocallyBeforeFetching(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/editMessageText") {
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":7,"date":1,"chat":{"id":9,"type":"private"}}}`)
		} else {
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	defer server.Close()
	api, err := bot.New("token", bot.WithSkipGetMe(), bot.WithServerURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	resolver := &testSearchResolver{}
	id := strings.Repeat("b", 24)
	session := &searchSession{userID: 1, chatID: 9, messageID: 7, expires: time.Now().Add(time.Hour), result: ehentai.SearchResult{Items: make([]ehentai.SearchItem, 6), Next: "remote"}}
	b := &Bot{cfg: Config{AllowAllUsers: true}, resolver: resolver, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), searches: map[string]*searchSession{id: session}}
	callback := func(revision int, action string) {
		b.handleSearchCallback(context.Background(), api, &models.CallbackQuery{ID: "id", From: models.User{ID: 1}, Data: fmt.Sprintf("s:%s:%d:%s", id, revision, action), Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 7, Chat: models.Chat{ID: 9}}}})
	}
	callback(0, "n")
	if session.offset != 5 || len(resolver.calls) != 0 {
		t.Fatalf("local next: offset %d calls %v", session.offset, resolver.calls)
	}
	callback(1, "p")
	if session.offset != 0 || len(resolver.calls) != 0 {
		t.Fatalf("local previous: offset %d calls %v", session.offset, resolver.calls)
	}
	callback(2, "n")
	callback(3, "n")
	if len(resolver.calls) != 1 || resolver.calls[0].Cursor != "remote" || session.offset != 0 {
		t.Fatalf("remote next: offset %d calls %v", session.offset, resolver.calls)
	}
}

type taggedSearchResolver struct {
	result ehentai.SearchResult
	pages  [][]string
	fail   bool
}

func (r *taggedSearchResolver) ResolveRef(context.Context, ehentai.Link) (ehentai.GalleryRef, error) {
	return ehentai.GalleryRef{}, nil
}

func (r *taggedSearchResolver) Search(context.Context, ehentai.SearchOptions) (ehentai.SearchResult, error) {
	return r.result, nil
}

func (r *taggedSearchResolver) SearchTags(_ context.Context, items []ehentai.SearchItem) error {
	var urls []string
	for i := range items {
		urls = append(urls, items[i].URL)
		items[i].Tags = []string{"female:lolicon"}
	}
	r.pages = append(r.pages, urls)
	if r.fail {
		return errors.New("tag request failed")
	}
	return nil
}

func TestSearchTagsOnInitialPagePaginationAndFilter(t *testing.T) {
	var messages []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		w.Header().Set("Content-Type", "application/json")
		if method == "sendMessage" || method == "editMessageText" {
			messages = append(messages, r.FormValue("text"))
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":7,"date":1,"chat":{"id":9,"type":"private"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	api, err := bot.New("token", bot.WithSkipGetMe(), bot.WithServerURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	resolver := &taggedSearchResolver{}
	for i := 1; i <= 7; i++ {
		resolver.result.Items = append(resolver.result.Items, ehentai.SearchItem{Title: fmt.Sprintf("gallery %d", i), URL: fmt.Sprintf("https://e-hentai.org/g/%d/abcdef1234/", i)})
	}
	b := &Bot{cfg: Config{AllowAllUsers: true}, resolver: resolver, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	b.startSearch(context.Background(), api, &models.Message{From: &models.User{ID: 1}, Chat: models.Chat{ID: 9}}, "test")
	var id string
	for key := range b.searches {
		id = key
	}
	if id == "" {
		t.Fatal("search session not created")
	}
	callback := func(revision int, action string) {
		b.handleSearchCallback(context.Background(), api, &models.CallbackQuery{ID: "id", From: models.User{ID: 1}, Data: fmt.Sprintf("s:%s:%d:%s", id, revision, action), Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 7, Chat: models.Chat{ID: 9}}}})
	}
	resolver.fail = true
	callback(0, "n")
	resolver.fail = false
	callback(1, "c2")
	if len(resolver.pages) != 3 || len(resolver.pages[0]) != 5 || len(resolver.pages[1]) != 2 || len(resolver.pages[2]) != 5 {
		t.Fatalf("unexpected fetched pages: %v", resolver.pages)
	}
	if !strings.Contains(resolver.pages[1][0], "/6/") || !strings.Contains(resolver.pages[2][0], "/1/") {
		t.Fatalf("wrong page fetched: %v", resolver.pages)
	}
	if len(messages) != 3 || !strings.Contains(messages[0], "女性：#萝莉") || !strings.Contains(messages[1], "标签获取失败") || !strings.Contains(messages[1], "gallery 6") || strings.Contains(messages[1], "#萝莉") || !strings.Contains(messages[2], "女性：#萝莉") {
		t.Fatalf("unexpected messages: %v", messages)
	}
}

func TestSearchTextTagsPreserveLinksAndLength(t *testing.T) {
	result := ehentai.SearchResult{Items: []ehentai.SearchItem{
		{Title: "first & <one>", URL: "https://e-hentai.org/g/1/abcdef1234/", Tags: []string{"female:lolicon", "x<&:tag", "other:" + strings.Repeat("界", 5000)}},
		{Title: "second", URL: "https://e-hentai.org/g/2/abcdef1234/", Tags: []string{"male:shotacon"}},
	}}
	got := searchTextWithTagStatus(ehentai.SearchOptions{Query: strings.Repeat("😀", 500)}, result, true)
	for _, want := range []string{`1. <a href="https://e-hentai.org/g/1/abcdef1234/">first &amp; &lt;one&gt;</a>`, "女性：#萝莉", "x&lt;&amp;：#tag", "\n\n2. <a", "男性：#正太", "标签获取失败"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	visible := html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(got, ""))
	if n := len(utf16.Encode([]rune(visible))); n > 4096 {
		t.Fatalf("message is %d UTF-16 units", n)
	}
}

func TestSearchTagsUnavailableAndFailureDoNotDiscardResults(t *testing.T) {
	item := ehentai.SearchItem{Title: "gallery", URL: "https://e-hentai.org/g/1/abcdef1234/", Tags: []string{"female:lolicon"}}
	for _, resolver := range []interface {
		ResolveRef(context.Context, ehentai.Link) (ehentai.GalleryRef, error)
	}{&testSearchResolver{}, &taggedSearchResolver{fail: true}} {
		b := &Bot{resolver: resolver, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
		source := ehentai.SearchResult{Items: []ehentai.SearchItem{item}}
		page := searchPage(source, 0)
		failed := b.loadSearchTags(context.Background(), &page)
		text := searchTextWithTagStatus(ehentai.SearchOptions{}, page, failed)
		if !failed || !strings.Contains(text, "标签获取失败") || !strings.Contains(text, "gallery") || strings.Contains(text, "#萝莉") || len(source.Items[0].Tags) != 1 {
			t.Fatalf("failure must preserve result without stale tags: %s", text)
		}
	}
}
