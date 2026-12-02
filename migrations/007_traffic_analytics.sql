-- 007_traffic_analytics.sql: 真人访问、搜索引擎蜘蛛与 AI 爬虫流量统计表与索引

-- 1. 按日流量汇总表（永久保留，聚合真人 PV/UV、搜索蜘蛛与 AI 爬虫状态码分布）
CREATE TABLE IF NOT EXISTS traffic_daily_summary (
    day             TEXT    NOT NULL,
    traffic_type    TEXT    NOT NULL CHECK (traffic_type IN ('human', 'search_bot', 'ai_bot')),
    bot_name        TEXT    NOT NULL DEFAULT '',
    bot_role        TEXT    NOT NULL DEFAULT '',
    hits            INTEGER NOT NULL DEFAULT 0,
    unique_visitors INTEGER NOT NULL DEFAULT 0,
    status_2xx      INTEGER NOT NULL DEFAULT 0,
    status_3xx      INTEGER NOT NULL DEFAULT 0,
    status_4xx      INTEGER NOT NULL DEFAULT 0,
    status_5xx      INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, traffic_type, bot_name)
);

-- 2. 按日访客哈希去重表（用于计算真人日 UV 与多日去重 UV，不落盘原始 IP；按保留期清理）
CREATE TABLE IF NOT EXISTS traffic_daily_visitors (
    day          TEXT NOT NULL,
    visitor_hash TEXT NOT NULL,
    PRIMARY KEY (day, visitor_hash)
);

-- 3. 按小时流量汇总表（支撑近 24 小时趋势图；按保留期清理）
CREATE TABLE IF NOT EXISTS traffic_hourly_summary (
    hour_bucket  TEXT    NOT NULL,
    traffic_type TEXT    NOT NULL CHECK (traffic_type IN ('human', 'search_bot', 'ai_bot')),
    hits         INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (hour_bucket, traffic_type)
);

-- 4. 按日受访路径聚合表（永久保留，支撑热门受访内容、GEO 资源分布与 4xx/5xx 死链排查）
CREATE TABLE IF NOT EXISTS traffic_daily_paths (
    day           TEXT    NOT NULL,
    path          TEXT    NOT NULL,
    traffic_type  TEXT    NOT NULL CHECK (traffic_type IN ('human', 'search_bot', 'ai_bot')),
    resource_type TEXT    NOT NULL DEFAULT 'html',
    post_id       INTEGER NOT NULL DEFAULT 0,
    hits          INTEGER NOT NULL DEFAULT 0,
    error_hits    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, path, traffic_type)
);

CREATE INDEX IF NOT EXISTS idx_traffic_daily_paths_type_day
    ON traffic_daily_paths (traffic_type, day DESC, hits DESC);

CREATE INDEX IF NOT EXISTS idx_traffic_daily_paths_errors
    ON traffic_daily_paths (day DESC, error_hits DESC)
    WHERE error_hits > 0;

-- 5. 按日真人外部来源域名聚合表（永久保留）
CREATE TABLE IF NOT EXISTS traffic_daily_referrers (
    day           TEXT    NOT NULL,
    referrer_host TEXT    NOT NULL,
    hits          INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, referrer_host)
);

-- 6. 爬虫抓取近期明细表（默认保留 30 天并定时自动清理，支撑实时明细流与状态排查）
CREATE TABLE IF NOT EXISTS crawler_events (
    id            INTEGER  PRIMARY KEY AUTOINCREMENT,
    occurred_at   DATETIME NOT NULL,
    traffic_type  TEXT     NOT NULL CHECK (traffic_type IN ('search_bot', 'ai_bot')),
    bot_name      TEXT     NOT NULL,
    bot_role      TEXT     NOT NULL DEFAULT '',
    method        TEXT     NOT NULL DEFAULT 'GET',
    path          TEXT     NOT NULL,
    resource_type TEXT     NOT NULL DEFAULT 'html',
    status_code   INTEGER  NOT NULL DEFAULT 200,
    ip_addr       TEXT     NOT NULL DEFAULT '',
    user_agent    TEXT     NOT NULL DEFAULT '',
    duration_ms   INTEGER  NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_crawler_events_time
    ON crawler_events (occurred_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_crawler_events_filter
    ON crawler_events (traffic_type, bot_name, status_code, occurred_at DESC);
