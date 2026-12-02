package domain

import (
	"errors"
	"fmt"
)

// 领域层统一哨兵错误定义。
var (
	// ErrNotFound 表示请求的实体不存在。
	ErrNotFound = errors.New("资源不存在")
	// ErrConflict 表示唯一键冲突（如重复 Slug、分类名或标签名）。
	ErrConflict = errors.New("资源已存在或发生冲突")
	// ErrValidation 表示输入参数或实体字段校验失败。
	ErrValidation = errors.New("参数校验失败")
	// ErrUnauthorized 表示未登录、会话失效或密码错误。
	ErrUnauthorized = errors.New("未授权访问")
	// ErrRateLimited 表示触发访问或登录频率限制。
	ErrRateLimited = errors.New("请求过于频繁，请稍后再试")
	// ErrReservedSlug 表示独立页 Slug 命中系统保留字。
	ErrReservedSlug = errors.New("该路径为系统保留字，禁止占用")
	// ErrAINotConfigured 表示未配置有效的 OpenAI 兼容 AI 端点或模型。
	ErrAINotConfigured = errors.New("尚未配置 AI SEO 辅助服务")
	// ErrInvalidMedia 表示上传文件类型不合法或文件头校验不通过。
	ErrInvalidMedia = errors.New("不支持的文件类型或文件已损坏")
	// ErrImageTooLarge 表示上传文件体积或图片像素分辨率超过安全上限。
	ErrImageTooLarge = errors.New("文件体积或图片分辨率超出限制")
	// ErrSetupCompleted 表示管理员账号已初始化，禁止重复执行初始化向导。
	ErrSetupCompleted = errors.New("系统已完成初始化")
	// ErrForbidden 表示无权访问或用户账号已被禁用。
	ErrForbidden = errors.New("无权访问或账号已禁用")
	// ErrSMTPNotConfigured 表示未配置或未启用可用的 SMTP 邮件渠道。
	ErrSMTPNotConfigured = errors.New("未配置或未启用 SMTP 邮件渠道")
	// ErrRegistrationClosed 表示站点当前已关闭新用户注册。
	ErrRegistrationClosed = errors.New("站点已关闭新用户注册")
)

// ValidationError 封装带字段说明的参数校验错误，支持 errors.Is(err, ErrValidation)。
type ValidationError struct {
	Field   string
	Message string
}

// Error 返回可读的中文错误说明。
func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return fmt.Sprintf("%s: %s", e.Field, e.Message)
}

// Unwrap 使 ValidationError 兼容 ErrValidation 哨兵匹配。
func (e *ValidationError) Unwrap() error {
	return ErrValidation
}

// NewValidationError 构造带字段名的校验错误。
func NewValidationError(field, message string) error {
	return &ValidationError{
		Field:   field,
		Message: message,
	}
}
