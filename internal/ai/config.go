package ai

import (
	"log/slog"
	"strings"

	"zblog/internal/config"
	"zblog/internal/domain"
)

const (
	// ConfigSourceNone 表示对应字段尚未配置。
	ConfigSourceNone = "none"
	// ConfigSourceDB 表示对应字段来源于数据库 settings 表。
	ConfigSourceDB = "db"
	// ConfigSourceEnv 表示对应字段来源于进程环境变量（优先级最高，后台只读）。
	ConfigSourceEnv = "env"
)

// ResolveConfig 按「环境变量优先于 AES-GCM 加密落库配置」规则解析生效 AI 配置与脱敏展示视图。
// 若数据库加密密钥无法解密（例如迁移 DB 未携带原 secret.key），仅记告警并降级视为未配置，绝不阻塞启动。
func ResolveConfig(
	envCfg *config.Config,
	dbSettings map[string]string,
	cipher domain.SecretCipher,
	logger *slog.Logger,
) (domain.AISuggestionConfig, domain.AISettingsView) {
	if logger == nil {
		logger = slog.Default()
	}

	var envBaseURL, envAPIKey, envModel string
	if envCfg != nil {
		envBaseURL = strings.TrimRight(strings.TrimSpace(envCfg.AIBaseURL), "/")
		envAPIKey = strings.TrimSpace(envCfg.AIAPIKey)
		envModel = strings.TrimSpace(envCfg.AIModel)
	}

	var dbBaseURL, dbAPIKeyEnc, dbModel string
	if dbSettings != nil {
		dbBaseURL = strings.TrimRight(strings.TrimSpace(dbSettings[domain.SettingAIBaseURL]), "/")
		dbAPIKeyEnc = strings.TrimSpace(dbSettings[domain.SettingAIAPIKeyEnc])
		dbModel = strings.TrimSpace(dbSettings[domain.SettingAIModel])
	}

	// 1. 解析 BaseURL（环境变量优先）。
	baseURL := ""
	baseURLSource := ConfigSourceNone
	if envBaseURL != "" {
		baseURL = envBaseURL
		baseURLSource = ConfigSourceEnv
	} else if dbBaseURL != "" {
		baseURL = dbBaseURL
		baseURLSource = ConfigSourceDB
	}

	// 2. 解析 Model（环境变量优先）。
	model := ""
	modelSource := ConfigSourceNone
	if envModel != "" {
		model = envModel
		modelSource = ConfigSourceEnv
	} else if dbModel != "" {
		model = dbModel
		modelSource = ConfigSourceDB
	}

	// 3. 解析 API Key（环境变量优先；DB 密文经 AES-GCM 解密，解密失败平滑降级）。
	apiKey := ""
	apiKeySource := ConfigSourceNone
	if envAPIKey != "" {
		apiKey = envAPIKey
		apiKeySource = ConfigSourceEnv
	} else if dbAPIKeyEnc != "" {
		if cipher == nil {
			logger.Warn("检测到数据库 AI 加密密钥但未注入 SecretCipher，已降级视为未配置")
		} else if plain, err := cipher.Decrypt(dbAPIKeyEnc); err != nil {
			logger.Warn("解密数据库 AI API Key 失败（可能更换或遗失 secret.key），已降级视为未配置", "err", err)
		} else if trimmed := strings.TrimSpace(plain); trimmed != "" {
			apiKey = trimmed
			apiKeySource = ConfigSourceDB
		}
	}

	enabled := baseURL != "" && domain.ValidateAIBaseURL(baseURL) == nil && model != ""

	resolved := domain.AISuggestionConfig{
		BaseURL: baseURL,
		APIKey:  apiKey,
		Model:   model,
	}
	view := domain.AISettingsView{
		Enabled:          enabled,
		BaseURL:          baseURL,
		BaseURLSource:    baseURLSource,
		Model:            model,
		ModelSource:      modelSource,
		APIKeyConfigured: apiKey != "",
		APIKeyMask:       domain.MaskSecret(apiKey),
		APIKeySource:     apiKeySource,
	}
	return resolved, view
}
