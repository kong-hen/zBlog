package admin_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"zblog/internal/domain"
)

func TestSettingsAuthorEEAT_ReadWriteCompatAndValidation(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 1. 初始 GET /api/settings：author_job_title 为空，author_knows_about 必须是非 nil 空数组 []。
	recInit := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/settings", nil, cookie)
	if recInit.Code != http.StatusOK {
		t.Fatalf("GET /api/settings 失败: %d %s", recInit.Code, recInit.Body.String())
	}
	var rawInit map[string]any
	if err := json.Unmarshal(recInit.Body.Bytes(), &rawInit); err != nil {
		t.Fatalf("解析初始 settings JSON 失败: %v", err)
	}
	siteMap, ok := rawInit["site"].(map[string]any)
	if !ok {
		t.Fatalf("响应缺少 site 对象: %#v", rawInit)
	}
	knowsInit, ok := siteMap["author_knows_about"].([]any)
	if !ok || len(knowsInit) != 0 {
		t.Fatalf("默认 author_knows_about 必须是非 nil 空数组 []，实际: %#v", siteMap["author_knows_about"])
	}
	if jt, _ := siteMap["author_job_title"].(string); jt != "" {
		t.Fatalf("默认 author_job_title 应为空，实际: %q", jt)
	}

	// 2. PUT /api/settings 保存新字段并验证去重清洗与持久化。
	beforeBuilds := env.ssg.eventCount()
	recSave := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":         "GEO 测试站点",
		"author_job_title":   "  独立开发者 & Go 架构师  ",
		"author_knows_about": []string{" Go ", "SQLite", "go", "", "GEO 结构化数据"},
	}, cookie)
	if recSave.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings 保存失败: %d %s", recSave.Code, recSave.Body.String())
	}
	if env.ssg.eventCount() <= beforeBuilds {
		t.Errorf("更新作者 E-E-A-T 配置应触发全量重建")
	}

	var saveResp struct {
		Site domain.SiteConfig `json:"site"`
	}
	if err := json.Unmarshal(recSave.Body.Bytes(), &saveResp); err != nil {
		t.Fatalf("解析保存响应失败: %v", err)
	}
	if saveResp.Site.AuthorJobTitle != "独立开发者 & Go 架构师" {
		t.Errorf("AuthorJobTitle 不符预期: %q", saveResp.Site.AuthorJobTitle)
	}
	wantKnows := []string{"Go", "SQLite", "GEO 结构化数据"}
	if !slices.Equal(saveResp.Site.AuthorKnowsAbout, wantKnows) {
		t.Errorf("AuthorKnowsAbout 不符预期: got=%#v want=%#v", saveResp.Site.AuthorKnowsAbout, wantKnows)
	}

	// 核对底层 DB 以 JSON 数组形式持久化。
	kv, err := env.store.GetSettings(t.Context())
	if err != nil {
		t.Fatalf("读取 DB settings 失败: %v", err)
	}
	if kv[domain.SettingAuthorJobTitle] != "独立开发者 & Go 架构师" {
		t.Errorf("DB author_job_title 不符: %q", kv[domain.SettingAuthorJobTitle])
	}
	if kv[domain.SettingAuthorKnowsAbout] != `["Go","SQLite","GEO 结构化数据"]` {
		t.Errorf("DB author_knows_about 应为 JSON 数组，实际: %q", kv[domain.SettingAuthorKnowsAbout])
	}

	// 3. 向后兼容：旧客户端 PUT 请求不传 author_job_title 与 author_knows_about，不得清空已有 DB 值。
	recCompat := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title": "旧客户端局部更新",
	}, cookie)
	if recCompat.Code != http.StatusOK {
		t.Fatalf("旧客户端兼容 PUT 失败: %d %s", recCompat.Code, recCompat.Body.String())
	}
	var compatResp struct {
		Site domain.SiteConfig `json:"site"`
	}
	_ = json.Unmarshal(recCompat.Body.Bytes(), &compatResp)
	if compatResp.Site.AuthorJobTitle != "独立开发者 & Go 架构师" {
		t.Errorf("未传 author_job_title 时不应清空已有值: %q", compatResp.Site.AuthorJobTitle)
	}
	if !slices.Equal(compatResp.Site.AuthorKnowsAbout, wantKnows) {
		t.Errorf("未传 author_knows_about 时不应清空已有值: %#v", compatResp.Site.AuthorKnowsAbout)
	}

	// 4. 非法输入校验拦截。
	badCases := []struct {
		name    string
		payload map[string]any
	}{
		{
			name:    "author_job_title 含换行符",
			payload: map[string]any{"author_job_title": "Senior\nEngineer"},
		},
		{
			name:    "author_job_title 超出 80 rune",
			payload: map[string]any{"author_job_title": strings.Repeat("师", 81)},
		},
		{
			name:    "author_knows_about 含控制字符",
			payload: map[string]any{"author_knows_about": []string{"Go", "bad\nitem"}},
		},
	}
	for _, tc := range badCases {
		recBad := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", tc.payload, cookie)
		if recBad.Code != http.StatusBadRequest {
			t.Errorf("%s 应返回 400，实际 %d (%s)", tc.name, recBad.Code, recBad.Body.String())
		}
	}

	// 5. 显式传入空值与空数组应允许清空并保持 JSON 非 nil 数组 []。
	recClear := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"author_job_title":   "",
		"author_knows_about": []string{},
	}, cookie)
	if recClear.Code != http.StatusOK {
		t.Fatalf("清空作者 E-E-A-T 字段失败: %d %s", recClear.Code, recClear.Body.String())
	}
	var rawClear map[string]any
	_ = json.Unmarshal(recClear.Body.Bytes(), &rawClear)
	clearSite := rawClear["site"].(map[string]any)
	if clearSite["author_job_title"] != "" {
		t.Errorf("清空后 author_job_title 应为空: %v", clearSite["author_job_title"])
	}
	if arr, ok := clearSite["author_knows_about"].([]any); !ok || len(arr) != 0 {
		t.Errorf("清空后 author_knows_about 应为非 nil 空数组 []: %#v", clearSite["author_knows_about"])
	}
}
