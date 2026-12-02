-- 005_subcategories.sql: 为分类表增加可选父分类外键以支持二级子分类（删除父分类时子分类自动提升为一级分类）
ALTER TABLE categories ADD COLUMN parent_id INTEGER REFERENCES categories(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_categories_parent ON categories (parent_id, sort_order, id);
