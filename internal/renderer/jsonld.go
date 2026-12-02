package renderer

import (
	"encoding/json"
	"html/template"
	"strings"
	"time"

	"zblog/internal/domain"
)

const defaultPostLicenseURL = "https://creativecommons.org/licenses/by-nc-sa/4.0/"

// jsonLDEnvelope 表示符合 Schema.org 规范的单 @graph JSON-LD 根对象。
type jsonLDEnvelope struct {
	Context string `json:"@context"`
	Graph   []any  `json:"@graph"`
}

type jsonLDRef struct {
	ID string `json:"@id"`
}

type jsonLDImageObject struct {
	Type   string `json:"@type"`
	URL    string `json:"url"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

type jsonLDPerson struct {
	Type        string   `json:"@type"`
	ID          string   `json:"@id"`
	Name        string   `json:"name"`
	URL         string   `json:"url,omitempty"`
	Description string   `json:"description,omitempty"`
	Image       string   `json:"image,omitempty"`
	JobTitle    string   `json:"jobTitle,omitempty"`
	KnowsAbout  []string `json:"knowsAbout,omitempty"`
	SameAs      []string `json:"sameAs,omitempty"`
}

type jsonLDThing struct {
	Type string `json:"@type"`
	Name string `json:"name"`
}

type jsonLDAnswer struct {
	Type string `json:"@type"`
	Text string `json:"text"`
}

type jsonLDQuestion struct {
	Type           string       `json:"@type"`
	Name           string       `json:"name"`
	AcceptedAnswer jsonLDAnswer `json:"acceptedAnswer"`
}

type jsonLDFAQPage struct {
	Type       string           `json:"@type"`
	ID         string           `json:"@id,omitempty"`
	MainEntity []jsonLDQuestion `json:"mainEntity"`
}

type jsonLDEntryPoint struct {
	Type        string `json:"@type"`
	URLTemplate string `json:"urlTemplate"`
}

type jsonLDSearchAction struct {
	Type       string           `json:"@type"`
	Target     jsonLDEntryPoint `json:"target"`
	QueryInput string           `json:"query-input"`
}

type jsonLDWebSite struct {
	Type            string              `json:"@type"`
	ID              string              `json:"@id"`
	URL             string              `json:"url,omitempty"`
	Name            string              `json:"name"`
	Description     string              `json:"description,omitempty"`
	InLanguage      string              `json:"inLanguage"`
	Publisher       *jsonLDRef          `json:"publisher,omitempty"`
	PotentialAction *jsonLDSearchAction `json:"potentialAction,omitempty"`
}

type jsonLDMainEntity struct {
	Type string `json:"@type"`
	ID   string `json:"@id"`
}

type jsonLDBlogPosting struct {
	Type             string             `json:"@type"`
	ID               string             `json:"@id"`
	Headline         string             `json:"headline"`
	Description      string             `json:"description,omitempty"`
	Abstract         string             `json:"abstract,omitempty"`
	URL              string             `json:"url,omitempty"`
	MainEntityOfPage *jsonLDMainEntity  `json:"mainEntityOfPage,omitempty"`
	DatePublished    string             `json:"datePublished,omitempty"`
	DateModified     string             `json:"dateModified,omitempty"`
	Author           *jsonLDRef         `json:"author,omitempty"`
	Publisher        *jsonLDRef         `json:"publisher,omitempty"`
	IsPartOf         *jsonLDRef         `json:"isPartOf,omitempty"`
	License          string             `json:"license,omitempty"`
	InLanguage       string             `json:"inLanguage"`
	WordCount        int                `json:"wordCount,omitempty"`
	ArticleSection   string             `json:"articleSection,omitempty"`
	Keywords         []string           `json:"keywords,omitempty"`
	About            []jsonLDThing      `json:"about,omitempty"`
	Image            *jsonLDImageObject `json:"image,omitempty"`
}

type jsonLDWebPage struct {
	Type         string     `json:"@type"`
	ID           string     `json:"@id"`
	URL          string     `json:"url,omitempty"`
	Name         string     `json:"name"`
	Description  string     `json:"description,omitempty"`
	DateModified string     `json:"dateModified,omitempty"`
	InLanguage   string     `json:"inLanguage"`
	IsPartOf     *jsonLDRef `json:"isPartOf,omitempty"`
}

type jsonLDListItem struct {
	Type     string `json:"@type"`
	Position int    `json:"position"`
	Name     string `json:"name"`
	Item     string `json:"item,omitempty"`
}

type jsonLDBreadcrumbList struct {
	Type            string           `json:"@type"`
	ID              string           `json:"@id,omitempty"`
	ItemListElement []jsonLDListItem `json:"itemListElement"`
}

func buildCommonGraph(base domain.BasePageData) ([]any, string, string) {
	siteURL := strings.TrimRight(strings.TrimSpace(base.Site.SiteURL), "/")
	authorID := siteURL + "/#author"
	websiteID := siteURL + "/#website"

	sameAs := mergedAuthorLinks(base.Site)
	knowsAbout := make([]string, 0, len(base.Site.AuthorKnowsAbout))
	for _, item := range base.Site.AuthorKnowsAbout {
		if v := strings.TrimSpace(item); v != "" {
			knowsAbout = append(knowsAbout, v)
		}
	}

	person := jsonLDPerson{
		Type:        "Person",
		ID:          authorID,
		Name:        base.Site.AuthorName,
		URL:         absURL(siteURL, "/"),
		Description: base.Site.AuthorBio,
		Image:       absURL(siteURL, base.Site.AuthorAvatar),
		JobTitle:    strings.TrimSpace(base.Site.AuthorJobTitle),
		KnowsAbout:  knowsAbout,
		SameAs:      sameAs,
	}

	var searchAction *jsonLDSearchAction
	if siteURL != "" {
		searchAction = &jsonLDSearchAction{
			Type: "SearchAction",
			Target: jsonLDEntryPoint{
				Type:        "EntryPoint",
				URLTemplate: siteURL + "/search/?q={search_term_string}",
			},
			QueryInput: "required name=search_term_string",
		}
	}

	website := jsonLDWebSite{
		Type:            "WebSite",
		ID:              websiteID,
		URL:             absURL(siteURL, "/"),
		Name:            base.Site.SiteTitle,
		Description:     base.Site.SiteDescription,
		InLanguage:      "zh-CN",
		Publisher:       &jsonLDRef{ID: authorID},
		PotentialAction: searchAction,
	}

	return []any{person, website}, authorID, websiteID
}

func buildBreadcrumbNode(siteURL, canonical string, items []domain.BreadcrumbItem) *jsonLDBreadcrumbList {
	if len(items) == 0 {
		return nil
	}
	list := make([]jsonLDListItem, 0, len(items))
	for _, it := range items {
		name := strings.TrimSpace(it.Name)
		if name == "" {
			continue
		}
		itemURL := ""
		if strings.TrimSpace(it.URL) != "" {
			itemURL = absURL(siteURL, it.URL)
		}
		list = append(list, jsonLDListItem{
			Type:     "ListItem",
			Position: len(list) + 1,
			Name:     name,
			Item:     itemURL,
		})
	}
	if len(list) == 0 {
		return nil
	}
	id := ""
	if canonical != "" {
		id = canonical + "#breadcrumb"
	}
	return &jsonLDBreadcrumbList{
		Type:            "BreadcrumbList",
		ID:              id,
		ItemListElement: list,
	}
}

func buildHomeJSONLD(data domain.HomePageData) (template.JS, error) {
	graph, _, websiteID := buildCommonGraph(data.BasePageData)
	canonical := data.BasePageData.Meta.Canonical
	if canonical != "" {
		graph = append(graph, jsonLDWebPage{
			Type:        "CollectionPage",
			ID:          canonical + "#webpage",
			URL:         canonical,
			Name:        data.BasePageData.Meta.Title,
			Description: data.BasePageData.Meta.Description,
			InLanguage:  "zh-CN",
			IsPartOf:    &jsonLDRef{ID: websiteID},
		})
	}
	return marshalJSONLD(graph)
}

func buildPostJSONLD(data domain.PostPageData) (template.JS, error) {
	graph, authorID, websiteID := buildCommonGraph(data.BasePageData)
	siteURL := strings.TrimRight(strings.TrimSpace(data.BasePageData.Site.SiteURL), "/")
	canonical := data.BasePageData.Meta.Canonical
	if canonical == "" {
		canonical = absURL(siteURL, data.Post.URLPath())
	}

	var datePublished string
	if data.Post.PublishedAt != nil && !data.Post.PublishedAt.IsZero() {
		datePublished = data.Post.PublishedAt.UTC().Format(time.RFC3339)
	}
	var dateModified string
	if !data.Post.ContentUpdatedAt.IsZero() {
		dateModified = data.Post.ContentUpdatedAt.UTC().Format(time.RFC3339)
	} else if datePublished != "" {
		dateModified = datePublished
	}

	desc := strings.TrimSpace(data.BasePageData.Meta.Description)
	if desc == "" {
		desc = data.Post.EffectiveSEODescription()
	}

	var section string
	if data.Post.Category != nil {
		section = data.Post.Category.Name
	}

	var keywords []string
	for _, t := range data.Post.Tags {
		if name := strings.TrimSpace(t.Name); name != "" {
			keywords = append(keywords, name)
		}
	}

	var imgObj *jsonLDImageObject
	if c := data.Post.PrimaryCover(); c != nil {
		imgObj = &jsonLDImageObject{
			Type:   "ImageObject",
			URL:    absURL(siteURL, c.URL),
			Width:  c.Width,
			Height: c.Height,
		}
	} else if og := strings.TrimSpace(data.BasePageData.Meta.OGImage); og != "" {
		imgObj = &jsonLDImageObject{
			Type:   "ImageObject",
			URL:    absURL(siteURL, og),
			Width:  data.BasePageData.Meta.OGImageWidth,
			Height: data.BasePageData.Meta.OGImageHeight,
		}
	}

	var about []jsonLDThing
	aboutSeen := make(map[string]struct{})
	addAbout := func(raw string) {
		name := strings.TrimSpace(raw)
		if name == "" {
			return
		}
		key := strings.ToLower(name)
		if _, exists := aboutSeen[key]; exists {
			return
		}
		aboutSeen[key] = struct{}{}
		about = append(about, jsonLDThing{
			Type: "Thing",
			Name: name,
		})
	}
	if data.Post.Category != nil {
		if data.Post.Category.Parent != nil {
			addAbout(data.Post.Category.Parent.Name)
		}
		addAbout(data.Post.Category.Name)
	}
	for _, t := range data.Post.Tags {
		addAbout(t.Name)
	}

	var isPartOf *jsonLDRef
	if websiteID != "" {
		isPartOf = &jsonLDRef{ID: websiteID}
	}

	article := jsonLDBlogPosting{
		Type:        "BlogPosting",
		ID:          canonical + "#article",
		Headline:    data.Post.Title,
		Description: desc,
		Abstract:    strings.TrimSpace(data.Post.Summary),
		URL:         canonical,
		MainEntityOfPage: &jsonLDMainEntity{
			Type: "WebPage",
			ID:   canonical,
		},
		DatePublished:  datePublished,
		DateModified:   dateModified,
		Author:         &jsonLDRef{ID: authorID},
		Publisher:      &jsonLDRef{ID: authorID},
		IsPartOf:       isPartOf,
		License:        defaultPostLicenseURL,
		InLanguage:     "zh-CN",
		WordCount:      data.Post.WordCount,
		ArticleSection: section,
		Keywords:       keywords,
		About:          about,
		Image:          imgObj,
	}
	graph = append(graph, article)

	if faqs := extractFAQsFromMarkdown(data.Post.ContentMD); len(faqs) > 0 {
		questions := make([]jsonLDQuestion, 0, len(faqs))
		for _, item := range faqs {
			questions = append(questions, jsonLDQuestion{
				Type: "Question",
				Name: item.Question,
				AcceptedAnswer: jsonLDAnswer{
					Type: "Answer",
					Text: item.Answer,
				},
			})
		}
		faqID := ""
		if canonical != "" {
			faqID = canonical + "#faq"
		}
		graph = append(graph, jsonLDFAQPage{
			Type:       "FAQPage",
			ID:         faqID,
			MainEntity: questions,
		})
	}

	if bc := buildBreadcrumbNode(siteURL, canonical, data.BasePageData.Breadcrumbs); bc != nil {
		graph = append(graph, bc)
	}
	return marshalJSONLD(graph)
}

func buildCollectionJSONLD(base domain.BasePageData) (template.JS, error) {
	graph, _, websiteID := buildCommonGraph(base)
	siteURL := strings.TrimRight(strings.TrimSpace(base.Site.SiteURL), "/")
	canonical := base.Meta.Canonical
	if canonical != "" {
		graph = append(graph, jsonLDWebPage{
			Type:        "CollectionPage",
			ID:          canonical + "#webpage",
			URL:         canonical,
			Name:        base.Meta.Title,
			Description: base.Meta.Description,
			InLanguage:  "zh-CN",
			IsPartOf:    &jsonLDRef{ID: websiteID},
		})
	}
	if bc := buildBreadcrumbNode(siteURL, canonical, base.Breadcrumbs); bc != nil {
		graph = append(graph, bc)
	}
	return marshalJSONLD(graph)
}

func buildWebPageJSONLD(base domain.BasePageData, pageURL string, updatedAt time.Time, pageType string) (template.JS, error) {
	graph, _, websiteID := buildCommonGraph(base)
	siteURL := strings.TrimRight(strings.TrimSpace(base.Site.SiteURL), "/")
	targetURL := strings.TrimSpace(pageURL)
	if targetURL == "" {
		targetURL = base.Meta.Canonical
	}
	if pageType == "" {
		pageType = "WebPage"
	}
	var dateMod string
	if !updatedAt.IsZero() {
		dateMod = updatedAt.UTC().Format(time.RFC3339)
	}
	if targetURL != "" {
		graph = append(graph, jsonLDWebPage{
			Type:         pageType,
			ID:           targetURL + "#webpage",
			URL:          targetURL,
			Name:         base.Meta.Title,
			Description:  base.Meta.Description,
			DateModified: dateMod,
			InLanguage:   "zh-CN",
			IsPartOf:     &jsonLDRef{ID: websiteID},
		})
	}
	if bc := buildBreadcrumbNode(siteURL, targetURL, base.Breadcrumbs); bc != nil {
		graph = append(graph, bc)
	}
	return marshalJSONLD(graph)
}

func buildBasicJSONLD(base domain.BasePageData) (template.JS, error) {
	graph, _, _ := buildCommonGraph(base)
	return marshalJSONLD(graph)
}

// marshalJSONLD 使用标准库安全序列化单 @graph JSON-LD，默认转义 <, >, & 并额外处理行分隔符防止脚本注入。
func marshalJSONLD(graph []any) (template.JS, error) {
	raw, err := json.Marshal(jsonLDEnvelope{
		Context: "https://schema.org",
		Graph:   graph,
	})
	if err != nil {
		return "", err
	}
	s := string(raw)
	s = strings.ReplaceAll(s, "\u2028", `\u2028`)
	s = strings.ReplaceAll(s, "\u2029", `\u2029`)
	return template.JS(s), nil
}
