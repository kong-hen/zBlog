-- 001_init.sql: zBlog 初始数据库结构（严格遵循设计规范第 4 章：9 张精简表，无 comments 表，无 seo_keywords 字段）

-- 1. 分类表（扁平单级）
CREATE TABLE IF NOT EXISTS categories (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT    NOT NULL UNIQUE,
    slug        TEXT    NOT NULL UNIQUE,
    description TEXT    NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 2. 文章表（views/likes 刷盘严禁修改 content_updated_at 与 updated_at）
CREATE TABLE IF NOT EXISTS posts (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    slug               TEXT    NOT NULL UNIQUE,
    title              TEXT    NOT NULL,
    content_md         TEXT    NOT NULL DEFAULT '',
    content_html       TEXT    NOT NULL DEFAULT '',
    toc_json           TEXT    NOT NULL DEFAULT '[]',
    word_count         INTEGER NOT NULL DEFAULT 0,
    reading_time       INTEGER NOT NULL DEFAULT 1,
    summary            TEXT    NOT NULL DEFAULT '',
    card_mode          TEXT    NOT NULL DEFAULT 'default'
                       CHECK (card_mode IN ('default', 'single', 'multiple', 'none')),
    cover_images       TEXT    NOT NULL DEFAULT '[]',
    category_id        INTEGER REFERENCES categories(id) ON DELETE SET NULL,
    status             TEXT    NOT NULL DEFAULT 'draft'
                       CHECK (status IN ('draft', 'published')),
    is_pinned          INTEGER NOT NULL DEFAULT 0 CHECK (is_pinned IN (0, 1)),
    is_carousel        INTEGER NOT NULL DEFAULT 0 CHECK (is_carousel IN (0, 1)),
    is_featured        INTEGER NOT NULL DEFAULT 0 CHECK (is_featured IN (0, 1)),
    seo_title          TEXT    NOT NULL DEFAULT '',
    seo_description    TEXT    NOT NULL DEFAULT '',
    views              INTEGER NOT NULL DEFAULT 0,
    likes              INTEGER NOT NULL DEFAULT 0,
    published_at       DATETIME,
    content_updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_posts_list     ON posts (status, is_pinned DESC, published_at DESC);
CREATE INDEX IF NOT EXISTS idx_posts_category ON posts (category_id, status, published_at DESC);
CREATE INDEX IF NOT EXISTS idx_posts_carousel ON posts (status, is_carousel, published_at DESC);
CREATE INDEX IF NOT EXISTS idx_posts_featured ON posts (status, is_featured, published_at DESC);
CREATE INDEX IF NOT EXISTS idx_posts_hot      ON posts (status, views DESC, published_at DESC);

-- 3. 标签与多对多关联表
CREATE TABLE IF NOT EXISTS tags (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT    NOT NULL UNIQUE,
    slug       TEXT    NOT NULL UNIQUE,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS post_tags (
    post_id INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    tag_id  INTEGER NOT NULL REFERENCES tags(id)  ON DELETE CASCADE,
    PRIMARY KEY (post_id, tag_id)
);

CREATE INDEX IF NOT EXISTS idx_post_tags_tag ON post_tags (tag_id, post_id);

-- 4. 独立页面表（/archives/ 为系统聚合页，不存入此表）
CREATE TABLE IF NOT EXISTS pages (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    slug               TEXT    NOT NULL UNIQUE,
    title              TEXT    NOT NULL,
    content_md         TEXT    NOT NULL DEFAULT '',
    content_html       TEXT    NOT NULL DEFAULT '',
    toc_json           TEXT    NOT NULL DEFAULT '[]',
    template           TEXT    NOT NULL DEFAULT 'page' CHECK (template IN ('page', 'links')),
    status             TEXT    NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'published')),
    seo_title          TEXT    NOT NULL DEFAULT '',
    seo_description    TEXT    NOT NULL DEFAULT '',
    sort_order         INTEGER NOT NULL DEFAULT 0,
    show_in_nav        INTEGER NOT NULL DEFAULT 1 CHECK (show_in_nav IN (0, 1)),
    content_updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 5. 友情链接表（仅后台维护）
CREATE TABLE IF NOT EXISTS links (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT    NOT NULL,
    url         TEXT    NOT NULL,
    avatar      TEXT    NOT NULL DEFAULT '',
    description TEXT    NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    is_active   INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 6. 媒体资源表（按完整 64 位 SHA-256 去重）
CREATE TABLE IF NOT EXISTS media (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    hash         TEXT    NOT NULL UNIQUE,
    filename     TEXT    NOT NULL,
    storage_path TEXT    NOT NULL UNIQUE,
    mime_type    TEXT    NOT NULL,
    size_bytes   INTEGER NOT NULL,
    width        INTEGER NOT NULL DEFAULT 0,
    height       INTEGER NOT NULL DEFAULT 0,
    alt_text     TEXT    NOT NULL DEFAULT '',
    created_at   DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 7. 301 重定向表（Slug 变更自动扁平化防环路）
CREATE TABLE IF NOT EXISTS redirects (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    from_path   TEXT    NOT NULL UNIQUE,
    to_path     TEXT    NOT NULL,
    status_code INTEGER NOT NULL DEFAULT 301 CHECK (status_code IN (301, 308)),
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 8. 站点 KV 配置表
CREATE TABLE IF NOT EXISTS settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL DEFAULT '',
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 9. 单管理员账号与会话表
CREATE TABLE IF NOT EXISTS admin_users (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    username      TEXT    NOT NULL UNIQUE,
    password_hash TEXT    NOT NULL,
    updated_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS sessions (
    token_hash TEXT PRIMARY KEY,
    user_id    INTEGER  NOT NULL REFERENCES admin_users(id) ON DELETE CASCADE,
    user_agent TEXT     NOT NULL DEFAULT '',
    ip_addr    TEXT     NOT NULL DEFAULT '',
    expires_at DATETIME NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions (expires_at);
