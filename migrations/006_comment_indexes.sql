-- 为评论回复父级关联补齐索引以加速递归级联删除，并移除已被 idx_comments_user_created 前缀覆盖的冗余索引。
CREATE INDEX IF NOT EXISTS idx_comments_parent ON comments (parent_id);
DROP INDEX IF EXISTS idx_comments_user;
