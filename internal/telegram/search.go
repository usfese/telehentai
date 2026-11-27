package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/usfese/telehentai/internal/ehentai"
)

type searcher interface {
	Search(context.Context, ehentai.SearchOptions) (ehentai.SearchResult, error)
}

var searchCategories = []string{"", "Doujinshi", "Manga", "Artist CG", "Game CG", "Western", "Non-H", "Image Set", "Cosplay", "Asian Porn", "Misc"}

const searchLifetime = time.Hour
const maxSearchSessions = 500

type searchSession struct {
	mu             sync.Mutex
	userID, chatID int64
	messageID      int
	expires        time.Time
	revision       uint64
	options        ehentai.SearchOptions
	result         ehentai.SearchResult
}

func isSearchCommand(head string) bool {
	name, suffix, hasSuffix := strings.Cut(head, "@")
	return name == "/search" && (!hasSuffix || suffix != "")
}

func (b *Bot) startSearch(ctx context.Context, api *bot.Bot, msg *models.Message, query string) {
	if query == "" {
		b.reply(ctx, api, msg, "用法：/search 关键词或标签")
		return
	}
	if len([]rune(query)) > 500 {
		b.reply(ctx, api, msg, "搜索内容过长，请缩短后重试。")
		return
	}
	client, ok := b.resolver.(searcher)
	if !ok {
		b.reply(ctx, api, msg, "搜索暂不可用。")
		return
	}
	options := ehentai.SearchOptions{Query: query}
	result, err := client.Search(ctx, options)
	if err != nil {
		b.logger.Warn("搜索画廊失败", "err", err)
		b.reply(ctx, api, msg, "搜索失败，请稍后重试。")
		return
	}
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		b.logger.Error("创建搜索会话失败", "err", err)
		b.reply(ctx, api, msg, "搜索暂不可用，请稍后重试。")
		return
	}
	id := hex.EncodeToString(random[:])
	s := &searchSession{userID: msg.From.ID, chatID: msg.Chat.ID, expires: time.Now().Add(searchLifetime), options: options, result: result}
	// Hold the session lock until the message ID is known, so an immediate callback cannot race setup.
	s.mu.Lock()
	b.searchMu.Lock()
	if b.searches == nil {
		b.searches = make(map[string]*searchSession)
	}
	now := time.Now()
	for key, session := range b.searches {
		if now.After(session.expires) {
			delete(b.searches, key)
		}
	}
	if len(b.searches) >= maxSearchSessions {
		b.searchMu.Unlock()
		s.mu.Unlock()
		b.reply(ctx, api, msg, busyText)
		return
	}
	b.searches[id] = s
	b.searchMu.Unlock()
	sent, err := api.SendMessage(ctx, &bot.SendMessageParams{
		ChatID: msg.Chat.ID, MessageThreadID: msg.MessageThreadID,
		Text: searchText(options, result), ParseMode: models.ParseModeHTML,
		LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: new(true)},
		ReplyMarkup:        searchKeyboard(id, s.revision, options, result),
	})
	if err != nil {
		b.searchMu.Lock()
		delete(b.searches, id)
		b.searchMu.Unlock()
		s.mu.Unlock()
		b.logger.Error("发送搜索结果失败", "err", err)
		return
	}
	s.messageID = sent.ID
	s.mu.Unlock()
}

func (b *Bot) handleSearchCallback(ctx context.Context, api *bot.Bot, q *models.CallbackQuery) {
	// Always acknowledge callbacks, including expired and unauthorized ones.
	_, _ = api.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{CallbackQueryID: q.ID})
	if q.From.IsBot || !b.authorized(q.From.ID) || q.Message.Message == nil {
		return
	}
	parts := strings.Split(q.Data, ":")
	if len(parts) != 4 || parts[0] != "s" || len(parts[1]) != 24 {
		return
	}
	revision, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil {
		return
	}
	b.searchMu.Lock()
	s := b.searches[parts[1]]
	b.searchMu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	msg := q.Message.Message
	if time.Now().After(s.expires) || s.userID != q.From.ID || s.chatID != msg.Chat.ID || s.messageID != msg.ID || revision != s.revision {
		return
	}
	options := s.options
	switch parts[3] {
	case "p":
		options.Cursor = s.result.Prev
	case "n":
		options.Cursor = s.result.Next
	default:
		if !strings.HasPrefix(parts[3], "c") {
			return
		}
		index, err := strconv.Atoi(strings.TrimPrefix(parts[3], "c"))
		if err != nil || index < 0 || index >= len(searchCategories) {
			return
		}
		options.Category = searchCategories[index]
		options.Cursor = ""
	}
	if (parts[3] == "p" || parts[3] == "n") && options.Cursor == "" {
		return
	}
	client, ok := b.resolver.(searcher)
	if !ok {
		return
	}
	result, err := client.Search(ctx, options)
	if err != nil {
		b.logger.Warn("搜索画廊失败", "err", err)
		return
	}
	nextRevision := s.revision + 1
	_, err = api.EditMessageText(ctx, &bot.EditMessageTextParams{
		ChatID: s.chatID, MessageID: s.messageID, Text: searchText(options, result),
		ParseMode: models.ParseModeHTML, LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: new(true)},
		ReplyMarkup: searchKeyboard(parts[1], nextRevision, options, result),
	})
	if err != nil {
		b.logger.Warn("更新搜索结果失败", "err", err)
		return
	}
	s.options, s.result, s.revision = options, result, nextRevision
}

func searchKeyboard(id string, revision uint64, options ehentai.SearchOptions, result ehentai.SearchResult) *models.InlineKeyboardMarkup {
	data := func(action string) string { return fmt.Sprintf("s:%s:%d:%s", id, revision, action) }
	var rows [][]models.InlineKeyboardButton
	var pages []models.InlineKeyboardButton
	if result.Prev != "" {
		pages = append(pages, models.InlineKeyboardButton{Text: "上一页", CallbackData: data("p")})
	}
	if result.Next != "" {
		pages = append(pages, models.InlineKeyboardButton{Text: "下一页", CallbackData: data("n")})
	}
	if len(pages) > 0 {
		rows = append(rows, pages)
	}
	for i, category := range searchCategories {
		label := category
		if label == "" {
			label = "全部"
		}
		if category == options.Category {
			label = "✓ " + label
		}
		if i%3 == 0 {
			rows = append(rows, nil)
		}
		rows[len(rows)-1] = append(rows[len(rows)-1], models.InlineKeyboardButton{Text: label, CallbackData: data("c" + strconv.Itoa(i))})
	}
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func searchText(options ehentai.SearchOptions, result ehentai.SearchResult) string {
	category := options.Category
	if category == "" {
		category = "全部"
	}
	text := "搜索：" + html.EscapeString(options.Query) + "\n类别：" + html.EscapeString(category)
	count := len(utf16.Encode([]rune("搜索：" + options.Query + "\n类别：" + category)))
	shown := 0
	for _, item := range result.Items {
		if len(item.URL) > 300 {
			continue
		}
		if _, err := ehentai.ParseLink(item.URL); err != nil {
			continue
		}
		title := truncate(item.Title, 100)
		if title == "" {
			title = item.URL
		}
		line := "\n<a href=\"" + html.EscapeString(item.URL) + "\">" + html.EscapeString(title) + "</a>"
		if item.Category != "" {
			line += " [" + html.EscapeString(truncate(item.Category, 30)) + "]"
		}
		units := len(utf16.Encode([]rune(title))) + len(utf16.Encode([]rune(truncate(item.Category, 30)))) + 4
		if count+units > 3900 {
			text += "\n（部分结果未显示）"
			break
		}
		text += line
		count += units
		shown++
	}
	if shown == 0 {
		text += "\n没有找到画廊。"
	}
	return text
}
