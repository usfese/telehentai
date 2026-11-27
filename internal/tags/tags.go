// Package tags 把 E-Hentai 的「命名空间:标签」翻译成中文。
//
// 数据来自 EhTagTranslation/Database（CC BY-NC-SA 3.0），由 scripts/update_tags.py
// 生成 data/tags.json 并随二进制嵌入，运行时不联网。
package tags

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

//go:embed data/tags.json
var rawDB []byte

type database struct {
	Version    string                       `json:"version"`
	Namespaces map[string]string            `json:"namespaces"`
	Tags       map[string]map[string]string `json:"tags"`
	reverse    map[string]map[string]string
}

var (
	once sync.Once
	db   database
)

func load() *database {
	once.Do(func() {
		if err := json.Unmarshal(rawDB, &db); err != nil {
			// 数据损坏时退化为不翻译，而不是让整个发布失败。
			db = database{}
		}
		db.reverse = reverseTags(db.Tags)
	})
	return &db
}

// Translate 把 "female:lolicon" 翻译为 "女性：萝莉"。
// 命名空间或标签没有收录时原样返回，保证信息不丢失。
func Translate(tag string) string {
	tag = strings.TrimSpace(tag)
	ns, name, ok := splitTag(tag)
	if !ok {
		return tag
	}
	zh := lookup(ns, name)
	if zh == "" {
		return tag
	}
	if label := load().Namespaces[ns]; label != "" {
		return label + "：" + zh
	}
	return zh
}

// SearchQuery 将完整的中文标签查询转换为 E-Hentai 的精确搜索。
// 未指定命名空间时只搜索女性标签；无法唯一匹配的查询保持原样。
// 只转换完整查询，不拆分包含多个搜索条件的高级搜索语法。
func SearchQuery(query string) string {
	input := strings.TrimSpace(query)
	ns, name := "female", input
	if i := strings.IndexAny(input, ":："); i >= 0 {
		var ok bool
		ns, ok = searchNamespace(strings.TrimSpace(input[:i]))
		if !ok {
			return query
		}
		_, size := utf8.DecodeRuneInString(input[i:])
		name = strings.TrimSpace(input[i+size:])
		if len(name) >= 2 && name[0] == '"' && name[len(name)-1] == '"' {
			name = name[1 : len(name)-1]
		}
	}
	if !strings.ContainsFunc(name, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		return query
	}
	if english := load().reverse[ns][name]; english != "" {
		return ns + ":\"" + english + "\""
	}
	return query
}

// reverseTags 将有歧义的译名标记为空，避免依赖 map 遍历顺序选中错误标签。
func reverseTags(tables map[string]map[string]string) map[string]map[string]string {
	reverse := make(map[string]map[string]string, len(tables))
	for ns, table := range tables {
		names := make(map[string]string, len(table))
		for english, chinese := range table {
			if chinese == "" {
				continue
			}
			if _, exists := names[chinese]; exists {
				names[chinese] = ""
			} else {
				names[chinese] = english
			}
		}
		reverse[ns] = names
	}
	return reverse
}

func searchNamespace(input string) (string, bool) {
	switch input {
	case "女":
		return "female", true
	case "男":
		return "male", true
	}
	db := load()
	if ns := strings.ToLower(input); db.Namespaces[ns] != "" {
		return ns, true
	}
	match := ""
	for ns, label := range db.Namespaces {
		if label == input {
			if match != "" {
				return "", false
			}
			match = ns
		}
	}
	return match, match != ""
}

// Group 是同一命名空间下的一组标签（Namespace 为中文名，Tags 为翻译后的标签名）。
type Group struct {
	Namespace string
	Tags      []string
}

// namespaceOrder 决定标签行的展示顺序：性别在前，其次作品信息与出处，最后是其他。
var namespaceOrder = []string{
	"female", "male", "mixed", "language", "parody", "character",
	"group", "artist", "cosplayer", "location", "other", "reclass", "temp",
}

// GroupTags 按命名空间归并标签，便于渲染成多行（女性一行、男性一行、语言一行……）。
// 未收录的命名空间保留首次出现的顺序并附在末尾；未收录的标签保留原文。
func GroupTags(list []string) []Group {
	d := load()
	byNS := make(map[string]*Group, 8)
	var extras []string

	for _, raw := range list {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		ns, name, ok := splitTag(raw)
		if !ok {
			ns, name = "", raw
		}
		g, exists := byNS[ns]
		if !exists {
			label := d.Namespaces[ns]
			if label == "" {
				if ns == "" {
					label = "标签"
				} else {
					label = ns
				}
			}
			g = &Group{Namespace: label}
			byNS[ns] = g
			if !knownNamespace(ns) {
				extras = append(extras, ns)
			}
		}
		zh := ""
		if ok {
			zh = lookup(ns, name)
		}
		if zh == "" {
			zh = name
		}
		if zh == "" {
			zh = raw
		}
		g.Tags = append(g.Tags, zh)
	}

	groups := make([]Group, 0, len(byNS))
	for _, ns := range namespaceOrder {
		if g, exists := byNS[ns]; exists {
			groups = append(groups, *g)
			delete(byNS, ns)
		}
	}
	for _, ns := range extras {
		if g, exists := byNS[ns]; exists {
			groups = append(groups, *g)
		}
	}
	return groups
}

func splitTag(tag string) (ns, name string, ok bool) {
	ns, name, ok = strings.Cut(strings.TrimSpace(tag), ":")
	if !ok {
		return "", strings.TrimSpace(tag), false
	}
	return strings.ToLower(strings.TrimSpace(ns)), strings.TrimSpace(name), true
}

func lookup(ns, name string) string {
	table := load().Tags[ns]
	if table == nil {
		return ""
	}
	return table[strings.ToLower(strings.TrimSpace(name))]
}

func knownNamespace(ns string) bool {
	for _, n := range namespaceOrder {
		if n == ns {
			return true
		}
	}
	return false
}

// Version 返回内置数据库版本，用于日志与排查。
func Version() string { return load().Version }
