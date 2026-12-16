// Package telegram 实现 Telegram 机器人：授权、链接解析、进度与结果回执。
package telegram

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/usfese/telehentai/internal/ehentai"
	"github.com/usfese/telehentai/internal/pipeline"
)

// Resolver 把单页链接补全为画廊引用；*ehentai.Client 满足该接口。
type Resolver interface {
	ResolveRef(context.Context, ehentai.Link) (ehentai.GalleryRef, error)
}

// Config 是机器人配置。
type Config struct {
	Token            string
	AllowedUserIDs   map[int64]struct{}
	AllowAllUsers    bool
	ProgressInterval time.Duration
}

// Bot 把 Telegram 更新接到流水线。
type Bot struct {
	api      *bot.Bot
	cfg      Config
	pipe     *pipeline.Pipeline
	resolver Resolver
	logger   *slog.Logger
	searchMu sync.Mutex
	searches map[string]*searchSession
}

// New 构造机器人；token 为空时报错。
func New(cfg Config, pipe *pipeline.Pipeline, resolver Resolver, logger *slog.Logger) (*Bot, error) {
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, errors.New("telegram: token 不能为空")
	}
	if logger == nil {
		logger = slog.Default()
	}
	b := &Bot{cfg: cfg, pipe: pipe, resolver: resolver, logger: logger}

	api, err := bot.New(cfg.Token,
		bot.WithDefaultHandler(func(ctx context.Context, api *bot.Bot, update *models.Update) {
			b.handle(ctx, api, update)
		}),
		bot.WithErrorsHandler(func(err error) {
			b.logger.Error("Telegram 请求错误", "err", err)
		}),
	)
	if err != nil {
		return nil, err
	}
	b.api = api
	return b, nil
}

// Run 阻塞地开始长轮询，直到 ctx 取消。
func (b *Bot) Run(ctx context.Context) error {
	b.registerCommands(ctx)
	b.logger.Info("Telegram 机器人启动（长轮询）")
	b.api.Start(ctx)
	return nil
}

// registerCommands 注册命令菜单，让 /start、/help 出现在 Telegram 的输入提示里。
// 失败只告警：命令仍可通过手输触发，不应因此阻塞机器人。
func (b *Bot) registerCommands(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := b.api.SetMyCommands(ctx, &bot.SetMyCommandsParams{
		Commands: []models.BotCommand{
			{Command: "start", Description: "开始使用"},
			{Command: "help", Description: "查看使用说明"},
			{Command: "search", Description: "搜索画廊标题或标签"},
			{Command: "maxpages", Description: "查询或设置下载页数上限（管理员私聊）"},
		},
	})
	if err != nil {
		b.logger.Warn("注册命令菜单失败", "err", err)
	}
}
