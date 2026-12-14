package store

import (
	"regexp"
	"strings"
)

// slugPattern 限制别名只包含中文、字母、数字、连字符与下划线。
var slugPattern = regexp.MustCompile(`^[\p{Han}\p{Latin}\p{N}_-]+$`)

// ValidSlug 校验文章别名：非空、不超过 120 个字符，且字符集受限。
func ValidSlug(slug string) bool {
	return slug != "" && len([]rune(slug)) <= 120 && slugPattern.MatchString(slug)
}

// GenerateSlug 统一生成文章别名。结果为空时需要用户显式指定。
func GenerateSlug(title string) string { return SanitizeSlug(Slugify(title)) }

// 同时折叠已有的连字符和不允许的字符。
var slugSeparators = regexp.MustCompile(`[^\p{Han}\p{Latin}\p{N}_]+`)

// SanitizeSlug 仅用于自动生成的别名和历史数据的导出副本。
func SanitizeSlug(raw string) string {
	out := strings.Trim(slugSeparators.ReplaceAllString(raw, "-"), "-")
	runes := []rune(out)
	if len(runes) > 120 {
		return strings.TrimRight(string(runes[:120]), "-")
	}
	return out
}
