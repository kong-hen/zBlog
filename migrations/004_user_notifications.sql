-- 004_user_notifications.sql: 新增用户站内消息通知表，并补充用户评论/点赞记录倒序分页索引

-- 1. 用户站内消息通知表（回复提醒、评论审核结果提醒、管理员站内公告）
CREATE TABLE IF NOT EXISTS user_notifications (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id     INTEGER  NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    type        TEXT     NOT NULL CHECK (type IN ('comment_reply', 'comment_approved', 'comment_rejected', 'system')),
    title       TEXT     NOT NULL,
    content     TEXT     NOT NULL DEFAULT '',
    link_url    TEXT     NOT NULL DEFAULT '',
    actor_name  TEXT     NOT NULL DEFAULT '',
    comment_id  INTEGER  REFERENCES comments(id) ON DELETE SET NULL,
    is_read     INTEGER  NOT NULL DEFAULT 0 CHECK (is_read IN (0, 1)),
    read_at     DATETIME,
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_user_notifications_user_created ON user_notifications (user_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_user_notifications_user_unread  ON user_notifications (user_id, is_read, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_user_notifications_dedupe       ON user_notifications (user_id, comment_id, type);

-- 2. 为用户历史评论与点赞记录补充倒序分页索引
CREATE INDEX IF NOT EXISTS idx_post_likes_user_created ON post_likes (user_id, created_at DESC, post_id DESC);
CREATE INDEX IF NOT EXISTS idx_comments_user_created   ON comments (user_id, created_at DESC, id DESC);
