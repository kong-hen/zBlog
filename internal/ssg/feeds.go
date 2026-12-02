package ssg

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"zblog/internal/domain"
)

// maxSitemapURLs 定义单个 Sitemap URL 集合的最大条目上限（标准协议 50,000，单测可覆盖以验证分片）。
var maxSitemapURLs = 50000

const (
	feedMaxItems = 20
	sitemapXMLNS = "http://www.sitemaps.org/schemas/sitemap/0.9"
)

// sitemapEntry 表示 Sitemap 中单条允许被收录的 URL 及其最后实质更新时间。
type sitemapEntry struct {
	Loc     string
	LastMod time.Time
}

type xmlURLSet struct {
	XMLName xml.Name    `xml:"urlset"`
	XMLNS   string      `xml:"xmlns,attr"`
	URLs    []xmlURLRow `xml:"url"`
}

type xmlURLRow struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

type xmlSitemapIndex struct {
	XMLName  xml.Name          `xml:"sitemapindex"`
	XMLNS    string            `xml:"xmlns,attr"`
	Sitemaps []xmlSitemapEntry `xml:"sitemap"`
}

type xmlSitemapEntry struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

// buildSitemapFiles 生成 sitemap.xml（当 URL 总数超过 maxSitemapURLs 时自动拆分为索引与分片文件）。
func buildSitemapFiles(siteURL string, entries []sitemapEntry) (map[string][]byte, error) {
	files := make(map[string][]byte)
	limit := maxSitemapURLs
	if limit <= 0 {
		limit = 50000
	}

	if len(entries) <= limit {
		data, err := marshalURLSet(entries)
		if err != nil {
			return nil, err
		}
		files["sitemap.xml"] = data
		return files, nil
	}

	var indexEntries []xmlSitemapEntry
	shardNum := 0
	for start := 0; start < len(entries); start += limit {
		shardNum++
		end := start + limit
		if end > len(entries) {
			end = len(entries)
		}
		shard := entries[start:end]
		shardName := fmt.Sprintf("sitemap-%d.xml", shardNum)
		data, err := marshalURLSet(shard)
		if err != nil {
			return nil, err
		}
		files[shardName] = data

		var latest time.Time
		for _, e := range shard {
			if e.LastMod.After(latest) {
				latest = e.LastMod
			}
		}
		row := xmlSitemapEntry{
			Loc: joinSiteURL(siteURL, "/"+shardName),
		}
		if !latest.IsZero() {
			row.LastMod = latest.UTC().Format(time.RFC3339)
		}
		indexEntries = append(indexEntries, row)
	}

	idx := xmlSitemapIndex{
		XMLNS:    sitemapXMLNS,
		Sitemaps: indexEntries,
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(idx); err != nil {
		return nil, fmt.Errorf("编码 sitemapindex 失败: %w", err)
	}
	buf.WriteByte('\n')
	files["sitemap.xml"] = buf.Bytes()
	return files, nil
}

func marshalURLSet(entries []sitemapEntry) ([]byte, error) {
	rows := make([]xmlURLRow, 0, len(entries))
	for _, e := range entries {
		row := xmlURLRow{Loc: e.Loc}
		if !e.LastMod.IsZero() {
			row.LastMod = e.LastMod.UTC().Format(time.RFC3339)
		}
		rows = append(rows, row)
	}
	doc := xmlURLSet{
		XMLNS: sitemapXMLNS,
		URLs:  rows,
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("编码 urlset 失败: %w", err)
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

// buildRobotsTxt 生成静态 robots.txt。
// 严格遵守安全红线：仅当 adminPath == "/admin" 时输出 Disallow: /admin/，自定义隐蔽后台绝不写入。
func buildRobotsTxt(site domain.SiteConfig, adminPath string) []byte {
	if custom := strings.TrimSpace(site.RobotsTxt); custom != "" {
		return []byte(custom + "\n")
	}
	var b strings.Builder
	b.WriteString("User-agent: *\n")
	b.WriteString("Allow: /\n")
	if adminPath == "/admin" {
		b.WriteString("Disallow: /admin/\n")
	}
	b.WriteString("Disallow: /api/\n")
	b.WriteString("Disallow: /search/\n")
	b.WriteString("Disallow: /account/\n")
	b.WriteString("\nSitemap: ")
	b.WriteString(joinSiteURL(site.SiteURL, "/sitemap.xml"))
	b.WriteByte('\n')
	return []byte(b.String())
}

// buildSearchIndexJSON 生成固定路径 /search-index.json 精简搜索索引（空列表保证编码为 []）。
func buildSearchIndexJSON(posts []domain.Post) ([]byte, error) {
	items := make([]domain.SearchIndexItem, 0, len(posts))
	for _, p := range posts {
		var catName string
		if p.Category != nil {
			catName = p.Category.FullName()
		}
		var tagNames []string
		if len(p.Tags) > 0 {
			tagNames = make([]string, 0, len(p.Tags))
			for _, t := range p.Tags {
				tagNames = append(tagNames, t.Name)
			}
		}
		items = append(items, domain.SearchIndexItem{
			Title:    p.Title,
			URL:      p.URLPath(),
			Summary:  p.EffectiveSummary(100),
			Category: catName,
			Tags:     tagNames,
			Date:     postDisplayTime(p).In(time.Local).Format("2006-01-02"),
		})
	}
	data, err := json.Marshal(items)
	if err != nil {
		return nil, fmt.Errorf("编码 search-index.json 失败: %w", err)
	}
	return data, nil
}

type xmlRSS struct {
	XMLName      xml.Name      `xml:"rss"`
	Version      string        `xml:"version,attr"`
	XMLNSAtom    string        `xml:"xmlns:atom,attr"`
	XMLNSContent string        `xml:"xmlns:content,attr,omitempty"`
	Channel      xmlRSSChannel `xml:"channel"`
}

type xmlRSSChannel struct {
	Title         string        `xml:"title"`
	Link          string        `xml:"link"`
	Description   string        `xml:"description"`
	Language      string        `xml:"language"`
	LastBuildDate string        `xml:"lastBuildDate"`
	AtomLink      xmlAtomLink   `xml:"atom:link"`
	Items         []xmlRSSItem  `xml:"item"`
}

type xmlAtomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr,omitempty"`
}

type xmlRSSItem struct {
	Title          string       `xml:"title"`
	Link           string       `xml:"link"`
	GUID           xmlRSSGUID   `xml:"guid"`
	PubDate        string       `xml:"pubDate"`
	Description    string       `xml:"description"`
	ContentEncoded *xmlCDATA    `xml:"content:encoded,omitempty"`
	Categories     []string     `xml:"category,omitempty"`
}

type xmlRSSGUID struct {
	IsPermaLink bool   `xml:"isPermaLink,attr"`
	Value       string `xml:",chardata"`
}

type xmlCDATA struct {
	Value string `xml:",cdata"`
}

func latestFeedUpdatedTime(recent []domain.Post, fallback time.Time) time.Time {
	if len(recent) == 0 {
		return fallback.UTC()
	}
	var latest time.Time
	for _, p := range recent {
		cand := p.ContentUpdatedAt.UTC()
		if cand.IsZero() {
			cand = postDisplayTime(p).UTC()
		}
		if latest.IsZero() || cand.After(latest) {
			latest = cand
		}
	}
	if latest.IsZero() {
		return fallback.UTC()
	}
	return latest
}

// buildRSSXML 生成符合 RSS 2.0 规范的 /rss.xml（取最新 20 篇按发布时间倒序的文章）。
func buildRSSXML(site domain.SiteConfig, posts []domain.Post, now time.Time) ([]byte, error) {
	recent := selectRecentPostsByPublished(posts, feedMaxItems)
	lastBuild := latestFeedUpdatedTime(recent, now)

	items := make([]xmlRSSItem, 0, len(recent))
	for _, p := range recent {
		postURL := joinSiteURL(site.SiteURL, p.URLPath())
		pubTime := postDisplayTime(p).UTC()
		item := xmlRSSItem{
			Title:       p.Title,
			Link:        postURL,
			GUID:        xmlRSSGUID{IsPermaLink: true, Value: postURL},
			PubDate:     pubTime.Format(time.RFC1123Z),
			Description: p.EffectiveSummary(160),
		}
		if p.Category != nil {
			if p.Category.Parent != nil && p.Category.Parent.Name != "" {
				item.Categories = append(item.Categories, p.Category.Parent.Name)
			}
			if p.Category.Name != "" {
				item.Categories = append(item.Categories, p.Category.Name)
			}
		}
		for _, t := range p.Tags {
			if t.Name != "" {
				item.Categories = append(item.Categories, t.Name)
			}
		}
		if site.FeedFullContent {
			// encoding/xml 的 xml:",cdata" 会自动安全拆分 ]]>，只需剥离 XML 1.0 非法控制字符，严禁手工二次拆分。
			item.ContentEncoded = &xmlCDATA{Value: stripInvalidXML10Chars(p.ContentHTML)}
		}
		items = append(items, item)
	}

	doc := xmlRSS{
		Version:   "2.0",
		XMLNSAtom: "http://www.w3.org/2005/Atom",
		Channel: xmlRSSChannel{
			Title:         site.SiteTitle,
			Link:          joinSiteURL(site.SiteURL, "/"),
			Description:   site.SiteDescription,
			Language:      "zh-CN",
			LastBuildDate: lastBuild.Format(time.RFC1123Z),
			AtomLink: xmlAtomLink{
				Href: joinSiteURL(site.SiteURL, "/rss.xml"),
				Rel:  "self",
				Type: "application/rss+xml",
			},
			Items: items,
		},
	}
	if site.FeedFullContent {
		doc.XMLNSContent = "http://purl.org/rss/1.0/modules/content/"
	}

	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("编码 rss.xml 失败: %w", err)
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

type xmlAtomFeed struct {
	XMLName  xml.Name       `xml:"feed"`
	XMLNS    string         `xml:"xmlns,attr"`
	Title    string         `xml:"title"`
	Subtitle string         `xml:"subtitle,omitempty"`
	ID       string         `xml:"id"`
	Updated  string         `xml:"updated"`
	Links    []xmlAtomLink  `xml:"link"`
	Author   xmlAtomAuthor  `xml:"author"`
	Entries  []xmlAtomEntry `xml:"entry"`
}

type xmlAtomAuthor struct {
	Name string `xml:"name"`
	URI  string `xml:"uri,omitempty"`
}

type xmlAtomEntry struct {
	Title     string          `xml:"title"`
	ID        string          `xml:"id"`
	Link      xmlAtomLink     `xml:"link"`
	Published string          `xml:"published"`
	Updated   string          `xml:"updated"`
	Summary   string          `xml:"summary"`
	Content   *xmlAtomContent `xml:"content,omitempty"`
}

type xmlAtomContent struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

// buildAtomXML 生成符合 Atom 1.0 规范的 /atom.xml（与 RSS 保持同源 20 篇文章与全文/摘要开关）。
func buildAtomXML(site domain.SiteConfig, posts []domain.Post, now time.Time) ([]byte, error) {
	recent := selectRecentPostsByPublished(posts, feedMaxItems)
	updatedAt := latestFeedUpdatedTime(recent, now)

	entries := make([]xmlAtomEntry, 0, len(recent))
	for _, p := range recent {
		postURL := joinSiteURL(site.SiteURL, p.URLPath())
		pubTime := postDisplayTime(p).UTC()
		modTime := p.ContentUpdatedAt.UTC()
		if modTime.IsZero() {
			modTime = pubTime
		}
		entry := xmlAtomEntry{
			Title:     p.Title,
			ID:        postURL,
			Link:      xmlAtomLink{Href: postURL, Rel: "alternate", Type: "text/html"},
			Published: pubTime.Format(time.RFC3339),
			Updated:   modTime.Format(time.RFC3339),
			Summary:   p.EffectiveSummary(160),
		}
		if site.FeedFullContent {
			entry.Content = &xmlAtomContent{
				Type:  "html",
				Value: p.ContentHTML,
			}
		}
		entries = append(entries, entry)
	}

	authorName := site.AuthorName
	if authorName == "" {
		authorName = site.SiteTitle
	}
	feed := xmlAtomFeed{
		XMLNS:    "http://www.w3.org/2005/Atom",
		Title:    site.SiteTitle,
		Subtitle: site.SiteSubtitle,
		ID:       joinSiteURL(site.SiteURL, "/"),
		Updated:  updatedAt.Format(time.RFC3339),
		Links: []xmlAtomLink{
			{Href: joinSiteURL(site.SiteURL, "/atom.xml"), Rel: "self", Type: "application/atom+xml"},
			{Href: joinSiteURL(site.SiteURL, "/"), Rel: "alternate", Type: "text/html"},
		},
		Author: xmlAtomAuthor{
			Name: authorName,
			URI:  joinSiteURL(site.SiteURL, "/"),
		},
		Entries: entries,
	}

	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(feed); err != nil {
		return nil, fmt.Errorf("编码 atom.xml 失败: %w", err)
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

// selectRecentPostsByPublished 按真实发布时间倒序选取最新 N 篇（不受首页置顶排序干扰）。
func selectRecentPostsByPublished(posts []domain.Post, limit int) []domain.Post {
	if len(posts) == 0 {
		return nil
	}
	cp := make([]domain.Post, len(posts))
	copy(cp, posts)
	sort.Slice(cp, func(i, j int) bool {
		ti := postDisplayTime(cp[i])
		tj := postDisplayTime(cp[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return cp[i].ID > cp[j].ID
	})
	if limit > 0 && len(cp) > limit {
		return cp[:limit]
	}
	return cp
}

// joinSiteURL 基于权威 ZBLOG_SITE_URL 拼接规范绝对 URL。
func joinSiteURL(siteURL, relPath string) string {
	base := strings.TrimRight(strings.TrimSpace(siteURL), "/")
	if relPath == "" || relPath == "/" {
		return base + "/"
	}
	if !strings.HasPrefix(relPath, "/") {
		relPath = "/" + relPath
	}
	return base + relPath
}

// postDisplayTime 返回文章展示及排序所用的有效发布时间（优先 published_at，兜底 created_at）。
func postDisplayTime(p domain.Post) time.Time {
	if p.PublishedAt != nil && !p.PublishedAt.IsZero() {
		return *p.PublishedAt
	}
	if !p.CreatedAt.IsZero() {
		return p.CreatedAt
	}
	return p.ContentUpdatedAt
}

// cleanLLMsInline 清理文本中的换行符与多余空白，避免破坏 Markdown 单行列表或引用块结构。
func cleanLLMsInline(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.Join(strings.Fields(s), " ")
}

// buildLLMsTxt 生成符合 llmstxt.org 规范的全站 /llms.txt 索引文件（即使 0 篇文章也输出非空合法内容）。
func buildLLMsTxt(site domain.SiteConfig, categories []domain.Category, posts []domain.Post, pages []domain.Page) []byte {
	var b strings.Builder

	siteTitle := cleanLLMsInline(site.SiteTitle)
	if siteTitle == "" {
		siteTitle = "zBlog"
	}
	b.WriteString("# ")
	b.WriteString(siteTitle)
	b.WriteByte('\n')

	if desc := cleanLLMsInline(site.SiteDescription); desc != "" {
		b.WriteString("\n> ")
		b.WriteString(desc)
		b.WriteByte('\n')
	}

	b.WriteByte('\n')
	b.WriteString("- 站点地址: ")
	b.WriteString(joinSiteURL(site.SiteURL, "/"))
	b.WriteByte('\n')

	authorName := cleanLLMsInline(site.AuthorName)
	if authorName != "" {
		b.WriteString("- 作者: ")
		b.WriteString(authorName)
		if jobTitle := cleanLLMsInline(site.AuthorJobTitle); jobTitle != "" {
			b.WriteString("（")
			b.WriteString(jobTitle)
			b.WriteString("）")
		}
		b.WriteByte('\n')
	} else if jobTitle := cleanLLMsInline(site.AuthorJobTitle); jobTitle != "" {
		b.WriteString("- 作者头衔: ")
		b.WriteString(jobTitle)
		b.WriteByte('\n')
	}
	if bio := cleanLLMsInline(site.AuthorBio); bio != "" {
		b.WriteString("- 作者简介: ")
		b.WriteString(bio)
		b.WriteByte('\n')
	}
	if len(site.AuthorKnowsAbout) > 0 {
		topics := make([]string, 0, len(site.AuthorKnowsAbout))
		for _, item := range site.AuthorKnowsAbout {
			if clean := cleanLLMsInline(item); clean != "" {
				topics = append(topics, clean)
			}
		}
		if len(topics) > 0 {
			b.WriteString("- 擅长领域: ")
			b.WriteString(strings.Join(topics, ", "))
			b.WriteByte('\n')
		}
	}

	b.WriteString("- [RSS 订阅](")
	b.WriteString(joinSiteURL(site.SiteURL, "/rss.xml"))
	b.WriteString(")\n")
	b.WriteString("- [Atom 订阅](")
	b.WriteString(joinSiteURL(site.SiteURL, "/atom.xml"))
	b.WriteString(")\n")
	b.WriteString("- [Sitemap 站点地图](")
	b.WriteString(joinSiteURL(site.SiteURL, "/sitemap.xml"))
	b.WriteString(")\n")

	if len(categories) > 0 {
		b.WriteString("\n## 分类目录\n\n")
		seenCat := make(map[string]struct{}, len(categories))
		var writeCat func(c domain.Category, indent string)
		writeCat = func(c domain.Category, indent string) {
			if c.Slug == "" {
				return
			}
			if _, ok := seenCat[c.Slug]; ok {
				return
			}
			seenCat[c.Slug] = struct{}{}
			catName := cleanLLMsInline(c.Name)
			if catName == "" {
				catName = c.Slug
			}
			catURL := joinSiteURL(site.SiteURL, c.URLPath())
			b.WriteString(indent)
			b.WriteString("- [")
			b.WriteString(catName)
			b.WriteString("](")
			b.WriteString(catURL)
			b.WriteByte(')')
			if desc := cleanLLMsInline(c.Description); desc != "" {
				b.WriteString(": ")
				b.WriteString(desc)
			}
			b.WriteByte('\n')
			for _, child := range c.Children {
				writeCat(child, "  ")
			}
		}
		for _, c := range categories {
			indent := ""
			if c.IsChild() {
				indent = "  "
			}
			writeCat(c, indent)
		}
	}

	// 过滤草稿文章，按传入顺序输出已发布文章索引。
	var publishedPosts []domain.Post
	for _, p := range posts {
		if p.Status == domain.StatusDraft {
			continue
		}
		publishedPosts = append(publishedPosts, p)
	}
	if len(publishedPosts) > 0 {
		b.WriteString("\n## 文章索引\n\n")
		for _, p := range publishedPosts {
			title := cleanLLMsInline(p.Title)
			if title == "" {
				title = p.Slug
			}
			htmlURL := joinSiteURL(site.SiteURL, p.URLPath())
			mdURL := joinSiteURL(site.SiteURL, p.MarkdownURLPath())
			summary := cleanLLMsInline(p.EffectiveSummary(120))

			b.WriteString("- [")
			b.WriteString(title)
			b.WriteString("](")
			b.WriteString(htmlURL)
			b.WriteString(") ([Markdown](")
			b.WriteString(mdURL)
			b.WriteString("))")
			if summary != "" {
				b.WriteString(": ")
				b.WriteString(summary)
			}
			b.WriteByte('\n')
		}
	}

	var publishedPages []domain.Page
	for _, pg := range pages {
		if pg.Status == domain.StatusDraft {
			continue
		}
		publishedPages = append(publishedPages, pg)
	}
	if len(publishedPages) > 0 {
		b.WriteString("\n## 独立页面\n\n")
		for _, pg := range publishedPages {
			title := cleanLLMsInline(pg.Title)
			if title == "" {
				title = pg.Slug
			}
			pageURL := joinSiteURL(site.SiteURL, pg.URLPath())
			b.WriteString("- [")
			b.WriteString(title)
			b.WriteString("](")
			b.WriteString(pageURL)
			b.WriteString(")\n")
		}
	}

	return []byte(b.String())
}

// buildPostMarkdown 生成供 AI/LLM 消费的文章纯 Markdown 镜像文件（含 YAML Frontmatter 与正文）。
func buildPostMarkdown(site domain.SiteConfig, post domain.Post) []byte {
	var b strings.Builder

	author := cleanLLMsInline(site.AuthorName)
	if author == "" {
		author = cleanLLMsInline(site.SiteTitle)
	}
	if author == "" {
		author = "zBlog"
	}

	pubTime := postDisplayTime(post).UTC()
	modTime := post.ContentUpdatedAt.UTC()
	if modTime.IsZero() {
		modTime = pubTime
	}

	var datePublished, dateModified string
	if !pubTime.IsZero() {
		datePublished = pubTime.Format(time.RFC3339)
	}
	if !modTime.IsZero() {
		dateModified = modTime.Format(time.RFC3339)
	}

	var catName string
	if post.Category != nil {
		catName = cleanLLMsInline(post.Category.FullName())
	}

	summary := cleanLLMsInline(post.EffectiveSummary(160))

	b.WriteString("---\n")
	b.WriteString("title: ")
	b.WriteString(strconv.Quote(cleanLLMsInline(post.Title)))
	b.WriteByte('\n')
	b.WriteString("url: ")
	b.WriteString(strconv.Quote(joinSiteURL(site.SiteURL, post.URLPath())))
	b.WriteByte('\n')
	b.WriteString("markdown_url: ")
	b.WriteString(strconv.Quote(joinSiteURL(site.SiteURL, post.MarkdownURLPath())))
	b.WriteByte('\n')
	b.WriteString("author: ")
	b.WriteString(strconv.Quote(author))
	b.WriteByte('\n')
	b.WriteString("date_published: ")
	b.WriteString(strconv.Quote(datePublished))
	b.WriteByte('\n')
	b.WriteString("date_modified: ")
	b.WriteString(strconv.Quote(dateModified))
	b.WriteByte('\n')
	b.WriteString("category: ")
	b.WriteString(strconv.Quote(catName))
	b.WriteByte('\n')

	var validTags []string
	for _, t := range post.Tags {
		if name := cleanLLMsInline(t.Name); name != "" {
			validTags = append(validTags, name)
		}
	}
	if len(validTags) == 0 {
		b.WriteString("tags: []\n")
	} else {
		b.WriteString("tags:\n")
		for _, tag := range validTags {
			b.WriteString("  - ")
			b.WriteString(strconv.Quote(tag))
			b.WriteByte('\n')
		}
	}

	b.WriteString("summary: ")
	b.WriteString(strconv.Quote(summary))
	b.WriteByte('\n')
	b.WriteString("license: ")
	b.WriteString(strconv.Quote("CC BY-NC-SA 4.0"))
	b.WriteByte('\n')
	b.WriteString("---\n\n")

	trimmedMD := strings.TrimSpace(post.ContentMD)
	if !strings.HasPrefix(trimmedMD, "# ") {
		b.WriteString("# ")
		b.WriteString(cleanLLMsInline(post.Title))
		b.WriteString("\n\n")
	}
	if trimmedMD != "" {
		b.WriteString(post.ContentMD)
		if !strings.HasSuffix(post.ContentMD, "\n") {
			b.WriteByte('\n')
		}
	}

	return []byte(b.String())
}

// stripInvalidXML10Chars 过滤 XML 1.0 禁止出现的控制字符与无效 UTF-8，确保 CDATA 块可被标准解析器无损反序列化。
func stripInvalidXML10Chars(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == 0x09 || r == 0x0A || r == 0x0D ||
			(r >= 0x20 && r <= 0xD7FF) ||
			(r >= 0xE000 && r <= 0xFFFD) ||
			(r >= 0x10000 && r <= 0x10FFFF) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
