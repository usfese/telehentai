package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const maxPagesUsage = "用法：/maxpages 或 /maxpages N（N 为非负整数，0 表示不限）。"

func isMaxPagesCommand(head string) bool {
	name, suffix, hasSuffix := strings.Cut(head, "@")
	return name == "/maxpages" && (!hasSuffix || suffix != "")
}

func (b *Bot) handleMaxPages(ctx context.Context, api *bot.Bot, msg *models.Message, args []string) {
	if len(args) > 1 {
		b.reply(ctx, api, msg, maxPagesUsage)
		return
	}
	if len(args) == 1 {
		for _, c := range args[0] {
			if c < '0' || c > '9' {
				b.reply(ctx, api, msg, maxPagesUsage)
				return
			}
		}
		n, err := strconv.Atoi(args[0])
		if err != nil {
			b.reply(ctx, api, msg, maxPagesUsage)
			return
		}
		if err := b.pipe.SetMaxImages(n); err != nil {
			b.logger.Error("保存下载页数上限失败", "err", err)
			b.reply(ctx, api, msg, "保存下载页数上限失败，请稍后重试。")
			return
		}
	}
	n := b.pipe.MaxImages()
	if n == 0 {
		b.reply(ctx, api, msg, "当前下载页数上限：不限（0）。")
		return
	}
	b.reply(ctx, api, msg, fmt.Sprintf("当前下载页数上限：%d 页。", n))
}
