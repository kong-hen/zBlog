package renderer

import (
	stdhtml "html"
	"regexp"
	"strings"
	"unicode/utf8"

	"zblog/internal/domain"
)

const (
	// maxPostFAQItems 限制单篇文章提取注入 FAQPage 结构化数据的最大问答条数。
	maxPostFAQItems = 10
	// minFAQAnswerRunes 过滤过短的无效回答（至少 4 个字符）。
	minFAQAnswerRunes = 4
	// maxFAQQuestionRunes 限制单个 FAQ 问题最大字符数。
	maxFAQQuestionRunes = 200
	// maxFAQAnswerRunes 限制单个 FAQ 回答最大字符数。
	maxFAQAnswerRunes = 500
)

var (
	faqQuestionPrefixRe = regexp.MustCompile(`(?i)^(?:q\s*\d*\s*[:：.、)\]]|q\s*\d+\s+|问(?:题)?\s*\d*\s*[:：.、)\]])\s*`)
	faqOrderedListRe    = regexp.MustCompile(`^\d+[.)]\s+`)
	faqTaskListRe       = regexp.MustCompile(`^[-*+]\s+\[[ xX]\]\s+`)
	faqThematicBreakRe  = regexp.MustCompile(`^(?:[-*_]\s*){3,}$`)
	faqBoldAsteriskRe   = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	faqBoldUnderscoreRe = regexp.MustCompile(`__([^_]+)__`)
	faqStrikeRe         = regexp.MustCompile(`~~([^~]+)~~`)
	faqItalicAsteriskRe = regexp.MustCompile(`\*([^\s*][^*]*[^\s*]|[^\s*])\*`)
	faqItalicUnderRe    = regexp.MustCompile(`(^|[\s(\["'“‘（【])_([^\s_][^_]*[^\s_]|[^\s_])_($|[\s.,!?;:)\]"'”’）】])`)
	faqHTMLCommentRe    = regexp.MustCompile(`(?s)<!--.*?-->`)
	faqHTMLTagRe        = regexp.MustCompile(`(?i)</?(?:a|abbr|b|blockquote|br|cite|code|del|details|dfn|div|em|figcaption|figure|h[1-6]|hr|i|img|ins|kbd|li|mark|ol|p|pre|q|s|samp|small|span|strong|sub|summary|sup|table|tbody|td|th|thead|tr|u|ul|var)\b[^>]*>`)
)

// HasFAQSection 判断 Markdown 正文中是否已存在常见问题/FAQ 章节（H1/H2），
// 严格忽略围栏代码块（支持 3 个及以上反引号或波浪线）与缩进代码块内的伪标题。
func HasFAQSection(md string) bool {
	if strings.TrimSpace(md) == "" {
		return false
	}

	normalized := strings.ReplaceAll(strings.ReplaceAll(md, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")

	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
	)

	for _, line := range lines {
		indent := leadingIndent(line)
		trimmed := strings.TrimSpace(line)

		if inFence {
			if indent < 4 && isFenceClose(trimmed, fenceChar, fenceLen) {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if indent >= 4 {
			continue
		}
		if ch, n, ok := parseFenceOpen(trimmed); ok {
			inFence = true
			fenceChar = ch
			fenceLen = n
			continue
		}
		if level, headingText, ok := parseATXHeading(trimmed); ok {
			if isFAQSectionHeading(level, headingText) {
				return true
			}
		}
	}
	return false
}

// extractFAQsFromMarkdown 从文章 Markdown 正文中提取常见问题章节（H1/H2）下的 H3 问答对。
func extractFAQsFromMarkdown(md string) []domain.FAQItem {
	if strings.TrimSpace(md) == "" {
		return nil
	}

	normalized := strings.ReplaceAll(strings.ReplaceAll(md, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")

	var (
		inFence     bool
		fenceChar   byte
		fenceLen    int
		inFAQ       bool
		faqLevel    int
		curQuestion string
		ansParts    []string
	)

	items := make([]domain.FAQItem, 0, maxPostFAQItems)
	seen := make(map[string]struct{}, maxPostFAQItems)

	flush := func() {
		q := collapseFAQWhitespace(curQuestion)
		ans := collapseFAQWhitespace(strings.Join(ansParts, " "))
		curQuestion = ""
		ansParts = nil

		if q == "" || len(items) >= maxPostFAQItems {
			return
		}
		q = truncateFAQRunes(q, maxFAQQuestionRunes)
		if q == "" {
			return
		}
		if utf8.RuneCountInString(ans) < minFAQAnswerRunes {
			return
		}
		ans = truncateFAQRunes(ans, maxFAQAnswerRunes)
		if utf8.RuneCountInString(ans) < minFAQAnswerRunes {
			return
		}
		key := strings.ToLower(q)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		items = append(items, domain.FAQItem{
			Question: q,
			Answer:   ans,
		})
	}

	for _, line := range lines {
		indent := leadingIndent(line)
		trimmed := strings.TrimSpace(line)

		// 跟踪围栏代码块状态（``` 与 ~~~），跳过代码块内部所有内容。
		if inFence {
			if indent < 4 && isFenceClose(trimmed, fenceChar, fenceLen) {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if indent >= 4 {
			// CommonMark 规范：前导缩进 >= 4 的行属于缩进代码块，不解析为围栏、标题或 FAQ 文本。
			continue
		}
		if ch, n, ok := parseFenceOpen(trimmed); ok {
			inFence = true
			fenceChar = ch
			fenceLen = n
			continue
		}

		if level, headingText, ok := parseATXHeading(trimmed); ok {
			flush()
			if len(items) >= maxPostFAQItems {
				break
			}
			if !inFAQ {
				if isFAQSectionHeading(level, headingText) {
					inFAQ = true
					faqLevel = level
				}
				continue
			}

			// 遇到同级或更高级的非 FAQ 标题时结束当前 FAQ 章节。
			if level <= faqLevel {
				if isFAQSectionHeading(level, headingText) {
					faqLevel = level
				} else {
					inFAQ = false
					faqLevel = 0
				}
				continue
			}

			if level == 2 && isFAQSectionHeading(level, headingText) {
				faqLevel = level
				continue
			}
			if level == faqLevel+1 || (faqLevel == 1 && level == 3) {
				curQuestion = cleanFAQQuestion(headingText)
			}
			continue
		}

		if !inFAQ || curQuestion == "" {
			continue
		}

		if cleaned := cleanFAQAnswerLine(trimmed); cleaned != "" {
			ansParts = append(ansParts, cleaned)
		}
	}

	flush()
	if len(items) == 0 {
		return nil
	}
	return items
}

func leadingIndent(line string) int {
	cols := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			cols++
		case '\t':
			cols += 4 - (cols % 4)
		default:
			return cols
		}
	}
	return cols
}

func parseFenceOpen(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	// CommonMark 规范中反引号围栏的 info string 不允许再包含反引号（避免误判行内代码）。
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0, false
	}
	return ch, n, true
}

func isFenceClose(trimmed string, fenceChar byte, fenceLen int) bool {
	if len(trimmed) < fenceLen {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == fenceChar {
		n++
	}
	return n >= fenceLen && n == len(trimmed)
}

func stripATXClosingHashes(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	i := len(trimmed)
	for i > 0 && trimmed[i-1] == '#' {
		i--
	}
	if i == len(trimmed) {
		return trimmed
	}
	// CommonMark 规范：仅当整行均为 # 或尾部 # 序列前紧邻空白时才剥离闭合 #，保留 C#/F# 等写法。
	if i == 0 || trimmed[i-1] == ' ' || trimmed[i-1] == '\t' {
		return strings.TrimSpace(trimmed[:i])
	}
	return trimmed
}

func parseATXHeading(trimmed string) (int, string, bool) {
	if !strings.HasPrefix(trimmed, "#") {
		return 0, "", false
	}
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level < 1 || level > 6 {
		return 0, "", false
	}
	rest := trimmed[level:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return 0, "", false
	}
	text := stripATXClosingHashes(rest)
	return level, text, true
}

func isFAQSectionHeading(level int, rawTitle string) bool {
	if level != 1 && level != 2 {
		return false
	}
	cleaned := collapseFAQWhitespace(stripMarkdownInline(rawTitle))
	lower := strings.ToLower(cleaned)
	if lower == "" {
		return false
	}
	switch lower {
	case "常见问题", "常见问答", "faq", "q&a", "frequently asked questions":
		return true
	}
	return strings.Contains(lower, "常见问题") ||
		strings.Contains(lower, "常见问答") ||
		strings.Contains(lower, "faq") ||
		strings.Contains(lower, "frequently asked questions")
}

func cleanFAQQuestion(raw string) string {
	s := collapseFAQWhitespace(stripMarkdownInline(raw))
	s = faqQuestionPrefixRe.ReplaceAllString(s, "")
	return collapseFAQWhitespace(s)
}

func cleanFAQAnswerLine(trimmed string) string {
	if trimmed == "" {
		return ""
	}
	s := trimmed
	for strings.HasPrefix(s, ">") {
		s = strings.TrimSpace(strings.TrimPrefix(s, ">"))
	}
	if s == "" || faqThematicBreakRe.MatchString(s) {
		return ""
	}
	// 剥离引用内可能残留的标题前缀。
	if strings.HasPrefix(s, "#") {
		if _, headingText, ok := parseATXHeading(s); ok {
			s = headingText
		}
	}
	// 剥离列表前缀（任务列表、无序列表、有序列表）。
	s = faqTaskListRe.ReplaceAllString(s, "")
	switch {
	case strings.HasPrefix(s, "- "), strings.HasPrefix(s, "* "), strings.HasPrefix(s, "+ "):
		s = strings.TrimSpace(s[2:])
	default:
		s = faqOrderedListRe.ReplaceAllString(s, "")
	}
	if s == "" {
		return ""
	}
	return collapseFAQWhitespace(stripMarkdownInline(s))
}

// stripMarkdownInline 剥离图片语法、强调/删除线标记，并保留链接可见文本与行内代码文本。
func stripMarkdownInline(s string) string {
	if s == "" {
		return ""
	}
	// 先保护行内代码段，避免代码里的 * / _ / [text](url) 被误剥离。
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		if s[i] == '`' {
			tickLen := 0
			for i+tickLen < len(s) && s[i+tickLen] == '`' {
				tickLen++
			}
			end := findClosingBackticks(s, i+tickLen, tickLen)
			if end >= 0 {
				out.WriteString(s[i+tickLen : end])
				i = end + tickLen
				continue
			}
		}
		nextTick := strings.IndexByte(s[i:], '`')
		var chunk string
		if nextTick < 0 {
			chunk = s[i:]
			i = len(s)
		} else {
			if nextTick == 0 {
				// 未闭合的单个反引号，原样保留并步进。
				out.WriteByte('`')
				i++
				continue
			}
			chunk = s[i : i+nextTick]
			i += nextTick
		}
		out.WriteString(stripNonCodeInline(chunk))
	}
	return out.String()
}

func findClosingBackticks(s string, start, tickLen int) int {
	for idx := start; idx < len(s); {
		if s[idx] != '`' {
			idx++
			continue
		}
		run := 0
		for idx+run < len(s) && s[idx+run] == '`' {
			run++
		}
		if run == tickLen {
			return idx
		}
		idx += run
	}
	return -1
}

func stripNonCodeInline(s string) string {
	s = stripImagesAndKeepLinkText(s)
	s = faqHTMLCommentRe.ReplaceAllString(s, " ")
	s = faqHTMLTagRe.ReplaceAllString(s, " ")
	s = stdhtml.UnescapeString(s)
	for range 2 {
		s = faqBoldAsteriskRe.ReplaceAllString(s, "$1")
		s = faqBoldUnderscoreRe.ReplaceAllString(s, "$1")
		s = faqStrikeRe.ReplaceAllString(s, "$1")
	}
	s = faqItalicAsteriskRe.ReplaceAllString(s, "$1")
	s = faqItalicUnderRe.ReplaceAllString(s, "$1$2$3")
	return s
}

// stripImagesAndKeepLinkText 剥离 ![alt](url)/![alt][ref] 图片语法，并保留 [text](url)/[text][ref] 的可见文本。
func stripImagesAndKeepLinkText(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		isImage := false
		bracketStart := -1
		if s[i] == '!' && i+1 < len(s) && s[i+1] == '[' {
			isImage = true
			bracketStart = i + 1
		} else if s[i] == '[' {
			bracketStart = i
		}
		if bracketStart < 0 {
			out.WriteByte(s[i])
			i++
			continue
		}

		labelEnd := findMatchingBracket(s, bracketStart)
		if labelEnd < 0 || labelEnd+1 >= len(s) {
			out.WriteByte(s[i])
			i++
			continue
		}

		next := s[labelEnd+1]
		if next == '(' {
			parenEnd := findMatchingParen(s, labelEnd+1)
			if parenEnd >= 0 {
				if !isImage {
					out.WriteString(stripImagesAndKeepLinkText(s[bracketStart+1 : labelEnd]))
				}
				i = parenEnd + 1
				continue
			}
		} else if next == '[' {
			refEnd := findMatchingBracket(s, labelEnd+1)
			if refEnd >= 0 {
				if !isImage {
					out.WriteString(stripImagesAndKeepLinkText(s[bracketStart+1 : labelEnd]))
				}
				i = refEnd + 1
				continue
			}
		}

		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func findMatchingBracket(s string, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func findMatchingParen(s string, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func collapseFAQWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateFAQRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return strings.TrimSpace(string(runes[:max]))
}
