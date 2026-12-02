-- 002_comments_notify.sql: 新增内置评论系统表 comments 与多渠道通知表 notification_channels

-- 1. 内置评论表（支持文章与独立页的两级扁平楼层评论）
CREATE TABLE IF NOT EXISTS comments (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    target_type       TEXT     NOT NULL DEFAULT 'post' CHECK (target_type IN ('post', 'page')),
    target_id         INTEGER  NOT NULL,
    parent_id         INTEGER,
    root_id           INTEGER  NOT NULL DEFAULT 0,
    author_name       TEXT     NOT NULL,
    author_email      TEXT     NOT NULL DEFAULT '',
    author_email_hash TEXT     NOT NULL DEFAULT '',
    author_url        TEXT     NOT NULL DEFAULT '',
    is_admin          INTEGER  NOT NULL DEFAULT 0 CHECK (is_admin IN (0, 1)),
    content_raw       TEXT     NOT NULL,
    content_html      TEXT     NOT NULL,
    status            TEXT     NOT NULL DEFAULT 'approved' CHECK (status IN ('approved', 'pending', 'spam')),
    ip_hash           TEXT     NOT NULL DEFAULT '',
    user_agent        TEXT     NOT NULL DEFAULT '',
    created_at        DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_comments_target_status  ON comments (target_type, target_id, status, created_at);
CREATE INDEX IF NOT EXISTS idx_comments_root           ON comments (root_id, created_at);
CREATE INDEX IF NOT EXISTS idx_comments_status_created ON comments (status, created_at DESC);

-- 2. 多渠道通知配置表（支持多个 Telegram Bot / 企业微信 / SMTP 渠道，凭据采用 AES-256-GCM 密文存库）
CREATE TABLE IF NOT EXISTS notification_channels (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    name             TEXT     NOT NULL,
    type             TEXT     NOT NULL CHECK (type IN ('telegram', 'wecom', 'smtp')),
    enabled          INTEGER  NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    events_json      TEXT     NOT NULL DEFAULT '[]',
    config_encrypted TEXT     NOT NULL,
    created_at       DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at       DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_notify_enabled_type ON notification_channels (enabled, type);
