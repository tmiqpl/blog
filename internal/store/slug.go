package store

import (
	"regexp"
	"strings"
)

// slugPattern 限制别名只包含中文、字母、数字、连字符与下划线。
var slugPattern = regexp.MustCompile(`^[\p{Han}\p{Latin}\p{N}_-]+$`)

// disallowedSlugRune 匹配 slug 中不允许的字符，与 slugPattern 的字符集互补。
var disallowedSlugRune = regexp.MustCompile(`[^\p{Han}\p{Latin}\p{N}_-]+`)

// ValidSlug 校验文章别名：非空、不超过 120 个字符，且字符集受限。
//
// 限制字符集不只是为了好看：别名会直接出现在 URL 与导出文件名里，
// 放行 `/`、`.`、空格等字符会带来路由歧义与路径穿越风险。
func ValidSlug(slug string) bool {
	return slug != "" && len([]rune(slug)) <= 120 && slugPattern.MatchString(slug)
}

// GenerateSlug 统一生成文章别名。结果为空时需要用户显式指定。
func GenerateSlug(title string) string { return SanitizeSlug(Slugify(title)) }

// SanitizeSlug 把任意文本清洗成 ValidSlug 能接受的别名：
// 非法字符替换为连字符，合并连续连字符，并去掉首尾分隔符。
//
// 用于「由标题自动生成别名」的场景；用户显式填写的别名仍应走 ValidSlug 校验，
// 不能悄悄改掉用户输入。
func SanitizeSlug(raw string) string {
	out := disallowedSlugRune.ReplaceAllString(strings.TrimSpace(raw), "-")
	for strings.Contains(out, "--") {
		out = strings.ReplaceAll(out, "--", "-")
	}
	out = strings.Trim(out, "-")
	if len([]rune(out)) > 120 {
		out = strings.Trim(string([]rune(out)[:120]), "-")
	}
	return out
}
