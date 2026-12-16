package telegram

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/usfese/telehentai/internal/pipeline"
)

type testMaxPagesStore struct {
	value  int
	saved  bool
	err    error
	writes int
}

func (s *testMaxPagesStore) LoadMaxImages() (int, error) {
	if !s.saved {
		return 0, os.ErrNotExist
	}
	return s.value, nil
}

func (s *testMaxPagesStore) SaveMaxImages(n int) error {
	s.writes++
	if s.err != nil {
		return s.err
	}
	s.value, s.saved = n, true
	return nil
}

func TestMaxPagesCommand(t *testing.T) {
	store := &testMaxPagesStore{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pipe, err := pipeline.NewWithMaxImagesStore(pipeline.Config{MaxImages: 12}, nil, nil, nil, store, logger)
	if err != nil {
		t.Fatal(err)
	}
	var replies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		replies = append(replies, r.FormValue("text"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":1,"type":"private"}}}`)
	}))
	defer server.Close()
	api, err := bot.New("token", bot.WithSkipGetMe(), bot.WithServerURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	b := &Bot{cfg: Config{AllowedUserIDs: map[int64]struct{}{1: {}}, AllowAllUsers: true}, pipe: pipe, logger: logger}
	send := func(user int64, chat models.ChatType, text string) string {
		t.Helper()
		replies = nil
		b.handle(context.Background(), api, &models.Update{Message: &models.Message{
			From: &models.User{ID: user}, Chat: models.Chat{ID: 1, Type: chat}, Text: text,
		}})
		if len(replies) > 1 {
			t.Fatalf("%q: got multiple replies: %v", text, replies)
		}
		if len(replies) == 0 {
			return ""
		}
		return replies[0]
	}
	if got := send(2, models.ChatTypePrivate, "/maxpages 9"); got != noAccessText {
		t.Fatalf("non-admin reply = %q", got)
	}
	if got := send(1, models.ChatTypeGroup, "/maxpages 9"); got != "" {
		t.Fatalf("group reply = %q", got)
	}
	if store.writes != 0 || pipe.MaxImages() != 12 {
		t.Fatal("unauthorized command changed the limit")
	}
	if got := send(1, models.ChatTypePrivate, "/maxpages"); !strings.Contains(got, "12") || store.writes != 0 {
		t.Fatalf("query reply = %q, writes = %d", got, store.writes)
	}
	for _, input := range []string{"-1", "+1", "1.0", "abc", "999999999999999999999999999999999", "1 2"} {
		if got := send(1, models.ChatTypePrivate, "/maxpages "+input); got != maxPagesUsage {
			t.Errorf("input %q: reply = %q", input, got)
		}
	}
	if store.writes != 0 || pipe.MaxImages() != 12 {
		t.Fatal("invalid command changed the limit")
	}
	maxInt := int(^uint(0) >> 1)
	for _, tc := range []struct {
		input, reply string
		want         int
	}{
		{"/maxpages@bot 25", "25", 25},
		{"/maxpages 0", "不限", 0},
		{"/maxpages " + strconv.Itoa(maxInt), strconv.Itoa(maxInt), maxInt},
	} {
		got := send(1, models.ChatTypePrivate, tc.input)
		if !strings.Contains(got, tc.reply) || pipe.MaxImages() != tc.want || store.value != tc.want {
			t.Errorf("%s: reply %q, current %d, saved %d", tc.input, got, pipe.MaxImages(), store.value)
		}
	}
	store.err = errors.New("write failed")
	got := send(1, models.ChatTypePrivate, "/maxpages 5")
	if !strings.Contains(got, "失败") || pipe.MaxImages() != maxInt || store.value != maxInt {
		t.Fatalf("failed save: reply %q, current %d, saved %d", got, pipe.MaxImages(), store.value)
	}
	if got := send(1, models.ChatTypePrivate, "/maxpages"); !strings.Contains(got, strconv.Itoa(maxInt)) {
		t.Fatalf("query after failed save = %q", got)
	}
}

func TestIsMaxPagesCommand(t *testing.T) {
	for input, want := range map[string]bool{
		"/maxpages": true, "/maxpages@bot": true, "/maxpages@": false,
		"/maxpagesmore": false, "/help": false,
	} {
		if got := isMaxPagesCommand(input); got != want {
			t.Errorf("isMaxPagesCommand(%q) = %v, want %v", input, got, want)
		}
	}
}
