-- 003_users_likes.sql: 新增注册用户、用户会话、邮箱验证码、文章点赞表，并扩展评论用户绑定字段

-- 1. 注册用户表（用户名与邮箱大小写不敏感唯一）
CREATE TABLE IF NOT EXISTS users (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    username      TEXT     NOT NULL UNIQUE COLLATE NOCASE,
    email         TEXT     NOT NULL UNIQUE COLLATE NOCASE,
    nickname      TEXT     NOT NULL,
    avatar        TEXT     NOT NULL DEFAULT '',
    website       TEXT     NOT NULL DEFAULT '',
    bio           TEXT     NOT NULL DEFAULT '',
    password_hash TEXT     NOT NULL,
    status        TEXT     NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    last_login_at DATETIME,
    created_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_users_status_created ON users (status, created_at DESC);

-- 2. 用户服务端会话表（仅存 Token 的 SHA-256 哈希）
CREATE TABLE IF NOT EXISTS user_sessions (
    token_hash TEXT PRIMARY KEY,
    user_id    INTEGER  NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    user_agent TEXT     NOT NULL DEFAULT '',
    ip_addr    TEXT     NOT NULL DEFAULT '',
    expires_at DATETIME NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_user_sessions_user    ON user_sessions (user_id);
CREATE INDEX IF NOT EXISTS idx_user_sessions_expires ON user_sessions (expires_at);

-- 3. 邮箱验证码表（仅存验证码 SHA-256 哈希与尝试次数）
CREATE TABLE IF NOT EXISTS email_verification_codes (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    email      TEXT     NOT NULL COLLATE NOCASE,
    purpose    TEXT     NOT NULL DEFAULT 'register' CHECK (purpose IN ('register')),
    code_hash  TEXT     NOT NULL,
    attempts   INTEGER  NOT NULL DEFAULT 0,
    expires_at DATETIME NOT NULL,
    used_at    DATETIME,
    ip_addr    TEXT     NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_email_codes_lookup  ON email_verification_codes (email, purpose, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_email_codes_expires ON email_verification_codes (expires_at);

-- 4. 用户文章点赞关联表（联合主键防重复点赞）
CREATE TABLE IF NOT EXISTS post_likes (
    user_id    INTEGER  NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    post_id    INTEGER  NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (user_id, post_id)
);

CREATE INDEX IF NOT EXISTS idx_post_likes_post ON post_likes (post_id);

-- 5. 评论表扩展用户绑定与头像快照列
ALTER TABLE comments ADD COLUMN user_id INTEGER REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE comments ADD COLUMN author_avatar TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_comments_user ON comments (user_id);
