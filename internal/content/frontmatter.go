// Package content 负责解析带 front matter 的 Markdown 文章文件。
//
// 文件格式示例：
//
//	---
//	title: 我的第一篇文章
//	slug: my-first-post
//	date: 2026-09-01
//	tags: Go, 后端
//	summary: 可选，不填则自动截取正文
//	draft: false
//	---
//
//	# 正文标题
//	...
package content

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// FrontMatter 描述文章文件的元信息。
type FrontMatter struct {
	Title   string
	Slug    string
	Summary string
	Tags    []string
	Date    time.Time
	Draft   bool
}

var dateLayouts = []string{
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02T15:04:05Z07:00",
	"2006-01-02T15:04",
	"2006-01-02",
	"2006/01/02",
}

// 新导出文件的文本字段用 JSON 编码，避免多行摘要、引号和标签分隔符歧义。
const exportHeader = "---\nblog-format: 1\n"

// Format 保持正文原样，包括首尾空行和换行符。
func Format(fm FrontMatter, body string) (string, error) {
	var b strings.Builder
	b.WriteString(exportHeader)
	for _, field := range []struct {
		key   string
		value any
	}{
		{"title", fm.Title}, {"slug", fm.Slug}, {"date", fm.Date}, {"tags", fm.Tags}, {"summary", fm.Summary}, {"draft", fm.Draft},
	} {
		raw, err := json.Marshal(field.value)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%s: %s\n", field.key, raw)
	}
	b.WriteString("---\n\n")
	b.WriteString(body)
	return b.String(), nil
}

// parseExport 只解析头部，避免全局替换正文的 CRLF。
func parseExport(rest string) (FrontMatter, string, error) {
	var fm FrontMatter
	fields := map[string]any{"title": &fm.Title, "slug": &fm.Slug, "date": &fm.Date, "tags": &fm.Tags, "summary": &fm.Summary, "draft": &fm.Draft}
	for {
		line, next, more := strings.Cut(rest, "\n")
		if strings.TrimSpace(line) == "---" {
			body, ok := strings.CutPrefix(next, "\r\n")
			if !ok {
				body = strings.TrimPrefix(next, "\n")
			}
			return fm, body, nil
		}
		if !more {
			return fm, "", fmt.Errorf("front matter 缺少结束分隔符 ---")
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return fm, "", fmt.Errorf("元数据格式错误: %q", line)
		}
		if target := fields[key]; target != nil {
			if err := json.Unmarshal([]byte(value), target); err != nil {
				return fm, "", fmt.Errorf("解析 %s 失败: %w", key, err)
			}
		}
		rest = next
	}
}

var exportHeaderCRLF = strings.ReplaceAll(exportHeader, "\n", "\r\n")

func cutExportHeader(raw string) (string, bool) {
	if rest, ok := strings.CutPrefix(raw, exportHeader); ok {
		return rest, true
	}
	return strings.CutPrefix(raw, exportHeaderCRLF)
}

// IsExport 区分本站导出文件与手写 Markdown，恢复时不忽略空正文。
func IsExport(raw string) bool {
	_, ok := cutExportHeader(raw)
	return ok
}

// Parse 拆分 front matter 与正文。没有 front matter 时返回零值与完整内容。
func Parse(raw string) (FrontMatter, string, error) {
	var fm FrontMatter
	if rest, ok := cutExportHeader(raw); ok {
		return parseExport(rest)
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(raw, "---\n") {
		return fm, raw, nil
	}

	rest := raw[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return fm, "", fmt.Errorf("front matter 缺少结束分隔符 ---")
	}

	header := rest[:end]
	body := rest[end+len("\n---"):]
	body = strings.TrimPrefix(body, "\n")
	body = strings.TrimPrefix(body, "\n")

	if err := parseHeader(header, &fm); err != nil {
		return fm, "", err
	}
	return fm, body, nil
}

func parseHeader(header string, fm *FrontMatter) error {
	lineNo := 0
	for rawLine := range strings.SplitSeq(header, "\n") {
		lineNo++
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return fmt.Errorf("第 %d 行格式错误，应为 key: value", lineNo)
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		value = strings.Trim(value, `"'`)

		switch key {
		case "title":
			fm.Title = value
		case "slug":
			fm.Slug = value
		case "summary", "description":
			fm.Summary = value
		case "date", "created":
			t, err := parseDate(value)
			if err != nil {
				return fmt.Errorf("第 %d 行日期格式无法识别: %q", lineNo, value)
			}
			fm.Date = t
		case "tags", "categories":
			fm.Tags = parseList(value)
		case "draft":
			b, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf("第 %d 行 draft 应为布尔值: %q", lineNo, value)
			}
			fm.Draft = b
		case "published":
			b, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf("第 %d 行 published 应为布尔值: %q", lineNo, value)
			}
			fm.Draft = !b
		default:
			// 未知字段直接忽略，保证向前兼容
		}
	}
	return nil
}

// parseList 支持 "a, b, c" 与 "[a, b, c]" 两种写法。
func parseList(value string) []string {
	value = strings.Trim(value, "[]")
	if value == "" {
		return nil
	}

	parts := strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；'
	})

	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseDate(value string) (time.Time, error) {
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, value); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析日期 %q", value)
}
