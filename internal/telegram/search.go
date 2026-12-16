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
	"github.com/usfese/telehentai/internal/tags"
)

type searcher interface {
	Search(context.Context, ehentai.SearchOptions) (ehentai.SearchResult, error)
}

type searchTagger interface {
	SearchTags(context.Context, []ehentai.SearchItem) error
}

const searchTagsFailed = "\n\n标签获取失败，请稍后重试。"

var searchCategories = []string{"", "Doujinshi", "Manga", "Artist CG", "Game CG", "Western", "Non-H", "Image Set", "Cosplay", "Asian Porn", "Misc"}

const searchLifetime = time.Hour
const maxSearchSessions = 500
const searchPageSize = 5

type searchSession struct {
	mu             sync.Mutex
	userID, chatID int64
	messageID      int
	threadID       int
	mediaIDs       []int
	offset         int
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
	options := ehentai.SearchOptions{Query: tags.SearchQuery(query)}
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
	s := &searchSession{userID: msg.From.ID, chatID: msg.Chat.ID, threadID: msg.MessageThreadID, expires: time.Now().Add(searchLifetime), options: options, result: result}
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
	page := searchPage(result, 0)
	tagsFailed := b.loadSearchTags(ctx, &page)
	s.mediaIDs = b.sendSearchMedia(ctx, api, s.chatID, s.threadID, page)
	sent, err := api.SendMessage(ctx, &bot.SendMessageParams{
		ChatID: msg.Chat.ID, MessageThreadID: msg.MessageThreadID,
		Text: searchTextWithTagStatus(options, page, tagsFailed), ParseMode: models.ParseModeHTML,
		LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: new(true)},
		ReplyMarkup:        searchKeyboard(id, s.revision, options, page),
	})
	if err != nil {
		b.deleteSearchMedia(ctx, api, s.chatID, s.mediaIDs)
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
	options, result, offset := s.options, s.result, s.offset
	needsSearch := false
	switch parts[3] {
	case "p":
		if offset > 0 {
			offset -= searchPageSize
		} else if result.Prev != "" {
			options.Cursor = result.Prev
			needsSearch = true
			offset = -1 // Open the last local page of the preceding remote page.
		} else {
			return
		}
	case "n":
		if offset+searchPageSize < len(result.Items) {
			offset += searchPageSize
		} else if result.Next != "" {
			options.Cursor = result.Next
			needsSearch = true
			offset = 0
		} else {
			return
		}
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
		offset = 0
		needsSearch = true
	}
	if needsSearch {
		client, ok := b.resolver.(searcher)
		if !ok {
			return
		}
		var err error
		result, err = client.Search(ctx, options)
		if err != nil {
			b.logger.Warn("搜索画廊失败", "err", err)
			return
		}
		if offset < 0 {
			offset = 0
			if len(result.Items) > 0 {
				offset = (len(result.Items) - 1) / searchPageSize * searchPageSize
			}
		}
	}
	page := searchPage(result, offset)
	tagsFailed := b.loadSearchTags(ctx, &page)
	newMedia := b.sendSearchMedia(ctx, api, s.chatID, s.threadID, page)
	nextRevision := s.revision + 1
	_, err = api.EditMessageText(ctx, &bot.EditMessageTextParams{
		ChatID: s.chatID, MessageID: s.messageID, Text: searchTextWithTagStatus(options, page, tagsFailed),
		ParseMode: models.ParseModeHTML, LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: new(true)},
		ReplyMarkup: searchKeyboard(parts[1], nextRevision, options, page),
	})
	if err != nil {
		b.deleteSearchMedia(ctx, api, s.chatID, newMedia)
		b.logger.Warn("更新搜索结果失败", "err", err)
		return
	}
	b.deleteSearchMedia(ctx, api, s.chatID, s.mediaIDs)
	s.options, s.result, s.offset, s.mediaIDs, s.revision = options, result, offset, newMedia, nextRevision
}

func (b *Bot) loadSearchTags(ctx context.Context, page *ehentai.SearchResult) bool {
	if len(page.Items) == 0 {
		return false
	}
	// Keep fetched or partially fetched tags out of the stored search result.
	page.Items = append([]ehentai.SearchItem(nil), page.Items...)
	for i := range page.Items {
		page.Items[i].Tags = nil
	}
	client, ok := b.resolver.(searchTagger)
	if !ok {
		return true
	}
	if err := client.SearchTags(ctx, page.Items); err != nil {
		b.logger.Warn("获取搜索标签失败", "err", err)
		for i := range page.Items {
			page.Items[i].Tags = nil
		}
		return true
	}
	return false
}

func searchTextWithTagStatus(options ehentai.SearchOptions, result ehentai.SearchResult, failed bool) string {
	text := searchText(options, result)
	if failed {
		text += searchTagsFailed
	}
	return text
}

// searchPage exposes local page boundaries as well as the remote cursors.
func searchPage(result ehentai.SearchResult, offset int) ehentai.SearchResult {
	end := offset + searchPageSize
	if end > len(result.Items) {
		end = len(result.Items)
	}
	page := ehentai.SearchResult{Items: result.Items[offset:end], Prev: result.Prev, Next: result.Next}
	if offset > 0 {
		page.Prev = "local"
	}
	if end < len(result.Items) {
		page.Next = "local"
	}
	return page
}

// The control message always contains all links, even when Telegram cannot fetch
// one or more thumbnails. A failed album is retried one photo at a time.
func (b *Bot) sendSearchMedia(ctx context.Context, api *bot.Bot, chatID int64, threadID int, page ehentai.SearchResult) []int {
	var media []models.InputMedia
	for _, item := range page.Items {
		if item.Thumb == "" || len(item.URL) > 300 {
			continue
		}
		if _, err := ehentai.ParseLink(item.URL); err != nil {
			continue
		}
		title := truncate(item.Title, 100)
		if title == "" {
			title = item.URL
		}
		media = append(media, &models.InputMediaPhoto{Media: item.Thumb, Caption: `<a href="` + html.EscapeString(item.URL) + `">` + html.EscapeString(title) + `</a>`, ParseMode: models.ParseModeHTML})
	}
	var ids []int
	if len(media) >= 2 {
		messages, err := api.SendMediaGroup(ctx, &bot.SendMediaGroupParams{ChatID: chatID, MessageThreadID: threadID, Media: media})
		if err == nil {
			for _, message := range messages {
				ids = append(ids, message.ID)
			}
			return ids
		}
	}
	for _, entry := range media {
		photo := entry.(*models.InputMediaPhoto)
		message, err := api.SendPhoto(ctx, &bot.SendPhotoParams{ChatID: chatID, MessageThreadID: threadID, Photo: &models.InputFileString{Data: photo.Media}, Caption: photo.Caption, ParseMode: photo.ParseMode})
		if err == nil {
			ids = append(ids, message.ID)
		}
	}
	return ids
}

func (b *Bot) deleteSearchMedia(ctx context.Context, api *bot.Bot, chatID int64, ids []int) {
	for _, id := range ids {
		if _, err := api.DeleteMessage(ctx, &bot.DeleteMessageParams{ChatID: chatID, MessageID: id}); err != nil {
			b.logger.Warn("删除旧搜索图片失败", "err", err)
		}
	}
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
	query := truncate(options.Query, 500)
	category = truncate(category, 30)
	text := "搜索：" + html.EscapeString(query) + "\n类别：" + html.EscapeString(category)
	units := func(s string) int { return len(utf16.Encode([]rune(s))) }
	count := units("搜索：" + query + "\n类别：" + category)
	type entry struct {
		line string
		tags []string
	}
	var entries []entry
	omitted := false
	// Reserve space for all gallery links before allocating any to tags.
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
		itemCategory := truncate(item.Category, 30)
		prefix := fmt.Sprintf("\n\n%d. ", len(entries)+1)
		line := prefix + `<a href="` + html.EscapeString(item.URL) + `">` + html.EscapeString(title) + `</a>`
		visible := prefix + title
		if itemCategory != "" {
			line += " [" + html.EscapeString(itemCategory) + "]"
			visible += " [" + itemCategory + "]"
		}
		if count+units(visible) > 3900 {
			omitted = true
			break
		}
		count += units(visible)
		entries = append(entries, entry{line: line, tags: item.Tags})
	}
	if len(entries) == 0 {
		return text + "\n没有找到画廊。"
	}
	for _, item := range entries {
		text += item.line
		for _, line := range tagLines(item.tags) {
			if count+1+units(line) > 3900 {
				continue
			}
			text += "\n" + html.EscapeString(line)
			count += 1 + units(line)
		}
	}
	if omitted {
		text += "\n（部分结果未显示）"
	}
	return text
}
