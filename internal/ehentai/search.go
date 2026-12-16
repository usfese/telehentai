package ehentai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// SearchOptions 指定搜索词、类别和站点分页游标。空类别表示全部类别。
type SearchOptions struct {
	Query    string
	Category string
	Cursor   string
}

// SearchItem 是搜索结果中可直接打开的画廊。
type SearchItem struct {
	Title    string
	URL      string
	Category string
	Thumb    string
	Tags     []string
}

// SearchResult 包含当前页及可用于下一次搜索的游标。
type SearchResult struct {
	Items []SearchItem
	Next  string
	Prev  string
}

var searchCategoryBits = map[string]int{
	"Misc": 1, "Doujinshi": 2, "Manga": 4, "Artist CG": 8,
	"Game CG": 16, "Image Set": 32, "Cosplay": 64,
	"Asian Porn": 128, "Non-H": 256, "Western": 512,
}

// Search 从公开站点搜索画廊；游标只包含方向和站点返回的数字标识。
func (c *Client) Search(ctx context.Context, opts SearchOptions) (SearchResult, error) {
	values := url.Values{"f_search": {opts.Query}}
	if opts.Category != "" {
		bit, ok := searchCategoryBits[opts.Category]
		if !ok {
			return SearchResult{}, fmt.Errorf("未知画廊类别 %q", opts.Category)
		}
		values.Set("f_cats", strconv.Itoa(1023-bit))
	}
	if opts.Cursor != "" {
		direction, id, ok := searchCursor(opts.Cursor)
		if !ok {
			return SearchResult{}, fmt.Errorf("无效的搜索游标")
		}
		values.Set(direction, id)
	}
	requestURL := SiteEHentai.BaseURL() + "/?" + values.Encode()
	data, finalURL, err := c.getBytes(ctx, http.MethodGet, requestURL, nil, nil, maxHTMLBytes)
	if err != nil {
		return SearchResult{}, err
	}
	base, err := url.Parse(finalURL)
	if err != nil || base.Scheme != "https" || base.Host != "e-hentai.org" || base.Path != "/" || base.User != nil {
		return SearchResult{}, fmt.Errorf("%w: 搜索重定向到不受信任的地址", ErrParse)
	}
	result, err := parseSearchPage(data, base)
	if err != nil {
		return SearchResult{}, fmt.Errorf("搜索结果: %w", err)
	}
	return result, nil
}

// SearchTags 批量读取搜索结果的标签；全部请求成功后才更新 items。
func (c *Client) SearchTags(ctx context.Context, items []SearchItem) error {
	const maxBatch = 25 // gdata API 每次最多接受 25 个画廊
	const maxTags = 100
	type galleryKey struct {
		gid   int
		token string
	}
	keys := make([]galleryKey, len(items))
	for i, item := range items {
		link, err := ParseLink(item.URL)
		if err != nil || link.Token == "" {
			return fmt.Errorf("%w: 无效的搜索结果画廊链接", ErrParse)
		}
		keys[i] = galleryKey{link.GID, link.Token}
	}
	tags := make(map[galleryKey][]string, len(items))
	for start := 0; start < len(keys); start += maxBatch {
		end := min(start+maxBatch, len(keys))
		gidlist := make([][]any, 0, end-start)
		requested := make(map[galleryKey]bool, end-start)
		for _, key := range keys[start:end] {
			if !requested[key] {
				gidlist = append(gidlist, []any{key.gid, key.token})
				requested[key] = true
			}
		}
		payload, err := json.Marshal(map[string]any{
			"method": "gdata", "gidlist": gidlist, "namespace": 1,
		})
		if err != nil {
			return err
		}
		data, _, err := c.getBytes(ctx, http.MethodPost, apiEndpoint, payload,
			map[string]string{"Content-Type": "application/json"}, maxAPIBytes)
		if err != nil {
			return err
		}
		var resp struct {
			Error     string `json:"error"`
			GMetadata []struct {
				GID   int      `json:"gid"`
				Token string   `json:"token"`
				Error string   `json:"error"`
				Tags  []string `json:"tags"`
			} `json:"gmetadata"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			return fmt.Errorf("%w: gdata 响应: %v", ErrParse, err)
		}
		if resp.Error != "" {
			return fmt.Errorf("%w: gdata: %s", ErrNotFound, resp.Error)
		}
		seen := make(map[galleryKey]bool, len(requested))
		for _, meta := range resp.GMetadata {
			if meta.Error != "" {
				return fmt.Errorf("%w: gdata: %s", ErrNotFound, meta.Error)
			}
			key := galleryKey{meta.GID, meta.Token}
			if !requested[key] || seen[key] || meta.Tags == nil {
				return fmt.Errorf("%w: gdata 返回无效的画廊标签", ErrParse)
			}
			seen[key] = true
			if len(meta.Tags) > maxTags {
				meta.Tags = meta.Tags[:maxTags]
			}
			tags[key] = meta.Tags
		}
		if len(seen) != len(requested) {
			return fmt.Errorf("%w: gdata 未返回全部画廊元数据", ErrNotFound)
		}
	}
	for i, key := range keys {
		items[i].Tags = tags[key]
	}
	return nil
}

func searchCursor(cursor string) (string, string, bool) {
	direction, id, ok := strings.Cut(cursor, ":")
	if !ok || (direction != "next" && direction != "prev") || len(id) == 0 || len(id) > 20 {
		return "", "", false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return "", "", false
		}
	}
	return direction, id, true
}

func nodeAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasNodeClass(n *html.Node, class string) bool {
	for _, field := range strings.Fields(nodeAttr(n, "class")) {
		if field == class {
			return true
		}
	}
	return false
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			visit(c)
		}
	}
	visit(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

var searchBackgroundURL = regexp.MustCompile(`(?i)(?:^|;)\s*background(?:-image)?\s*:[^;]*?\burl\(\s*(['"]?)([^'")]+)['"]?\s*\)`)

// searchThumbURL only accepts HTTPS URLs on the sites that serve E-Hentai thumbnails.
func searchThumbURL(raw string, base *url.URL) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u = base.ResolveReference(u)
	if u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	trusted := false
	for _, domain := range []string{"e-hentai.org", "exhentai.org", "ehgt.org", "hath.network"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			trusted = true
			break
		}
	}
	if !trusted {
		return ""
	}
	return u.String()
}

func searchRowThumb(row *html.Node, base *url.URL) string {
	var thumb string
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		if thumb != "" {
			return
		}
		if n.Type == html.ElementNode {
			if n.Data == "img" {
				// Lazy-loaded images often use a placeholder in src.
				for _, attr := range []string{"data-src", "src"} {
					if thumb = searchThumbURL(nodeAttr(n, attr), base); thumb != "" {
						return
					}
				}
			}
			if match := searchBackgroundURL.FindStringSubmatch(nodeAttr(n, "style")); match != nil {
				if thumb = searchThumbURL(match[2], base); thumb != "" {
					return
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(row)
	return thumb
}

func parseSearchPage(data []byte, base *url.URL) (SearchResult, error) {
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return SearchResult{}, fmt.Errorf("%w: %v", ErrParse, err)
	}
	var result SearchResult
	var table *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.Data == "table" && hasNodeClass(n, "itg") {
				table = n
			}
			if n.Data == "a" {
				id := nodeAttr(n, "id")
				if id == "unext" || id == "uprev" {
					direction := strings.TrimPrefix(id, "u")
					u, err := url.Parse(nodeAttr(n, "href"))
					if err == nil {
						u = base.ResolveReference(u)
						if u.Scheme == "https" && u.Host == base.Host && u.User == nil && u.Path == "/" {
							id := u.Query().Get(direction)
							cursor := direction + ":" + id
							if _, _, ok := searchCursor(cursor); ok {
								if direction == "next" {
									result.Next = cursor
								} else {
									result.Prev = cursor
								}
							}
						}
					}
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	if table == nil {
		text := nodeText(doc)
		if err := classifyPageText(text); err != nil {
			return SearchResult{}, err
		}
		if strings.Contains(strings.ToLower(text), "no hits found") {
			return result, nil
		}
		return SearchResult{}, fmt.Errorf("%w: 未找到搜索结果表", ErrParse)
	}
	var rowErr error
	var visitRows func(*html.Node)
	visitRows = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "tr" {
			var titleNode, categoryNode *html.Node
			var visit func(*html.Node)
			visit = func(n *html.Node) {
				if n.Type == html.ElementNode {
					if hasNodeClass(n, "glink") {
						titleNode = n
					}
					if hasNodeClass(n, "cn") || hasNodeClass(n, "cs") {
						categoryNode = n
					}
				}
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					visit(c)
				}
			}
			visit(n)
			if titleNode == nil && categoryNode != nil {
				rowErr = fmt.Errorf("%w: 搜索结果缺少标题", ErrParse)
				return
			}
			if titleNode != nil {
				var anchor *html.Node
				for p := titleNode; p != nil && p != n; p = p.Parent {
					if p.Type == html.ElementNode && p.Data == "a" {
						anchor = p
						break
					}
				}
				if anchor == nil || categoryNode == nil {
					rowErr = fmt.Errorf("%w: 搜索结果缺少链接或类别", ErrParse)
					return
				}
				u, err := url.Parse(nodeAttr(anchor, "href"))
				if err != nil {
					rowErr = fmt.Errorf("%w: 无效画廊链接", ErrParse)
					return
				}
				u = base.ResolveReference(u)
				link, err := ParseLink(u.String())
				title, category := nodeText(titleNode), nodeText(categoryNode)
				if err != nil || u.User != nil || u.Scheme != "https" || link.Site != SiteEHentai || link.Token == "" || title == "" || category == "" {
					rowErr = fmt.Errorf("%w: 无效的搜索结果", ErrParse)
					return
				}
				result.Items = append(result.Items, SearchItem{Title: title, URL: galleryURL(GalleryRef{Site: link.Site, GID: link.GID, Token: link.Token}), Category: category, Thumb: searchRowThumb(n, base)})
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			visitRows(c)
		}
	}
	visitRows(table)
	if rowErr != nil {
		return SearchResult{}, rowErr
	}
	if len(result.Items) == 0 {
		text := nodeText(table)
		if err := classifyPageText(nodeText(doc)); err != nil {
			return SearchResult{}, err
		}
		if !strings.Contains(strings.ToLower(text), "no hits found") {
			return SearchResult{}, fmt.Errorf("%w: 搜索结果表缺少画廊及空结果标记", ErrParse)
		}
	}
	return result, nil
}
