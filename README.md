# telehentai

把 e-hentai / exhentai 画廊变成 telegra.ph 图集：Telegram 里发链接，机器人下载整本画廊、托管到自己对外暴露的 HTTPS 图片服务器，并按顺序发布为 telegra.ph 文章。


## 功能

- Telegram 长轮询（无需公网回调），支持私聊、群组与超级群话题
- 整本下载 EH 画廊：并发解析/下载、断点续传、按域名分别限速
- 自建 HTTPS 图床：内置 autocert，或交给 Caddy/Nginx 反向代理
- 按体积预算分页发布 telegra.ph，多页自动补「上一部分/下一部分」
- 标签中文翻译（EhTagTranslation），按命名空间分行，消息里每个标签带 `#`
- Telegram 中使用 `/search 关键词` 搜索 E-Hentai 标题或标签，结果支持翻页和按画廊类别筛选
- 页数上限保护：超过 `pipeline.max_images` 不下载，只回标题、封面与源链接
- Docker、systemd、GitHub Actions 部署

## 为什么需要自建图床

Telegraph 的**新媒体上传接口已于 2024-09-06 被官方关闭**（Durov 公告），`telegra.ph/upload` 对合法 JPEG/PNG 也返回 `400 Unknown error`。telegra.ph 仍然接受**外部图片 URL**，并会渲染为 `<img src="...">`。

所以本项目的做法是：

1. 图片保存在本地 `data/`，由内置图床以稳定 URL（`/i/<gid>/<页码>.<ext>`）提供；
2. 只用 telegra.ph 的 `createPage` / `editPage` 存文字与图片外链。

这带来三个硬约束：

| 约束 | 原因 | 项目中的处理 |
|---|---|---|
| 图床必须 HTTPS（`run` 模式） | telegra.ph 是 HTTPS 页面，浏览器会拦截/升级 `http://` 图片 | 配置校验拒绝非回环地址的 http；内置 autocert 或反代二选一 |
| 原图需要登录 Cookie | `/fullimg/...` 在无 Cookie 时 302 到 `bounce_login.php` | 自动回退 `img#img` 的重采样图，并在结果中提示 |
| 单页内容有体积上限 | 实测 500 个图片节点（58.6 KB）成功，600 个（70.3 KB）返回 `CONTENT_TOO_BIG` | 每页预算 48 KiB，超限按 0.6 倍回退重试 |

## 快速开始

```bash
# 1. 依赖：Go 1.26+（golang.org/x/net v0.62 的 go 指令要求）
cp config.example.yaml config.yaml

# 2. 至少填写：
#    telegram.token               @BotFather 给的 token
#    telegram.allowed_user_ids    允许使用机器人的 Telegram 用户 ID
#    ehentai.cookie               E-Hentai 登录 Cookie（想要原图时必填）
#    image_server.public_base_url 图床公网地址，例如 https://img.example.com

# 3. 启动（图床 + 机器人）
go run ./cmd/telehentai run
```

然后在 Telegram 里给机器人发画廊链接，例如
`https://e-hentai.org/g/4310985/ad9552b3e4/`，机器人会回复进度，最终给出 telegra.ph 链接。
启动时会自动注册 `/start`、`/help`、`/search` 和 `/maxpages` 命令。发送 `/search 关键词` 搜索远程 E-Hentai 画廊；中文标签会尝试反向匹配标签数据库，默认使用女性标签，例如 `/search 萝莉`。也可使用站点支持的标签语法（如 `female:lolicon`）。结果按小页显示编号、标题和标签，并尽可能附上封面；用结果下方的按钮翻页或筛选类别。

配置在 `telegram.allowed_user_ids` 中的用户可以私聊机器人，发送 `/maxpages` 查看画廊下载页数上限，或发送 `/maxpages 300` 修改上限；`/maxpages 0` 取消此项上限。设置保存在数据目录中，重启后继续生效；未设置时使用 `pipeline.max_images`。即使启用了 `allow_all_users`，也只有白名单用户可以修改。E-Hentai 客户端的 `ehentai.max_pages` 安全限制仍然适用。

敏感字段也可以用环境变量提供：`TELEHENTAI_TELEGRAM_TOKEN`、`TELEHENTAI_EHENTAI_COOKIE`、`TELEHENTAI_TELEGRAPH_ACCESS_TOKEN`、`TELEHENTAI_TELEGRAM_ALLOWED_USER_IDS`（逗号分隔）。环境变量只在对应配置为空时生效。

### 命令行

```bash
telehentai run          [--config PATH]                      # 图床 + Telegram 机器人
telehentai fetch        [--config PATH] [--data-dir DIR] [--limit N] <链接>
telehentai publish      [--config PATH] [--data-dir DIR] [--image-base-url URL] [--limit N] <gid|链接>
telehentai serve-images [--config PATH] [--listen ADDR] [--data-dir DIR]
telehentai version
```

注意：flag 必须写在位置参数之前（标准库 `flag` 的解析规则）。

`fetch` + `serve-images` + `publish` 三个子命令可以在**没有 Telegram token、没有 Cookie** 的情况下完成一次端到端冒烟：

```bash
telehentai fetch --limit 3 --data-dir /tmp/thdata "https://e-hentai.org/g/4310985/ad9552b3e4/"
telehentai serve-images --data-dir /tmp/thdata --listen 127.0.0.1:18088 &
telehentai publish --data-dir /tmp/thdata --image-base-url http://127.0.0.1:18088 4310985
```

## Docker

```bash
docker build -t telehentai .

docker run -d --name telehentai \
  -p 443:443 -p 80:80 \
  -v "$PWD/config.yaml:/config/config.yaml:ro" \
  -v "$PWD/data:/data" \
  telehentai
```

镜像里 `ENTRYPOINT` 固定为 `run --config /config/config.yaml`。要跑其他子命令，覆盖 entrypoint，例如
`docker run --rm -v "$PWD/data:/data" telehentai fetch --data-dir /data <链接>`。

## 部署到服务器（systemd）

以 Ubuntu + Caddy 为例：二进制放 `/opt/telehentai`，配置放 `/etc/telehentai/config.yaml`，数据放 `/var/lib/telehentai`。

```bash
# 1. 构建（也可以在 CI 中完成）
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o telehentai ./cmd/telehentai

# 2. 创建用户、目录，安装二进制与配置
sudo useradd --system --home-dir /var/lib/telehentai --create-home --shell /usr/sbin/nologin telehentai
sudo install -d -m 0755 /opt/telehentai /etc/telehentai
sudo install -m 0755 telehentai /opt/telehentai/telehentai
sudo install -m 0640 -o root -g telehentai config.yaml /etc/telehentai/config.yaml
```

systemd 单元 `/etc/systemd/system/telehentai.service`：

```ini
[Unit]
Description=telehentai
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=telehentai
Group=telehentai
WorkingDirectory=/var/lib/telehentai
ExecStart=/opt/telehentai/telehentai run --config /etc/telehentai/config.yaml
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/telehentai

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now telehentai
sudo journalctl -u telehentai -f
```

配置至少包含：

```yaml
image_server:
  listen: "127.0.0.1:8088"          # 由反向代理转发时只监听本机
  public_base_url: "https://img.example.com"
  tls:
    mode: off                       # TLS 交给反向代理；用 autocert 时改为 autocert 并监听 443
```

验证：

```bash
curl -s http://127.0.0.1:8088/healthz        # ok
curl -s https://img.example.com/healthz      # ok（反代配置正确后）
```

## 部署 HTTPS

### 方式一：内置 autocert（推荐）

```yaml
image_server:
  listen: ":8088"            # autocert 模式下忽略，固定监听 :443
  public_base_url: "https://img.example.com"
  tls:
    mode: autocert
    domain: "img.example.com"   # 必须与 public_base_url 的 host 一致
    email: "you@example.com"
    cache_dir: "./data/autocert"
    http_listen: ":80"
```

需要 80/443 可达、域名已解析到本机。证书缓存在 `data/autocert`，重启不会重复申请。

### 方式二：反向代理终止 TLS

```yaml
image_server:
  listen: "127.0.0.1:8088"
  public_base_url: "https://img.example.com"
  tls:
    mode: off
```

Caddyfile 示例：

```
img.example.com {
    reverse_proxy 127.0.0.1:8088
}
```

Nginx 示例（同一台机器 443 已被别的服务占用时，用 `server_name` 做 SNI 分流即可）：

```nginx
server {
    listen 80;
    server_name img.example.com;
    location /.well-known/acme-challenge/ { root /var/www/certbot; }
    location / { return 301 https://$host$request_uri; }
}

server {
    listen 443 ssl;
    server_name img.example.com;

    ssl_certificate     /etc/letsencrypt/live/img.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/img.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8088;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

对应配置：`image_server.listen: "127.0.0.1:8088"`、`tls.mode: off`、`public_base_url: "https://img.example.com"`。证书可用 `certbot --nginx -d img.example.com` 申请。

### DNS 与端口

1. 在 DNS 服务商添加 `img.example.com` 的 **A（IPv4）/ AAAA（IPv6）记录**，指向与另一个子域名相同的服务器 IP。子域名互不影响，靠 HTTP `Host`/TLS SNI 分流。
2. 确认解析生效：`dig +short img.example.com`。
3. 放行防火墙的 80、443；`listen` 建议绑定 `127.0.0.1`，不要直接暴露 8088。
4. 反向代理存在时**不要**同时开 `tls.mode: autocert`——autocert 会独占 443，和已有服务冲突；`off` + Nginx/Caddy 才是正确组合。

`public_base_url` 仍然是 HTTPS，校验只检查它是不是绝对 URL 以及协议组合是否合理。

## CI/CD

推送 `main` 触发 GitHub Actions：`go vet` / `go test` / `go build` 通过后，构建 linux/amd64 静态二进制并经 SSH 部署到 VPS。

部署步骤（`deploy` job）：

1. 上传二进制到 `/tmp`；
2. 原子替换 `/opt/telehentai/telehentai`，上一版保留为 `telehentai.prev`；
3. 重启 `telehentai.service`；
4. 轮询 `http://127.0.0.1:8088/healthz` 最多 15 秒；
5. 健康检查失败则用 `.prev` 回滚并让 job 失败。

仓库 Secrets（Settings → Secrets and variables → Actions）：

| Secret | 说明 |
|---|---|
| `DEPLOY_HOST` | 服务器 IP |
| `DEPLOY_USER` | SSH 用户（需免密 sudo） |
| `DEPLOY_PORT` | SSH 端口 |
| `DEPLOY_SSH_KEY` | 部署私钥，对应公钥写入服务器 `authorized_keys` |

服务器上的 `/etc/telehentai/config.yaml` 含 bot token 与 Cookie，CI 不覆盖它；改配置仍需手动。

## 速度与画质

| 配置 | 效果 | 实测（同画廊 2 页） |
|---|---|---|
| `prefer_original: true` | 原图，PNG 常见 3–20 MB | 34.7s / 4.22 MB |
| `prefer_original: false` | H@H 重采样图，约 1280px WebP/JPEG | 10.5s / 0.58 MB |

`bandwidth_kib_per_sec` 默认 512（服务器上设为 2048）；`request_interval` 建议不低于 200ms。`pipeline.download_concurrency`（默认 4）让单本画廊并发解析与下载，`/s/` 页面仍受 `request_interval` 节流，H@H CDN 只受总带宽限制。

服务器实测：22 页画廊约 **9.4 秒**（`prefer_original: false`、`request_interval: 200ms`、并发 4，5.6 MB）。瓶颈仍是站点请求延迟与 CDN；把并发提到 8 或取消带宽限制提升有限。

## 群组使用

- 把机器人加入群。Telegram 默认隐私模式会让它收不到普通消息：在 BotFather 用 `/setprivacy` 关闭后，需把机器人移出群再重新加入（或直接把机器人设为管理员）。
- 机器人只响应两类消息：**整条消息就是一个** E-Hentai / ExHentai 画廊链接，以及 `/start`、`/help`（群里可写 `/start@botname`）。带其他文字的链接、聊天、图片、贴纸、其他命令一律静默忽略。
- 群里只有 `telegram.allowed_user_ids` 中的用户发的链接会被处理；未授权用户在群里静默忽略，私聊才会收到无权限提示。
- 超级群的话题（Forum Topic）里调用时，进度、结果和封面都会回复到**同一话题**，不会跑到 General。

## 常见故障

| 现象 | 原因 | 处理 |
|---|---|---|
| `/start` 无响应或日志报 401 | token 错误 | 检查 `telegram.token` |
| 用户收到「抱歉，你暂时没有使用权限。」 | 白名单未包含该用户 | 日志里有 `user_id`，加入 `allowed_user_ids` 或临时 `allow_all_users: true` |
| 回复「需要有效的 E-Hentai Cookie」 | 未登录访问 `/fullimg` 或画廊被重定向到登录页 | 配置 `ehentai.cookie`（见 [docs/config.md](docs/config.md)） |
| 结果提示「已使用重采样图」 | 无 Cookie 或原图节点已失效 | 属预期降级；配置 Cookie 可获得原图 |
| 结果提示「站点拒绝访问」 | 触发风控/地区限制 | 调低 `bandwidth_kib_per_sec`、增大 `request_interval`，或配置代理 |
| 结果提示「被站点限流」 | 429 且重试用尽 | 稍后重试 |
| telegra.ph 页面图片打不开 | `public_base_url` 不是公网可达，或浏览器拒绝 http 图片 | 用浏览器直接访问 `https://<public_base_url>/healthz` 排查 |
| 发布报 `CONTENT_TOO_BIG` 且预算已降到 4096 | Telegraph 结构性限制变化 | 调小 `telegraph.max_content_bytes` 并检查内容构建逻辑 |
| exhentai 链接失败 | 表里站需要有效 Cookie（igneous） | 配置 exhentai 的 Cookie |
| 日志出现「图床公网地址不可达」 | 自检请求失败（DNS/反代/防火墙） | 修好公网访问；该告警不阻塞启动 |
| `public_base_url: https://localhost` + `tls.mode: off` | 本进程只在 `listen`（默认 `:8088`）上提供明文 HTTP，443 上没有服务 | 要么用 autocert，要么让反向代理把 `https://localhost` 转到 `127.0.0.1:8088`；否则 Telegraph 页面图片打不开 |
| 失败提示「画廊不存在、已删除或 token 无效」 | 站点返回 `Key missing, or incorrect key provided.` 或 `This gallery is not available.` | 重新复制完整画廊链接（含 token）再试 |
| 失败提示「需要有效的 E-Hentai Cookie」 | 站点返回 `You must be logged in`、Sad Panda 页，或 exhentai 返回 200 空响应 | 配置/更新 `ehentai.cookie`；exhentai 的 Cookie 必须包含 `igneous` |
| 失败提示「站点拒绝访问」并提到 Offensive | 画廊被标记为 Offensive，站点返回警告页 | 程序已自动附加 `nw=1` 跳过警告；仍失败说明当前 Cookie 不被接受 |
| 失败提示「页面解析失败…（文本片段：…）」 | 站点返回了未知结构或未知错误页 | 按括号内的站点原文判断；若为站点改版请更新解析器与 fixture |

## 已知限制

- 一条消息只处理一个链接；`/s/` 单页链接会被解析成整本画廊。
- 不做 `/archiver.php` 打包下载（需要 GP 点数，不可靠）。
- 不自动清理磁盘：Telegraph 页面长期有效，删除本地图片会让页面图片失效。
- 下载失败的页会被跳过并汇报数量；重新发送同一链接会增量补全。
- 外部依赖：telegra.ph 对 `img` 外链的策略可能变化（目前接受任意 URL）。

## 标签翻译

文章末尾的标签会使用 [EhTagTranslation/Database](https://github.com/EhTagTranslation/Database) 的数据翻译成中文（如 `female:lolicon` → `女性：萝莉`），并按命名空间分行展示：女性、男性、混合、语言、原作、角色、团队、艺术家、Coser、地点、其他。数据库随二进制内嵌，运行时不联网。更新数据：

```bash
python3 scripts/update_tags.py
```

数据库以 CC BY-NC-SA 3.0 协议提供（非商业、署名、相同方式共享），派生数据说明见 `internal/tags/data/README.md`，许可全文见 `internal/tags/data/LICENSE.md`。

## 合规提示

请只在你有权访问、存储与分享的内容上使用本工具，并遵守 E-Hentai/ExHentai 的服务条款与当地法律。自建图床会把图片公网暴露，请自行评估版权与内容风险；`robots.txt` 默认 `Disallow: /` 只是阻止搜索引擎抓取，不构成任何保护。

## 许可证

| 内容 | 许可证 |
|---|---|
| 源代码 | MIT，全文见 [LICENSE](LICENSE) |
| 标签翻译数据 `internal/tags/data/tags.json` | CC BY-NC-SA 3.0，全文见 [internal/tags/data/LICENSE.md](internal/tags/data/LICENSE.md) |
| 测试 HTML `internal/ehentai/testdata/` | 合成数据，不含任何站点真实内容 |

标签数据来自 [EhTagTranslation/Database](https://github.com/EhTagTranslation/Database)（版本见 `tags.json` 的 `version` 字段）：

- 必须保留署名与来源链接；
- **不得用于商业目的**（广告、付费功能、收费部署等）；
- 修改或派生的标签映射必须继续以 CC BY-NC-SA 3.0 发布。

MIT 只覆盖代码，不覆盖标签数据。完整声明见 [NOTICE](NOTICE)。

## 文档

- [docs/architecture.md](docs/architecture.md)：组件、时序、状态机、并发与磁盘布局
- [docs/modules.md](docs/modules.md)：各包职责与接口
- [docs/decisions.md](docs/decisions.md)：架构决策记录（ADR）
- [docs/config.md](docs/config.md)：全部配置字段与 Cookie 获取方法
- [docs/development.md](docs/development.md)：目录结构、Make 目标、fixture 更新、调试方法
