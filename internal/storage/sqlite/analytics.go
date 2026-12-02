package sqlite

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"zblog/internal/domain"
)

// FlushTrafficBatch 在单个 SQLite 事务内批量落盘流量汇总、访客 UV 去重、小时趋势、受访路径、外部来源与爬虫明细。
func (s *Store) FlushTrafficBatch(ctx context.Context, batch domain.TrafficFlushBatch) error {
	if batch.Empty() {
		return nil
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if len(batch.Summaries) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO traffic_daily_summary (
				day, traffic_type, bot_name, bot_role,
				hits, unique_visitors, status_2xx, status_3xx, status_4xx, status_5xx
			) VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, ?)
			ON CONFLICT(day, traffic_type, bot_name) DO UPDATE SET
				bot_role = CASE WHEN excluded.bot_role <> '' THEN excluded.bot_role ELSE traffic_daily_summary.bot_role END,
				hits = traffic_daily_summary.hits + excluded.hits,
				status_2xx = traffic_daily_summary.status_2xx + excluded.status_2xx,
				status_3xx = traffic_daily_summary.status_3xx + excluded.status_3xx,
				status_4xx = traffic_daily_summary.status_4xx + excluded.status_4xx,
				status_5xx = traffic_daily_summary.status_5xx + excluded.status_5xx`)
		if err != nil {
			return err
		}
		for _, item := range batch.Summaries {
			if item.Day == "" || !item.TrafficType.IsValid() || item.Hits <= 0 {
				continue
			}
			if _, err := stmt.ExecContext(ctx,
				item.Day, string(item.TrafficType), item.BotName, string(item.BotRole),
				item.Hits, item.Status2xx, item.Status3xx, item.Status4xx, item.Status5xx,
			); err != nil {
				_ = stmt.Close()
				return mapSQLiteErr(err)
			}
		}
		_ = stmt.Close()
	}

	if len(batch.Visitors) > 0 {
		visStmt, err := tx.PrepareContext(ctx, `
			INSERT OR IGNORE INTO traffic_daily_visitors (day, visitor_hash) VALUES (?, ?)`)
		if err != nil {
			return err
		}
		newUVByDay := make(map[string]int64)
		for _, v := range batch.Visitors {
			if v.Day == "" || v.VisitorHash == "" {
				continue
			}
			res, err := visStmt.ExecContext(ctx, v.Day, v.VisitorHash)
			if err != nil {
				_ = visStmt.Close()
				return mapSQLiteErr(err)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				newUVByDay[v.Day] += n
			}
		}
		_ = visStmt.Close()

		if len(newUVByDay) > 0 {
			uvStmt, err := tx.PrepareContext(ctx, `
				INSERT INTO traffic_daily_summary (
					day, traffic_type, bot_name, bot_role,
					hits, unique_visitors, status_2xx, status_3xx, status_4xx, status_5xx
				) VALUES (?, 'human', '', '', 0, ?, 0, 0, 0, 0)
				ON CONFLICT(day, traffic_type, bot_name) DO UPDATE SET
					unique_visitors = traffic_daily_summary.unique_visitors + excluded.unique_visitors`)
			if err != nil {
				return err
			}
			for day, delta := range newUVByDay {
				if _, err := uvStmt.ExecContext(ctx, day, delta); err != nil {
					_ = uvStmt.Close()
					return mapSQLiteErr(err)
				}
			}
			_ = uvStmt.Close()
		}
	}

	if len(batch.Hourly) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO traffic_hourly_summary (hour_bucket, traffic_type, hits)
			VALUES (?, ?, ?)
			ON CONFLICT(hour_bucket, traffic_type) DO UPDATE SET
				hits = traffic_hourly_summary.hits + excluded.hits`)
		if err != nil {
			return err
		}
		for _, h := range batch.Hourly {
			if h.HourBucket == "" || !h.TrafficType.IsValid() || h.Hits <= 0 {
				continue
			}
			if _, err := stmt.ExecContext(ctx, h.HourBucket, string(h.TrafficType), h.Hits); err != nil {
				_ = stmt.Close()
				return mapSQLiteErr(err)
			}
		}
		_ = stmt.Close()
	}

	if len(batch.Paths) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO traffic_daily_paths (day, path, traffic_type, resource_type, post_id, hits, error_hits)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(day, path, traffic_type) DO UPDATE SET
				resource_type = CASE WHEN excluded.resource_type <> '' THEN excluded.resource_type ELSE traffic_daily_paths.resource_type END,
				post_id = CASE WHEN traffic_daily_paths.post_id > 0 THEN traffic_daily_paths.post_id ELSE excluded.post_id END,
				hits = traffic_daily_paths.hits + excluded.hits,
				error_hits = traffic_daily_paths.error_hits + excluded.error_hits`)
		if err != nil {
			return err
		}
		for _, p := range batch.Paths {
			if p.Day == "" || p.Path == "" || !p.TrafficType.IsValid() || p.Hits <= 0 {
				continue
			}
			resType := string(p.ResourceType)
			if resType == "" {
				resType = string(domain.ResourceTypeHTML)
			}
			postID := p.PostID
			if postID < 0 {
				postID = 0
			}
			if _, err := stmt.ExecContext(ctx,
				p.Day, p.Path, string(p.TrafficType), resType, postID, p.Hits, p.ErrorHits,
			); err != nil {
				_ = stmt.Close()
				return mapSQLiteErr(err)
			}
		}
		_ = stmt.Close()
	}

	if len(batch.Referrers) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO traffic_daily_referrers (day, referrer_host, hits)
			VALUES (?, ?, ?)
			ON CONFLICT(day, referrer_host) DO UPDATE SET
				hits = traffic_daily_referrers.hits + excluded.hits`)
		if err != nil {
			return err
		}
		for _, r := range batch.Referrers {
			if r.Day == "" || r.ReferrerHost == "" || r.Hits <= 0 {
				continue
			}
			if _, err := stmt.ExecContext(ctx, r.Day, r.ReferrerHost, r.Hits); err != nil {
				_ = stmt.Close()
				return mapSQLiteErr(err)
			}
		}
		_ = stmt.Close()
	}

	if len(batch.Events) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO crawler_events (
				occurred_at, traffic_type, bot_name, bot_role,
				method, path, resource_type, status_code, ip_addr, user_agent, duration_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		for _, ev := range batch.Events {
			if ev.TrafficType != domain.TrafficTypeSearchBot && ev.TrafficType != domain.TrafficTypeAIBot {
				continue
			}
			ts := ev.OccurredAt
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			if _, err := stmt.ExecContext(ctx,
				formatTime(ts), string(ev.TrafficType), ev.BotName, string(ev.BotRole),
				ev.Method, ev.Path, string(ev.ResourceType), ev.StatusCode, ev.IPAddr, ev.UserAgent, ev.DurationMs,
			); err != nil {
				_ = stmt.Close()
				return mapSQLiteErr(err)
			}
		}
		_ = stmt.Close()
	}

	return tx.Commit()
}

// GetTrafficTodaySummary 查询指定本地日期的轻量流量摘要（用于后台「数据概览」页卡片）。
func (s *Store) GetTrafficTodaySummary(ctx context.Context, day string) (domain.TrafficTodaySummary, error) {
	out := domain.TrafficTodaySummary{Day: day}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT traffic_type, COALESCE(SUM(hits), 0), COALESCE(SUM(unique_visitors), 0)
		FROM traffic_daily_summary
		WHERE day = ?
		GROUP BY traffic_type`, day)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	for rows.Next() {
		var tt string
		var hits, uv int64
		if err := rows.Scan(&tt, &hits, &uv); err != nil {
			return out, err
		}
		switch domain.TrafficType(tt) {
		case domain.TrafficTypeHuman:
			out.HumanPV = hits
			out.HumanUV = uv
		case domain.TrafficTypeSearchBot:
			out.SearchBotHits = hits
		case domain.TrafficTypeAIBot:
			out.AIBotHits = hits
		}
	}
	return out, rows.Err()
}

// GetTrafficOverview 按时间范围聚合流量趋势、搜索蜘蛛与 AI 爬虫分布、GEO 资源构成、热门受访内容、来源与异常路径。
func (s *Store) GetTrafficOverview(ctx context.Context, rng domain.TrafficRange, now time.Time, loc *time.Location) (*domain.TrafficOverview, error) {
	rng = domain.NormalizeTrafficRange(string(rng))
	if loc == nil {
		loc = time.UTC
	}
	if now.IsZero() {
		now = time.Now()
	}
	localNow := now.In(loc)

	out := &domain.TrafficOverview{
		Range:        rng,
		Timezone:     loc.String(),
		SearchBots:   []domain.BotBreakdownItem{},
		AIBots:       []domain.BotBreakdownItem{},
		Resources:    []domain.ResourceBreakdownItem{},
		TopReferrers: []domain.ReferrerRankItem{},
		ErrorPaths:   []domain.ErrorPathItem{},
		TopPaths: domain.TopPathsByCategory{
			Human:     []domain.PathRankItem{},
			SearchBot: []domain.PathRankItem{},
			AIBot:     []domain.PathRankItem{},
		},
	}

	if rng == domain.TrafficRange24H {
		out.Granularity = "hour"
		if err := s.fill24HOverview(ctx, out, localNow); err != nil {
			return nil, err
		}
		return out, nil
	}

	out.Granularity = "day"
	days := 7
	switch rng {
	case domain.TrafficRange30D:
		days = 30
	case domain.TrafficRange90D:
		days = 90
	}
	if err := s.fillDailyOverview(ctx, out, localNow, days); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) fill24HOverview(ctx context.Context, out *domain.TrafficOverview, localNow time.Time) error {
	endHour := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), localNow.Hour(), 0, 0, 0, localNow.Location())
	startHour := endHour.Add(-23 * time.Hour)
	prevEndHour := startHour.Add(-1 * time.Hour)
	prevStartHour := prevEndHour.Add(-23 * time.Hour)

	startBucket := startHour.Format("2006-01-02T15")
	endBucket := endHour.Format("2006-01-02T15")
	prevStartBucket := prevStartHour.Format("2006-01-02T15")
	prevEndBucket := prevEndHour.Format("2006-01-02T15")

	// 1. 构建 24 个连续小时桶并读取流量趋势。
	trend := make([]domain.TrafficTrendPoint, 24)
	bucketIndex := make(map[string]int, 24)
	for i := 0; i < 24; i++ {
		t := startHour.Add(time.Duration(i) * time.Hour)
		b := t.Format("2006-01-02T15")
		trend[i] = domain.TrafficTrendPoint{
			Bucket: b,
			Label:  t.Format("15:00"),
		}
		bucketIndex[b] = i
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT hour_bucket, traffic_type, hits
		FROM traffic_hourly_summary
		WHERE hour_bucket >= ? AND hour_bucket <= ?`,
		startBucket, endBucket,
	)
	if err != nil {
		return err
	}
	for rows.Next() {
		var bucket, tt string
		var hits int64
		if err := rows.Scan(&bucket, &tt, &hits); err != nil {
			_ = rows.Close()
			return err
		}
		idx, ok := bucketIndex[bucket]
		if !ok {
			continue
		}
		switch domain.TrafficType(tt) {
		case domain.TrafficTypeHuman:
			trend[idx].HumanPV += hits
			out.Summary.HumanPV += hits
		case domain.TrafficTypeSearchBot:
			trend[idx].SearchBot += hits
			out.Summary.SearchBotHits += hits
		case domain.TrafficTypeAIBot:
			trend[idx].AIBot += hits
			out.Summary.AIBotHits += hits
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	out.Trend = trend

	// 2. 上一个 24 小时基数（用于环比）。
	prevRows, err := s.readDB.QueryContext(ctx, `
		SELECT traffic_type, COALESCE(SUM(hits), 0)
		FROM traffic_hourly_summary
		WHERE hour_bucket >= ? AND hour_bucket <= ?
		GROUP BY traffic_type`,
		prevStartBucket, prevEndBucket,
	)
	if err != nil {
		return err
	}
	for prevRows.Next() {
		var tt string
		var hits int64
		if err := prevRows.Scan(&tt, &hits); err != nil {
			_ = prevRows.Close()
			return err
		}
		switch domain.TrafficType(tt) {
		case domain.TrafficTypeHuman:
			out.Summary.PrevHumanPV = hits
		case domain.TrafficTypeSearchBot:
			out.Summary.PrevSearchBotHits = hits
		case domain.TrafficTypeAIBot:
			out.Summary.PrevAIBotHits = hits
		}
	}
	if err := prevRows.Err(); err != nil {
		_ = prevRows.Close()
		return err
	}
	if err := prevRows.Close(); err != nil {
		return err
	}

	// 3. 24 小时跨天 UV 与真人热门维度范围确定：
	// 按日表（traffic_daily_visitors / traffic_daily_paths / traffic_daily_referrers）无小时粒度。
	// 若 24h 窗口跨越两日但其中某一日在 24h 小时趋势内无真人访问，则自动收缩到有效日以消除窗口外噪音；
	// 若两日均有真人访问，则合并跨日去重并用「当日 UV + 前一日窗口内真人 PV」与「24h 总 PV」做双重上限约束。
	startDay := startHour.Format("2006-01-02")
	endDay := endHour.Format("2006-01-02")
	var startDayHumanPV, endDayHumanPV int64
	for _, pt := range trend {
		if strings.HasPrefix(pt.Bucket, startDay) {
			startDayHumanPV += pt.HumanPV
		}
		if endDay != startDay && strings.HasPrefix(pt.Bucket, endDay) {
			endDayHumanPV += pt.HumanPV
		}
	}
	humanStartDay, humanEndDay := startDay, endDay
	if startDay != endDay {
		switch {
		case startDayHumanPV == 0 && endDayHumanPV > 0:
			humanStartDay = endDay
		case endDayHumanPV == 0 && startDayHumanPV > 0:
			humanEndDay = startDay
		}
	}

	var uv int64
	if out.Summary.HumanPV > 0 {
		if err := s.readDB.QueryRowContext(ctx, `
			SELECT COUNT(DISTINCT visitor_hash)
			FROM traffic_daily_visitors
			WHERE day >= ? AND day <= ?`, humanStartDay, humanEndDay,
		).Scan(&uv); err != nil {
			return err
		}
		if humanStartDay != humanEndDay {
			var endDayUV int64
			if err := s.readDB.QueryRowContext(ctx, `
				SELECT COUNT(DISTINCT visitor_hash)
				FROM traffic_daily_visitors
				WHERE day = ?`, humanEndDay,
			).Scan(&endDayUV); err != nil {
				return err
			}
			// 当日全部访客均在 24h 窗口内，前一日窗口内访客数不超过前一日窗口内真人 PV。
			if maxCrossDayUV := endDayUV + startDayHumanPV; uv > maxCrossDayUV {
				uv = maxCrossDayUV
			}
		}
		if uv > out.Summary.HumanPV {
			uv = out.Summary.HumanPV
		}
	}
	out.Summary.HumanUV = uv

	// 4. 精确 24 小时爬虫明细维度汇总（Bot 排行、状态码、资源类型、爬虫热门路径与异常路径）。
	sinceUTC := formatTime(startHour.UTC())
	untilUTC := formatTime(endHour.Add(time.Hour).UTC())
	if err := s.queryCrawlerBreakdownFromEvents(ctx, out, sinceUTC, untilUTC); err != nil {
		return err
	}
	// 与小时汇总表保持口径一致：防止爬虫明细表与小时表出现偏差时导致错误数/状态码越界或健康率为负。
	clamp24HBotSummary(&out.Summary)

	// 5. 真人热门受访路径与外部来源（按日表无小时粒度，仅在 24h 内存在真人访问时查询，两日均有流量时覆盖跨日区间）。
	if out.Summary.HumanPV > 0 {
		humanPaths, err := s.queryTopPathsByType(ctx, humanStartDay, humanEndDay, domain.TrafficTypeHuman, 12)
		if err != nil {
			return err
		}
		out.TopPaths.Human = humanPaths
		refs, err := s.queryTopReferrers(ctx, humanStartDay, humanEndDay, 12)
		if err != nil {
			return err
		}
		out.TopReferrers = refs
	}
	if err := s.enrichPathTitles(ctx, out); err != nil {
		return err
	}
	return nil
}

// clamp24HBotSummary 校准 24 小时爬虫明细汇总出的状态码与角色计数，确保不越界超出小时表总抓取口径。
func clamp24HBotSummary(s *domain.TrafficSummaryMetrics) {
	totalBotHits := s.SearchBotHits + s.AIBotHits
	if s.BotErrorHits > totalBotHits {
		if s.Bot5xxHits > totalBotHits {
			s.Bot5xxHits = totalBotHits
		}
		remErr := totalBotHits - s.Bot5xxHits
		if s.Bot4xxHits > remErr {
			s.Bot4xxHits = remErr
		}
		s.BotErrorHits = s.Bot4xxHits + s.Bot5xxHits
	}
	if s.SearchBot3xxHits > s.SearchBotHits {
		s.SearchBot3xxHits = s.SearchBotHits
	}
	if remAfterErr := totalBotHits - s.BotErrorHits; s.Bot3xxHits > remAfterErr {
		s.Bot3xxHits = remAfterErr
		if s.SearchBot3xxHits > s.Bot3xxHits {
			s.SearchBot3xxHits = s.Bot3xxHits
		}
	}
	if remFor2xx := totalBotHits - s.BotErrorHits - s.Bot3xxHits; s.Bot2xxHits > remFor2xx {
		s.Bot2xxHits = remFor2xx
	}
	if s.AISearchHits > s.AIBotHits {
		s.AISearchHits = s.AIBotHits
	}
	if remAI := s.AIBotHits - s.AISearchHits; s.AITrainingHits > remAI {
		s.AITrainingHits = remAI
	}
}

func (s *Store) fillDailyOverview(ctx context.Context, out *domain.TrafficOverview, localNow time.Time, days int) error {
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, localNow.Location())
	startDate := today.AddDate(0, 0, -(days - 1))
	prevEndDate := startDate.AddDate(0, 0, -1)
	prevStartDate := prevEndDate.AddDate(0, 0, -(days - 1))

	startDay := startDate.Format("2006-01-02")
	endDay := today.Format("2006-01-02")
	prevStartDay := prevStartDate.Format("2006-01-02")
	prevEndDay := prevEndDate.Format("2006-01-02")

	// 1. 预填充连续日期桶。
	trend := make([]domain.TrafficTrendPoint, days)
	dayIndex := make(map[string]int, days)
	for i := 0; i < days; i++ {
		d := startDate.AddDate(0, 0, i)
		key := d.Format("2006-01-02")
		trend[i] = domain.TrafficTrendPoint{
			Bucket: key,
			Label:  d.Format("01-02"),
		}
		dayIndex[key] = i
	}

	// 2. 一次性读取周期内按日汇总表，构建趋势、总量与 Bot 分布。
	type botAcc struct {
		trafficType domain.TrafficType
		botName     string
		botRole     domain.BotRole
		hits        int64
		s2, s3, s4, s5 int64
	}
	botMap := make(map[string]*botAcc)
	humanUVByDay := make(map[string]int64)
	var sumDailyUV int64

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT day, traffic_type, bot_name, bot_role, hits, unique_visitors,
		       status_2xx, status_3xx, status_4xx, status_5xx
		FROM traffic_daily_summary
		WHERE day >= ? AND day <= ?`,
		startDay, endDay,
	)
	if err != nil {
		return err
	}
	for rows.Next() {
		var day, ttRaw, botName, botRoleRaw string
		var hits, uv, s2, s3, s4, s5 int64
		if err := rows.Scan(&day, &ttRaw, &botName, &botRoleRaw, &hits, &uv, &s2, &s3, &s4, &s5); err != nil {
			_ = rows.Close()
			return err
		}
		tt := domain.TrafficType(ttRaw)
		role := domain.BotRole(botRoleRaw)
		if idx, ok := dayIndex[day]; ok {
			switch tt {
			case domain.TrafficTypeHuman:
				trend[idx].HumanPV += hits
				trend[idx].HumanUV += uv
			case domain.TrafficTypeSearchBot:
				trend[idx].SearchBot += hits
			case domain.TrafficTypeAIBot:
				trend[idx].AIBot += hits
			}
		}

		switch tt {
		case domain.TrafficTypeHuman:
			out.Summary.HumanPV += hits
			sumDailyUV += uv
			if uv > 0 {
				humanUVByDay[day] += uv
			}
		case domain.TrafficTypeSearchBot, domain.TrafficTypeAIBot:
			if tt == domain.TrafficTypeSearchBot {
				out.Summary.SearchBotHits += hits
				out.Summary.SearchBot3xxHits += s3
			} else {
				out.Summary.AIBotHits += hits
				if role == domain.BotRoleAISearch || role == domain.BotRoleAIUser {
					out.Summary.AISearchHits += hits
				} else {
					out.Summary.AITrainingHits += hits
				}
			}
			out.Summary.Bot2xxHits += s2
			out.Summary.Bot3xxHits += s3
			out.Summary.Bot4xxHits += s4
			out.Summary.Bot5xxHits += s5
			out.Summary.BotErrorHits += s4 + s5

			if botName != "" {
				k := ttRaw + "|" + botName
				acc, exists := botMap[k]
				if !exists {
					acc = &botAcc{trafficType: tt, botName: botName, botRole: role}
					botMap[k] = acc
				}
				if acc.botRole == "" && role != "" {
					acc.botRole = role
				}
				acc.hits += hits
				acc.s2 += s2
				acc.s3 += s3
				acc.s4 += s4
				acc.s5 += s5
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	out.Trend = trend

	// 3. 跨日去重 UV：仅当所有存在真人 UV 的日期均在访客表保留期内时直接采用去重值；
	// 若部分历史日期已超出访客哈希保留期，则对缺失天数用按日 UV 补偿，避免多日 UV 骤降。
	humanDays := len(humanUVByDay)
	var maxDailyUV int64
	for _, dayUV := range humanUVByDay {
		if dayUV > maxDailyUV {
			maxDailyUV = dayUV
		}
	}
	var visitorDays int
	var distinctUV int64
	if err := s.readDB.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT day), COUNT(DISTINCT visitor_hash)
		FROM traffic_daily_visitors
		WHERE day >= ? AND day <= ?`, startDay, endDay,
	).Scan(&visitorDays, &distinctUV); err != nil {
		return err
	}
	switch {
	case humanDays == 0:
		out.Summary.HumanUV = distinctUV
	case visitorDays >= humanDays:
		if distinctUV < maxDailyUV {
			out.Summary.HumanUV = maxDailyUV
		} else {
			out.Summary.HumanUV = distinctUV
		}
	default:
		var missingDaysUV int64
		if err := s.readDB.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(s.unique_visitors), 0)
			FROM traffic_daily_summary s
			WHERE s.day >= ? AND s.day <= ?
			  AND s.traffic_type = 'human'
			  AND s.unique_visitors > 0
			  AND NOT EXISTS (
				SELECT 1 FROM traffic_daily_visitors v WHERE v.day = s.day
			  )`, startDay, endDay,
		).Scan(&missingDaysUV); err != nil {
			return err
		}
		compensatedUV := distinctUV + missingDaysUV
		if compensatedUV < maxDailyUV {
			compensatedUV = maxDailyUV
		}
		if sumDailyUV > 0 && compensatedUV > sumDailyUV {
			if distinctUV > sumDailyUV {
				compensatedUV = distinctUV
			} else {
				compensatedUV = sumDailyUV
			}
		}
		out.Summary.HumanUV = compensatedUV
	}

	// 4. 组装搜索引擎与 AI 爬虫排行榜。
	for _, acc := range botMap {
		item := domain.BotBreakdownItem{
			BotName:   acc.botName,
			BotRole:   acc.botRole,
			Hits:      acc.hits,
			Status2xx: acc.s2,
			Status3xx: acc.s3,
			Status4xx: acc.s4,
			Status5xx: acc.s5,
		}
		if acc.trafficType == domain.TrafficTypeSearchBot {
			item.SharePct = calcPct(acc.hits, out.Summary.SearchBotHits)
			out.SearchBots = append(out.SearchBots, item)
		} else {
			item.SharePct = calcPct(acc.hits, out.Summary.AIBotHits)
			out.AIBots = append(out.AIBots, item)
		}
	}
	sortBotBreakdown(out.SearchBots)
	sortBotBreakdown(out.AIBots)
	out.Summary.SearchBotCount = len(out.SearchBots)
	out.Summary.AIBotCount = len(out.AIBots)

	// 5. 上期汇总基数（环比对比）。
	prevRows, err := s.readDB.QueryContext(ctx, `
		SELECT traffic_type, COALESCE(SUM(hits), 0)
		FROM traffic_daily_summary
		WHERE day >= ? AND day <= ?
		GROUP BY traffic_type`, prevStartDay, prevEndDay,
	)
	if err != nil {
		return err
	}
	for prevRows.Next() {
		var tt string
		var hits int64
		if err := prevRows.Scan(&tt, &hits); err != nil {
			_ = prevRows.Close()
			return err
		}
		switch domain.TrafficType(tt) {
		case domain.TrafficTypeHuman:
			out.Summary.PrevHumanPV = hits
		case domain.TrafficTypeSearchBot:
			out.Summary.PrevSearchBotHits = hits
		case domain.TrafficTypeAIBot:
			out.Summary.PrevAIBotHits = hits
		}
	}
	if err := prevRows.Err(); err != nil {
		_ = prevRows.Close()
		return err
	}
	if err := prevRows.Close(); err != nil {
		return err
	}

	// 6. 爬虫抓取资源分布（HTML / Markdown 镜像 / llms.txt / Sitemap / RSS / robots.txt）。
	resRows, err := s.readDB.QueryContext(ctx, `
		SELECT resource_type,
		       COALESCE(SUM(CASE WHEN traffic_type = 'search_bot' THEN hits ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN traffic_type = 'ai_bot' THEN hits ELSE 0 END), 0)
		FROM traffic_daily_paths
		WHERE day >= ? AND day <= ? AND traffic_type IN ('search_bot', 'ai_bot')
		GROUP BY resource_type`, startDay, endDay,
	)
	if err != nil {
		return err
	}
	var totalBotRes int64
	for resRows.Next() {
		var rt string
		var sHits, aHits int64
		if err := resRows.Scan(&rt, &sHits, &aHits); err != nil {
			_ = resRows.Close()
			return err
		}
		tot := sHits + aHits
		totalBotRes += tot
		out.Resources = append(out.Resources, domain.ResourceBreakdownItem{
			ResourceType: domain.ResourceType(rt),
			SearchBot:    sHits,
			AIBot:        aHits,
			Total:        tot,
		})
	}
	if err := resRows.Err(); err != nil {
		_ = resRows.Close()
		return err
	}
	if err := resRows.Close(); err != nil {
		return err
	}
	for i := range out.Resources {
		out.Resources[i].SharePct = calcPct(out.Resources[i].Total, totalBotRes)
	}
	sort.Slice(out.Resources, func(i, j int) bool {
		if out.Resources[i].Total != out.Resources[j].Total {
			return out.Resources[i].Total > out.Resources[j].Total
		}
		return out.Resources[i].ResourceType < out.Resources[j].ResourceType
	})

	// 7. 三类流量热门受访内容 Top 12。
	var qErr error
	if out.TopPaths.Human, qErr = s.queryTopPathsByType(ctx, startDay, endDay, domain.TrafficTypeHuman, 12); qErr != nil {
		return qErr
	}
	if out.TopPaths.SearchBot, qErr = s.queryTopPathsByType(ctx, startDay, endDay, domain.TrafficTypeSearchBot, 12); qErr != nil {
		return qErr
	}
	if out.TopPaths.AIBot, qErr = s.queryTopPathsByType(ctx, startDay, endDay, domain.TrafficTypeAIBot, 12); qErr != nil {
		return qErr
	}
	if err := s.enrichPathTitles(ctx, out); err != nil {
		return err
	}

	// 8. 真人外部来源域名 Top 12。
	if out.TopReferrers, qErr = s.queryTopReferrers(ctx, startDay, endDay, 12); qErr != nil {
		return qErr
	}

	// 9. 爬虫异常路径 Top 12（4xx / 5xx）。
	errRows, err := s.readDB.QueryContext(ctx, `
		SELECT path,
		       MAX(resource_type),
		       COALESCE(SUM(CASE WHEN traffic_type = 'search_bot' THEN error_hits ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN traffic_type = 'ai_bot' THEN error_hits ELSE 0 END), 0),
		       COALESCE(SUM(error_hits), 0) AS total_err
		FROM traffic_daily_paths
		WHERE day >= ? AND day <= ? AND traffic_type IN ('search_bot', 'ai_bot') AND error_hits > 0
		GROUP BY path
		ORDER BY total_err DESC, path ASC
		LIMIT 12`, startDay, endDay,
	)
	if err != nil {
		return err
	}
	for errRows.Next() {
		var item domain.ErrorPathItem
		var rt string
		if err := errRows.Scan(&item.Path, &rt, &item.SearchBot, &item.AIBot, &item.ErrorHits); err != nil {
			_ = errRows.Close()
			return err
		}
		item.ResourceType = domain.ResourceType(rt)
		out.ErrorPaths = append(out.ErrorPaths, item)
	}
	if err := errRows.Err(); err != nil {
		_ = errRows.Close()
		return err
	}
	return errRows.Close()
}

func (s *Store) queryCrawlerBreakdownFromEvents(ctx context.Context, out *domain.TrafficOverview, sinceUTC, untilUTC string) error {
	// Bot 排行与状态码。
	botRows, err := s.readDB.QueryContext(ctx, `
		SELECT traffic_type, bot_name, MAX(bot_role),
		       COUNT(1) AS hits,
		       SUM(CASE WHEN status_code >= 200 AND status_code < 300 THEN 1 ELSE 0 END),
		       SUM(CASE WHEN status_code >= 300 AND status_code < 400 THEN 1 ELSE 0 END),
		       SUM(CASE WHEN status_code >= 400 AND status_code < 500 THEN 1 ELSE 0 END),
		       SUM(CASE WHEN status_code >= 500 THEN 1 ELSE 0 END)
		FROM crawler_events
		WHERE occurred_at >= ? AND occurred_at < ?
		GROUP BY traffic_type, bot_name`, sinceUTC, untilUTC,
	)
	if err != nil {
		return err
	}
	var totalSearch, totalAI int64
	for botRows.Next() {
		var ttRaw, name, roleRaw string
		var hits, s2, s3, s4, s5 int64
		if err := botRows.Scan(&ttRaw, &name, &roleRaw, &hits, &s2, &s3, &s4, &s5); err != nil {
			_ = botRows.Close()
			return err
		}
		tt := domain.TrafficType(ttRaw)
		role := domain.BotRole(roleRaw)
		out.Summary.Bot2xxHits += s2
		out.Summary.Bot3xxHits += s3
		out.Summary.Bot4xxHits += s4
		out.Summary.Bot5xxHits += s5
		out.Summary.BotErrorHits += s4 + s5

		item := domain.BotBreakdownItem{
			BotName:   name,
			BotRole:   role,
			Hits:      hits,
			Status2xx: s2,
			Status3xx: s3,
			Status4xx: s4,
			Status5xx: s5,
		}
		if tt == domain.TrafficTypeSearchBot {
			totalSearch += hits
			out.Summary.SearchBot3xxHits += s3
			out.SearchBots = append(out.SearchBots, item)
		} else {
			totalAI += hits
			if role == domain.BotRoleAISearch || role == domain.BotRoleAIUser {
				out.Summary.AISearchHits += hits
			} else {
				out.Summary.AITrainingHits += hits
			}
			out.AIBots = append(out.AIBots, item)
		}
	}
	if err := botRows.Err(); err != nil {
		_ = botRows.Close()
		return err
	}
	if err := botRows.Close(); err != nil {
		return err
	}

	for i := range out.SearchBots {
		out.SearchBots[i].SharePct = calcPct(out.SearchBots[i].Hits, totalSearch)
	}
	for i := range out.AIBots {
		out.AIBots[i].SharePct = calcPct(out.AIBots[i].Hits, totalAI)
	}
	sortBotBreakdown(out.SearchBots)
	sortBotBreakdown(out.AIBots)
	out.Summary.SearchBotCount = len(out.SearchBots)
	out.Summary.AIBotCount = len(out.AIBots)

	// 资源构成。
	resRows, err := s.readDB.QueryContext(ctx, `
		SELECT resource_type,
		       SUM(CASE WHEN traffic_type = 'search_bot' THEN 1 ELSE 0 END),
		       SUM(CASE WHEN traffic_type = 'ai_bot' THEN 1 ELSE 0 END)
		FROM crawler_events
		WHERE occurred_at >= ? AND occurred_at < ?
		GROUP BY resource_type`, sinceUTC, untilUTC,
	)
	if err != nil {
		return err
	}
	var totalRes int64
	for resRows.Next() {
		var rt string
		var sHits, aHits int64
		if err := resRows.Scan(&rt, &sHits, &aHits); err != nil {
			_ = resRows.Close()
			return err
		}
		tot := sHits + aHits
		totalRes += tot
		out.Resources = append(out.Resources, domain.ResourceBreakdownItem{
			ResourceType: domain.ResourceType(rt),
			SearchBot:    sHits,
			AIBot:        aHits,
			Total:        tot,
		})
	}
	if err := resRows.Err(); err != nil {
		_ = resRows.Close()
		return err
	}
	if err := resRows.Close(); err != nil {
		return err
	}
	for i := range out.Resources {
		out.Resources[i].SharePct = calcPct(out.Resources[i].Total, totalRes)
	}
	sort.Slice(out.Resources, func(i, j int) bool {
		if out.Resources[i].Total != out.Resources[j].Total {
			return out.Resources[i].Total > out.Resources[j].Total
		}
		return out.Resources[i].ResourceType < out.Resources[j].ResourceType
	})

	// 24h 蜘蛛与 AI 热门受访路径。
	for _, tt := range []domain.TrafficType{domain.TrafficTypeSearchBot, domain.TrafficTypeAIBot} {
		pRows, err := s.readDB.QueryContext(ctx, `
			SELECT path, MAX(resource_type), COUNT(1) AS hits,
			       SUM(CASE WHEN status_code >= 400 THEN 1 ELSE 0 END) AS err_hits
			FROM crawler_events
			WHERE occurred_at >= ? AND occurred_at < ? AND traffic_type = ?
			GROUP BY path
			ORDER BY hits DESC, path ASC
			LIMIT 12`, sinceUTC, untilUTC, string(tt),
		)
		if err != nil {
			return err
		}
		var list []domain.PathRankItem
		denom := totalSearch
		if tt == domain.TrafficTypeAIBot {
			denom = totalAI
		}
		for pRows.Next() {
			var item domain.PathRankItem
			var rt string
			if err := pRows.Scan(&item.Path, &rt, &item.Hits, &item.ErrorHits); err != nil {
				_ = pRows.Close()
				return err
			}
			item.ResourceType = domain.ResourceType(rt)
			item.SharePct = calcPct(item.Hits, denom)
			list = append(list, item)
		}
		if err := pRows.Err(); err != nil {
			_ = pRows.Close()
			return err
		}
		if err := pRows.Close(); err != nil {
			return err
		}
		if list == nil {
			list = []domain.PathRankItem{}
		}
		if tt == domain.TrafficTypeSearchBot {
			out.TopPaths.SearchBot = list
		} else {
			out.TopPaths.AIBot = list
		}
	}

	// 24h 异常路径。
	errRows, err := s.readDB.QueryContext(ctx, `
		SELECT path, MAX(resource_type),
		       SUM(CASE WHEN traffic_type = 'search_bot' THEN 1 ELSE 0 END),
		       SUM(CASE WHEN traffic_type = 'ai_bot' THEN 1 ELSE 0 END),
		       COUNT(1) AS err_hits
		FROM crawler_events
		WHERE occurred_at >= ? AND occurred_at < ? AND status_code >= 400
		GROUP BY path
		ORDER BY err_hits DESC, path ASC
		LIMIT 12`, sinceUTC, untilUTC,
	)
	if err != nil {
		return err
	}
	for errRows.Next() {
		var item domain.ErrorPathItem
		var rt string
		if err := errRows.Scan(&item.Path, &rt, &item.SearchBot, &item.AIBot, &item.ErrorHits); err != nil {
			_ = errRows.Close()
			return err
		}
		item.ResourceType = domain.ResourceType(rt)
		out.ErrorPaths = append(out.ErrorPaths, item)
	}
	if err := errRows.Err(); err != nil {
		_ = errRows.Close()
		return err
	}
	return errRows.Close()
}

func (s *Store) queryTopPathsByType(ctx context.Context, startDay, endDay string, tt domain.TrafficType, limit int) ([]domain.PathRankItem, error) {
	var totalHits int64
	if err := s.readDB.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(hits), 0)
		FROM traffic_daily_paths
		WHERE day >= ? AND day <= ? AND traffic_type = ?`,
		startDay, endDay, string(tt),
	).Scan(&totalHits); err != nil {
		return nil, err
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT path, MAX(resource_type), MAX(post_id), COALESCE(SUM(hits), 0) AS total_hits, COALESCE(SUM(error_hits), 0)
		FROM traffic_daily_paths
		WHERE day >= ? AND day <= ? AND traffic_type = ?
		GROUP BY path
		ORDER BY total_hits DESC, path ASC
		LIMIT ?`,
		startDay, endDay, string(tt), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.PathRankItem, 0, limit)
	for rows.Next() {
		var item domain.PathRankItem
		var rt string
		if err := rows.Scan(&item.Path, &rt, &item.PostID, &item.Hits, &item.ErrorHits); err != nil {
			return nil, err
		}
		item.ResourceType = domain.ResourceType(rt)
		item.SharePct = calcPct(item.Hits, totalHits)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) queryTopReferrers(ctx context.Context, startDay, endDay string, limit int) ([]domain.ReferrerRankItem, error) {
	var total int64
	if err := s.readDB.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(hits), 0)
		FROM traffic_daily_referrers
		WHERE day >= ? AND day <= ?`, startDay, endDay,
	).Scan(&total); err != nil {
		return nil, err
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT referrer_host, COALESCE(SUM(hits), 0) AS total_hits
		FROM traffic_daily_referrers
		WHERE day >= ? AND day <= ?
		GROUP BY referrer_host
		ORDER BY total_hits DESC, referrer_host ASC
		LIMIT ?`, startDay, endDay, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.ReferrerRankItem, 0, limit)
	for rows.Next() {
		var item domain.ReferrerRankItem
		if err := rows.Scan(&item.Host, &item.Hits); err != nil {
			return nil, err
		}
		item.SharePct = calcPct(item.Hits, total)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) enrichPathTitles(ctx context.Context, out *domain.TrafficOverview) error {
	slugSet := make(map[string]struct{})
	idSet := make(map[int64]struct{})

	collect := func(items []domain.PathRankItem) {
		for _, it := range items {
			if slug := extractPostSlugFromPath(it.Path); slug != "" {
				slugSet[slug] = struct{}{}
				if it.PostID > 0 {
					idSet[it.PostID] = struct{}{}
				}
			}
		}
	}
	collect(out.TopPaths.Human)
	collect(out.TopPaths.SearchBot)
	collect(out.TopPaths.AIBot)

	titleByID := make(map[int64]string, len(idSet))
	titleBySlug := make(map[string]string, len(slugSet))
	idBySlug := make(map[string]int64, len(slugSet))

	if len(slugSet) > 0 || len(idSet) > 0 {
		var conds []string
		var args []any
		if len(slugSet) > 0 {
			placeholders := make([]string, 0, len(slugSet))
			for slug := range slugSet {
				placeholders = append(placeholders, "?")
				args = append(args, slug)
			}
			conds = append(conds, "slug IN ("+strings.Join(placeholders, ",")+")")
		}
		if len(idSet) > 0 {
			placeholders := make([]string, 0, len(idSet))
			for id := range idSet {
				placeholders = append(placeholders, "?")
				args = append(args, id)
			}
			conds = append(conds, "id IN ("+strings.Join(placeholders, ",")+")")
		}

		q := "SELECT id, slug, title FROM posts WHERE status = 'published' AND (" + strings.Join(conds, " OR ") + ")"
		rows, err := s.readDB.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var slug, title string
			if err := rows.Scan(&id, &slug, &title); err != nil {
				_ = rows.Close()
				return err
			}
			titleByID[id] = title
			titleBySlug[slug] = title
			idBySlug[slug] = id
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}

	apply := func(items []domain.PathRankItem) {
		for i := range items {
			if slug := extractPostSlugFromPath(items[i].Path); slug != "" {
				if title, ok := titleBySlug[slug]; ok {
					items[i].Title = title
					items[i].PostID = idBySlug[slug]
					continue
				}
				if items[i].PostID > 0 {
					if title, ok := titleByID[items[i].PostID]; ok {
						items[i].Title = title
						continue
					}
				}
			}
			items[i].PostID = 0
			items[i].Title = friendlyPathTitle(items[i].Path)
		}
	}
	apply(out.TopPaths.Human)
	apply(out.TopPaths.SearchBot)
	apply(out.TopPaths.AIBot)
	return nil
}

// ListCrawlerEvents 分页筛选近期爬虫抓取明细，并返回当前明细表内出现过的 Bot 名称清单。
func (s *Store) ListCrawlerEvents(ctx context.Context, filter domain.CrawlerEventFilter) (*domain.PagedResult[domain.CrawlerEvent], []string, error) {
	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	var where []string
	var args []any

	if filter.TrafficType == string(domain.TrafficTypeSearchBot) || filter.TrafficType == string(domain.TrafficTypeAIBot) {
		where = append(where, "traffic_type = ?")
		args = append(args, filter.TrafficType)
	}
	if bot := strings.TrimSpace(filter.BotName); bot != "" {
		where = append(where, "bot_name = ?")
		args = append(args, bot)
	}
	switch strings.ToLower(strings.TrimSpace(filter.StatusClass)) {
	case "2xx":
		where = append(where, "status_code >= 200 AND status_code < 300")
	case "3xx":
		where = append(where, "status_code >= 300 AND status_code < 400")
	case "4xx":
		where = append(where, "status_code >= 400 AND status_code < 500")
	case "5xx":
		where = append(where, "status_code >= 500")
	}
	if kw := strings.TrimSpace(filter.Query); kw != "" {
		escaped := escapeSQLLike(kw)
		likePat := "%" + escaped + "%"
		where = append(where, "(path LIKE ? ESCAPE '\\' OR bot_name LIKE ? ESCAPE '\\' OR user_agent LIKE ? ESCAPE '\\' OR ip_addr LIKE ? ESCAPE '\\')")
		args = append(args, likePat, likePat, likePat, likePat)
	}

	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM crawler_events"+whereSQL, args...).Scan(&total); err != nil {
		return nil, nil, err
	}

	offset := (page - 1) * pageSize
	queryArgs := append(append([]any{}, args...), pageSize, offset)
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT id, occurred_at, traffic_type, bot_name, bot_role,
		       method, path, resource_type, status_code, ip_addr, user_agent, duration_ms
		FROM crawler_events`+whereSQL+`
		ORDER BY occurred_at DESC, id DESC
		LIMIT ? OFFSET ?`, queryArgs...,
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	items := make([]domain.CrawlerEvent, 0, pageSize)
	for rows.Next() {
		var ev domain.CrawlerEvent
		var occurredRaw any
		var tt, role, rt string
		if err := rows.Scan(
			&ev.ID, &occurredRaw, &tt, &ev.BotName, &role,
			&ev.Method, &ev.Path, &rt, &ev.StatusCode, &ev.IPAddr, &ev.UserAgent, &ev.DurationMs,
		); err != nil {
			return nil, nil, err
		}
		ev.OccurredAt = parseTime(occurredRaw)
		ev.TrafficType = domain.TrafficType(tt)
		ev.BotRole = domain.BotRole(role)
		ev.ResourceType = domain.ResourceType(rt)
		items = append(items, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	botQuery := "SELECT DISTINCT bot_name FROM crawler_events"
	var botArgs []any
	if filter.TrafficType == string(domain.TrafficTypeSearchBot) || filter.TrafficType == string(domain.TrafficTypeAIBot) {
		botQuery += " WHERE traffic_type = ?"
		botArgs = append(botArgs, filter.TrafficType)
	}
	botQuery += " ORDER BY bot_name ASC"
	botRows, err := s.readDB.QueryContext(ctx, botQuery, botArgs...)
	if err != nil {
		return nil, nil, err
	}
	defer botRows.Close()
	availableBots := []string{}
	for botRows.Next() {
		var name string
		if err := botRows.Scan(&name); err != nil {
			return nil, nil, err
		}
		if name != "" {
			availableBots = append(availableBots, name)
		}
	}
	if err := botRows.Err(); err != nil {
		return nil, nil, err
	}

	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	return &domain.PagedResult[domain.CrawlerEvent]{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
	}, availableBots, nil
}

// CleanExpiredTrafficData 清理超出保留天数的近期爬虫明细、小时聚合与访客去重哈希（按日长期汇总永久保留）。
func (s *Store) CleanExpiredTrafficData(ctx context.Context, retentionDays int, now time.Time, loc *time.Location) (int64, error) {
	if retentionDays < 7 {
		retentionDays = domain.DefaultAnalyticsRetentionDays
	}
	if retentionDays > 365 {
		retentionDays = 365
	}
	if now.IsZero() {
		now = time.Now()
	}
	if loc == nil {
		loc = time.UTC
	}

	localNow := now.In(loc)
	eventCutoffUTC := formatTime(now.UTC().AddDate(0, 0, -retentionDays))
	hourCutoff := localNow.AddDate(0, 0, -retentionDays).Format("2006-01-02T15")
	// 访客去重哈希至少保留 90 天以保障 90 天看板的跨日去重 UV 精度。
	visitorDays := retentionDays
	if visitorDays < 90 {
		visitorDays = 90
	}
	visitorCutoffDay := localNow.AddDate(0, 0, -visitorDays).Format("2006-01-02")

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, "DELETE FROM crawler_events WHERE occurred_at < ?", eventCutoffUTC)
	if err != nil {
		return 0, fmt.Errorf("清理过期爬虫明细失败: %w", err)
	}
	deletedEvents, _ := res.RowsAffected()

	if _, err := tx.ExecContext(ctx, "DELETE FROM traffic_hourly_summary WHERE hour_bucket < ?", hourCutoff); err != nil {
		return 0, fmt.Errorf("清理过期小时流量统计失败: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM traffic_daily_visitors WHERE day < ?", visitorCutoffDay); err != nil {
		return 0, fmt.Errorf("清理过期访客去重哈希失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return deletedEvents, nil
}

func extractPostSlugFromPath(p string) string {
	if !strings.HasPrefix(p, "/posts/") {
		return ""
	}
	rest := strings.TrimPrefix(p, "/posts/")
	if strings.ContainsRune(rest, '/') {
		return ""
	}
	switch {
	case strings.HasSuffix(rest, ".html"):
		return strings.TrimSuffix(rest, ".html")
	case strings.HasSuffix(rest, ".md"):
		return strings.TrimSuffix(rest, ".md")
	default:
		return ""
	}
}

func friendlyPathTitle(p string) string {
	switch p {
	case "/":
		return "站点首页"
	case "/archives/":
		return "文章归档"
	case "/links/":
		return "友情链接"
	case "/search/":
		return "站内搜索"
	case "/llms.txt":
		return "LLMs 站点索引"
	case "/robots.txt":
		return "爬虫协议 (robots.txt)"
	case "/sitemap.xml":
		return "站点地图 (sitemap.xml)"
	case "/rss.xml":
		return "RSS 订阅源"
	case "/atom.xml":
		return "Atom 订阅源"
	default:
		return p
	}
}

func calcPct(part, total int64) float64 {
	if total <= 0 || part <= 0 {
		return 0
	}
	return math.Round((float64(part)/float64(total))*1000) / 10
}

func sortBotBreakdown(items []domain.BotBreakdownItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Hits != items[j].Hits {
			return items[i].Hits > items[j].Hits
		}
		return items[i].BotName < items[j].BotName
	})
}
