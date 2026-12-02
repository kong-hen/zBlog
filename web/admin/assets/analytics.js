/* zBlog 流量分析看板（真人 PV/UV、搜索引擎蜘蛛、AI 爬虫与 GEO 资源抓取观测） */
(function () {
  'use strict';

  var API = window.ZBlogAPI;
  var ICONS = window.ZBlogIcons;
  var esc = API.escapeHTML;

  var state = {
    range: '7d',
    breakdownTab: 'ai',
    contentTab: 'human',
    visibleSeries: { human: true, search: true, ai: true },
    eventFilter: {
      type: '',
      bot: '',
      status: '',
      q: '',
      page: 1,
      pageSize: 20
    },
    overview: null,
    events: null
  };

  var overviewSeq = 0;
  var eventsSeq = 0;
  var searchTimer = null;

  var RANGE_OPTIONS = [
    { key: '24h', label: '近 24 小时' },
    { key: '7d', label: '近 7 天' },
    { key: '30d', label: '近 30 天' },
    { key: '90d', label: '近 90 天' }
  ];

  var RESOURCE_LABELS = {
    html: 'HTML 页面',
    markdown: 'Markdown 镜像',
    llms: 'llms.txt',
    sitemap: '站点地图',
    feed: 'RSS / Atom',
    robots: 'robots.txt',
    other: '其他路径'
  };

  var ROLE_LABELS = {
    ai_search: '实时检索',
    ai_user: '用户引用',
    ai_training: '语料训练',
    search: '搜索引擎'
  };

  function fmtNum(n) {
    var v = Number(n || 0);
    if (!isFinite(v)) return '0';
    return v.toLocaleString('zh-CN');
  }

  function formatDeltaPill(cur, prev) {
    var c = Number(cur || 0);
    var p = Number(prev || 0);
    if (p <= 0) {
      if (c <= 0) return '<span class="an-delta an-delta-flat">持平</span>';
      return '<span class="an-delta an-delta-up">新增 ' + fmtNum(c) + '</span>';
    }
    var diff = ((c - p) / p) * 100;
    var rounded = Math.round(Math.abs(diff) * 10) / 10;
    if (rounded === 0) return '<span class="an-delta an-delta-flat">持平</span>';
    if (diff > 0) return '<span class="an-delta an-delta-up">+' + rounded + '%</span>';
    return '<span class="an-delta an-delta-down">-' + rounded + '%</span>';
  }

  function resourceBadgeHTML(rt) {
    var key = String(rt || 'other');
    var label = RESOURCE_LABELS[key] || key;
    var cls = 'badge';
    if (key === 'markdown' || key === 'llms') cls = 'badge badge-brand';
    else if (key === 'sitemap' || key === 'feed') cls = 'badge badge-success';
    else if (key === 'robots') cls = 'badge badge-warning';
    return '<span class="' + cls + '">' + esc(label) + '</span>';
  }

  function botRoleBadgeHTML(role, trafficType) {
    var r = String(role || '');
    var label = ROLE_LABELS[r] || (trafficType === 'ai_bot' ? 'AI 爬虫' : '搜索引擎');
    var cls = 'badge';
    if (r === 'ai_search' || r === 'ai_user') cls = 'badge badge-warning';
    else if (r === 'ai_training') cls = 'badge badge-brand';
    else if (r === 'search') cls = 'badge badge-success';
    return '<span class="' + cls + '">' + esc(label) + '</span>';
  }

  function statusCodeBadgeHTML(code) {
    var c = Number(code || 0);
    var cls = 'badge';
    if (c >= 200 && c < 300) cls = 'badge badge-success';
    else if (c >= 300 && c < 400) cls = 'badge badge-brand';
    else if (c >= 400 && c < 500) cls = 'badge badge-warning';
    else if (c >= 500) cls = 'badge badge-danger';
    var suffix = c === 304 ? ' 复爬' : '';
    return '<span class="' + cls + '">' + esc(String(c) + suffix) + '</span>';
  }

  function bindTablistKeyboard(tablistEl, onSelect) {
    if (!tablistEl) return;
    tablistEl.addEventListener('keydown', function (e) {
      var tabs = Array.prototype.slice.call(tablistEl.querySelectorAll('[role="tab"]'));
      if (!tabs.length) return;
      var idx = tabs.indexOf(document.activeElement);
      if (idx < 0) return;
      var nextIdx = idx;
      if (e.key === 'ArrowRight') nextIdx = (idx + 1) % tabs.length;
      else if (e.key === 'ArrowLeft') nextIdx = (idx - 1 + tabs.length) % tabs.length;
      else if (e.key === 'Home') nextIdx = 0;
      else if (e.key === 'End') nextIdx = tabs.length - 1;
      else return;
      e.preventDefault();
      tabs[nextIdx].focus();
      onSelect(tabs[nextIdx]);
    });
  }

  function renderKPICards(summary) {
    var s = summary || {};
    var totalBots = Number(s.search_bot_hits || 0) + Number(s.ai_bot_hits || 0);
    var errHits = Number(s.bot_error_hits || 0);
    var healthText = totalBots > 0
      ? (Math.round(((totalBots - errHits) / totalBots) * 1000) / 10).toFixed(1) + '%'
      : '-';
    var healthBadge = totalBots === 0
      ? '<span class="an-delta an-delta-flat">暂无抓取</span>'
      : (errHits === 0
        ? '<span class="an-delta an-delta-up">零异常</span>'
        : '<span class="an-delta an-delta-down">异常 ' + fmtNum(errHits) + '</span>');

    return '' +
      '<div class="an-kpi-grid">' +
        '<div class="stat-card an-kpi-card">' +
          '<div class="an-kpi-head">' +
            '<span class="stat-label">' + ICONS.svg('eye') + '<span>真人浏览量 (PV)</span></span>' +
            formatDeltaPill(s.human_pv, s.prev_human_pv) +
          '</div>' +
          '<div class="stat-value an-num">' + fmtNum(s.human_pv) + '</div>' +
          '<div class="stat-sub">独立访客 UV <strong class="an-num">' + fmtNum(s.human_uv) + '</strong></div>' +
        '</div>' +

        '<div class="stat-card an-kpi-card">' +
          '<div class="an-kpi-head">' +
            '<span class="stat-label">' + ICONS.svg('radar') + '<span>搜索引擎蜘蛛</span></span>' +
            formatDeltaPill(s.search_bot_hits, s.prev_search_bot_hits) +
          '</div>' +
          '<div class="stat-value an-num">' + fmtNum(s.search_bot_hits) + '</div>' +
          '<div class="stat-sub">活跃引擎 <strong class="an-num">' + fmtNum(s.search_bot_count) + '</strong> 个 · 3xx/304 <strong class="an-num">' + fmtNum(s.search_bot_3xx_hits != null ? s.search_bot_3xx_hits : 0) + '</strong></div>' +
        '</div>' +

        '<div class="stat-card an-kpi-card">' +
          '<div class="an-kpi-head">' +
            '<span class="stat-label">' + ICONS.svg('bot') + '<span>AI 爬虫抓取</span></span>' +
            formatDeltaPill(s.ai_bot_hits, s.prev_ai_bot_hits) +
          '</div>' +
          '<div class="stat-value an-num">' + fmtNum(s.ai_bot_hits) + '</div>' +
          '<div class="stat-sub">实时检索 <strong class="an-num">' + fmtNum(s.ai_search_hits) + '</strong> · 语料训练 <strong class="an-num">' + fmtNum(s.ai_training_hits) + '</strong></div>' +
        '</div>' +

        '<div class="stat-card an-kpi-card">' +
          '<div class="an-kpi-head">' +
            '<span class="stat-label">' + ICONS.svg('activity') + '<span>爬虫抓取健康率</span></span>' +
            healthBadge +
          '</div>' +
          '<div class="stat-value an-num">' + esc(healthText) + '</div>' +
          '<div class="stat-sub">4xx <strong class="an-num">' + fmtNum(s.bot_4xx_hits) + '</strong> · 5xx <strong class="an-num">' + fmtNum(s.bot_5xx_hits) + '</strong> · 2xx <strong class="an-num">' + fmtNum(s.bot_2xx_hits) + '</strong></div>' +
        '</div>' +
      '</div>';
  }

  function niceCeiling(maxVal) {
    if (maxVal <= 4) return 4;
    var exp = Math.pow(10, Math.floor(Math.log10(maxVal)));
    var norm = maxVal / exp;
    var step = norm <= 1.2 ? 1.2 : (norm <= 2 ? 2 : (norm <= 3 ? 3 : (norm <= 5 ? 5 : (norm <= 8 ? 8 : 10))));
    return Math.ceil(step * exp);
  }

  function renderTrendChart(trend, granularity) {
    var points = Array.isArray(trend) ? trend : [];
    var vis = state.visibleSeries;
    var maxVal = 0;
    points.forEach(function (pt) {
      if (vis.human && pt.human_pv > maxVal) maxVal = pt.human_pv;
      if (vis.search && pt.search_bot > maxVal) maxVal = pt.search_bot;
      if (vis.ai && pt.ai_bot > maxVal) maxVal = pt.ai_bot;
    });

    if (!points.length || maxVal === 0) {
      return '<div class="empty-state an-chart-empty">' +
        ICONS.svg('trending-up', 'icon-xl') +
        '<div class="empty-state-title">当前时间范围内暂无流量曲线数据</div>' +
        '<div style="font-size:12px;">有真人访问或爬虫抓取后将自动在此绘制趋势对比图</div>' +
      '</div>';
    }

    var W = 820;
    var H = 248;
    var padL = 48;
    var padR = 16;
    var padT = 16;
    var padB = 34;
    var plotW = W - padL - padR;
    var plotH = H - padT - padB;
    var yMax = niceCeiling(maxVal);
    var n = points.length;

    function xAt(i) {
      if (n <= 1) return padL + plotW / 2;
      return padL + (i / (n - 1)) * plotW;
    }
    function yAt(val) {
      return padT + plotH - (Math.max(0, Number(val || 0)) / yMax) * plotH;
    }

    // Y 轴 4 条辅助线
    var gridHTML = '';
    for (var g = 0; g <= 4; g++) {
      var val = Math.round((yMax * (4 - g)) / 4);
      var gy = padT + (plotH * g) / 4;
      gridHTML += '<line class="an-chart-grid" x1="' + padL + '" y1="' + gy.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + gy.toFixed(1) + '"></line>';
      gridHTML += '<text class="an-chart-axis" x="' + (padL - 8) + '" y="' + (gy + 4).toFixed(1) + '" text-anchor="end">' + fmtNum(val) + '</text>';
    }

    // X 轴稀疏刻度（最多 7 个标签，避免拥挤）
    var xLabelsHTML = '';
    var step = Math.max(1, Math.ceil((n - 1) / 6));
    for (var xi = 0; xi < n; xi += step) {
      xLabelsHTML += '<text class="an-chart-axis" x="' + xAt(xi).toFixed(1) + '" y="' + (H - 10) + '" text-anchor="middle">' + esc(points[xi].label) + '</text>';
    }
    if (n > 1 && (n - 1) % step !== 0 && (n - 1) - Math.floor((n - 1) / step) * step >= Math.ceil(step / 2)) {
      xLabelsHTML += '<text class="an-chart-axis" x="' + xAt(n - 1).toFixed(1) + '" y="' + (H - 10) + '" text-anchor="middle">' + esc(points[n - 1].label) + '</text>';
    }

    function buildSeries(key, cls, fillArea) {
      var coords = points.map(function (pt, i) {
        return xAt(i).toFixed(1) + ',' + yAt(pt[key]).toFixed(1);
      });
      var out = '';
      if (fillArea && n > 1) {
        var areaPts = xAt(0).toFixed(1) + ',' + (padT + plotH).toFixed(1) + ' ' +
          coords.join(' ') + ' ' +
          xAt(n - 1).toFixed(1) + ',' + (padT + plotH).toFixed(1);
        out += '<polygon class="an-area ' + cls + '" points="' + areaPts + '"></polygon>';
      }
      if (n > 1) {
        out += '<polyline class="an-line ' + cls + '" points="' + coords.join(' ') + '"></polyline>';
      } else {
        out += '<circle class="an-dot ' + cls + '" cx="' + xAt(0).toFixed(1) + '" cy="' + yAt(points[0][key]).toFixed(1) + '" r="4"></circle>';
      }
      return out;
    }

    var seriesHTML = '';
    if (vis.human) seriesHTML += buildSeries('human_pv', 'an-series-human', true);
    if (vis.search) seriesHTML += buildSeries('search_bot', 'an-series-search', false);
    if (vis.ai) seriesHTML += buildSeries('ai_bot', 'an-series-ai', false);

    return '' +
      '<div class="an-chart-stage" data-granularity="' + esc(granularity || 'day') + '">' +
        '<svg class="an-chart-svg" viewBox="0 0 ' + W + ' ' + H + '" role="img" aria-label="真人浏览量、搜索引擎蜘蛛与 AI 爬虫访问趋势图">' +
          gridHTML +
          xLabelsHTML +
          seriesHTML +
          '<line class="an-crosshair" id="an-crosshair" x1="0" y1="' + padT + '" x2="0" y2="' + (padT + plotH) + '" hidden></line>' +
          '<circle class="an-hover-dot an-series-human" id="an-dot-human" r="4" hidden></circle>' +
          '<circle class="an-hover-dot an-series-search" id="an-dot-search" r="4" hidden></circle>' +
          '<circle class="an-hover-dot an-series-ai" id="an-dot-ai" r="4" hidden></circle>' +
          '<rect class="an-chart-hit" id="an-chart-hit" x="' + padL + '" y="' + padT + '" width="' + plotW + '" height="' + plotH + '"></rect>' +
        '</svg>' +
        '<div class="an-chart-tooltip" id="an-chart-tooltip" hidden></div>' +
      '</div>';
  }

  // SVGElement 不支持 HTMLElement.hidden 属性反射，改用属性接口匹配全局 [hidden] 样式
  function setSVGHidden(el, isHidden) {
    if (!el) return;
    if (isHidden) {
      el.setAttribute('hidden', '');
    } else {
      el.removeAttribute('hidden');
    }
  }

  function bindChartHover(stage, points, granularity) {
    if (!stage || !points || !points.length) return;
    var hit = stage.querySelector('#an-chart-hit');
    var line = stage.querySelector('#an-crosshair');
    var dotH = stage.querySelector('#an-dot-human');
    var dotS = stage.querySelector('#an-dot-search');
    var dotA = stage.querySelector('#an-dot-ai');
    var tip = stage.querySelector('#an-chart-tooltip');
    if (!hit || !tip) return;

    var W = 820;
    var H = 248;
    var padL = 48;
    var padR = 16;
    var padT = 16;
    var padB = 34;
    var plotW = W - padL - padR;
    var plotH = H - padT - padB;
    var vis = state.visibleSeries;
    var maxVal = 0;
    points.forEach(function (pt) {
      if (vis.human && pt.human_pv > maxVal) maxVal = pt.human_pv;
      if (vis.search && pt.search_bot > maxVal) maxVal = pt.search_bot;
      if (vis.ai && pt.ai_bot > maxVal) maxVal = pt.ai_bot;
    });
    if (maxVal === 0) return;
    var yMax = niceCeiling(maxVal);
    var n = points.length;

    function xAt(i) {
      return n <= 1 ? padL + plotW / 2 : padL + (i / (n - 1)) * plotW;
    }
    function yAt(val) {
      return padT + plotH - (Math.max(0, Number(val || 0)) / yMax) * plotH;
    }

    function hideHover() {
      setSVGHidden(line, true);
      setSVGHidden(dotH, true);
      setSVGHidden(dotS, true);
      setSVGHidden(dotA, true);
      tip.hidden = true;
    }

    hit.addEventListener('pointermove', function (e) {
      var rect = hit.getBoundingClientRect();
      if (!rect.width) return;
      var ratio = Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width));
      var idx = n <= 1 ? 0 : Math.round(ratio * (n - 1));
      var pt = points[idx];
      if (!pt) return;

      var cx = xAt(idx);
      if (line) {
        line.setAttribute('x1', cx.toFixed(1));
        line.setAttribute('x2', cx.toFixed(1));
        setSVGHidden(line, false);
      }
      if (dotH) {
        dotH.setAttribute('cx', cx.toFixed(1));
        dotH.setAttribute('cy', yAt(pt.human_pv).toFixed(1));
        setSVGHidden(dotH, !vis.human);
      }
      if (dotS) {
        dotS.setAttribute('cx', cx.toFixed(1));
        dotS.setAttribute('cy', yAt(pt.search_bot).toFixed(1));
        setSVGHidden(dotS, !vis.search);
      }
      if (dotA) {
        dotA.setAttribute('cx', cx.toFixed(1));
        dotA.setAttribute('cy', yAt(pt.ai_bot).toFixed(1));
        setSVGHidden(dotA, !vis.ai);
      }

      var title = granularity === 'hour'
        ? esc(pt.bucket.replace('T', ' ') + ':00')
        : esc(pt.bucket);
      var uvRow = granularity === 'day'
        ? '<div class="an-tip-row"><span class="an-tip-dot an-dot-muted"></span><span>独立访客 UV</span><strong class="an-num">' + fmtNum(pt.human_uv) + '</strong></div>'
        : '';

      tip.innerHTML =
        '<div class="an-tip-title">' + title + '</div>' +
        '<div class="an-tip-row"><span class="an-tip-dot an-dot-human"></span><span>真人 PV</span><strong class="an-num">' + fmtNum(pt.human_pv) + '</strong></div>' +
        uvRow +
        '<div class="an-tip-row"><span class="an-tip-dot an-dot-search"></span><span>搜索蜘蛛</span><strong class="an-num">' + fmtNum(pt.search_bot) + '</strong></div>' +
        '<div class="an-tip-row"><span class="an-tip-dot an-dot-ai"></span><span>AI 爬虫</span><strong class="an-num">' + fmtNum(pt.ai_bot) + '</strong></div>';
      tip.hidden = false;

      var stageRect = stage.getBoundingClientRect();
      var leftPx = e.clientX - stageRect.left + 14;
      if (leftPx + 178 > stageRect.width) {
        leftPx = Math.max(8, e.clientX - stageRect.left - 184);
      }
      tip.style.left = leftPx + 'px';
      tip.style.top = '12px';
    });

    hit.addEventListener('pointerleave', hideHover);
  }

  function renderBreakdownPanel(ov) {
    var tab = state.breakdownTab;
    if (tab === 'resources') {
      var resList = ov.resources || [];
      if (!resList.length) {
        return '<div class="empty-state an-compact-empty">' + ICONS.svg('layers', 'icon-lg') + '<div>暂无爬虫资源抓取记录</div></div>';
      }
      var maxTot = resList[0].total || 1;
      return '<div class="an-rank-list">' + resList.map(function (r) {
        var sPct = maxTot > 0 ? Math.round((r.search_bot / maxTot) * 100) : 0;
        var aPct = maxTot > 0 ? Math.round((r.ai_bot / maxTot) * 100) : 0;
        return '<div class="an-rank-row">' +
          '<div class="an-rank-top">' +
            '<div class="an-rank-name">' + resourceBadgeHTML(r.resource_type) + '</div>' +
            '<div class="an-rank-meta an-num">' +
              '<span class="an-meta-search">蜘蛛 ' + fmtNum(r.search_bot) + '</span>' +
              '<span class="an-meta-ai">AI ' + fmtNum(r.ai_bot) + '</span>' +
              '<strong>' + fmtNum(r.total) + '</strong>' +
              '<span class="an-pct">' + Number(r.share_pct || 0).toFixed(1) + '%</span>' +
            '</div>' +
          '</div>' +
          '<div class="an-bar-track an-bar-stacked">' +
            '<span class="an-bar-fill an-bar-search" style="width:' + sPct + '%"></span>' +
            '<span class="an-bar-fill an-bar-ai" style="width:' + aPct + '%"></span>' +
          '</div>' +
        '</div>';
      }).join('') + '</div>';
    }

    var isAI = tab === 'ai';
    var items = isAI ? (ov.ai_bots || []) : (ov.search_bots || []);
    if (!items.length) {
      return '<div class="empty-state an-compact-empty">' +
        ICONS.svg(isAI ? 'bot' : 'radar', 'icon-lg') +
        '<div>当前周期内暂无' + (isAI ? ' AI 爬虫' : '搜索引擎蜘蛛') + '抓取</div>' +
      '</div>';
    }
    var maxHits = items[0].hits || 1;
    var barCls = isAI ? 'an-bar-ai' : 'an-bar-search';
    return '<div class="an-rank-list">' + items.map(function (b) {
      var widthPct = Math.max(2, Math.round((b.hits / maxHits) * 100));
      var errCnt = Number(b.status_4xx || 0) + Number(b.status_5xx || 0);
      return '<div class="an-rank-row">' +
        '<div class="an-rank-top">' +
          '<div class="an-rank-name">' +
            '<span class="an-bot-title">' + esc(b.bot_name) + '</span>' +
            botRoleBadgeHTML(b.bot_role, isAI ? 'ai_bot' : 'search_bot') +
          '</div>' +
          '<div class="an-rank-meta an-num">' +
            '<strong>' + fmtNum(b.hits) + '</strong>' +
            '<span class="an-pct">' + Number(b.share_pct || 0).toFixed(1) + '%</span>' +
          '</div>' +
        '</div>' +
        '<div class="an-bar-track"><span class="an-bar-fill ' + barCls + '" style="width:' + widthPct + '%"></span></div>' +
        '<div class="an-bot-status-line an-num">' +
          '<span>2xx ' + fmtNum(b.status_2xx) + '</span>' +
          '<span>3xx/304 ' + fmtNum(b.status_3xx) + '</span>' +
          (errCnt > 0 ? '<span class="an-status-err">异常 ' + fmtNum(errCnt) + '</span>' : '<span>异常 0</span>') +
        '</div>' +
      '</div>';
    }).join('') + '</div>';
  }

  function renderContentPanel(ov) {
    var tab = state.contentTab;
    if (tab === 'referrers') {
      var refs = ov.top_referrers || [];
      if (!refs.length) {
        return '<div class="empty-state an-compact-empty">' + ICONS.svg('globe', 'icon-lg') + '<div>暂无真人外部来源记录</div></div>';
      }
      var maxRef = refs[0].hits || 1;
      return '<div class="an-rank-list">' + refs.map(function (r) {
        var label = r.host === 'direct' ? '直接访问 / 书签' : r.host;
        var w = Math.max(2, Math.round((r.hits / maxRef) * 100));
        return '<div class="an-rank-row">' +
          '<div class="an-rank-top">' +
            '<div class="an-rank-name"><span class="an-bot-title">' + esc(label) + '</span></div>' +
            '<div class="an-rank-meta an-num"><strong>' + fmtNum(r.hits) + '</strong><span class="an-pct">' + Number(r.share_pct || 0).toFixed(1) + '%</span></div>' +
          '</div>' +
          '<div class="an-bar-track"><span class="an-bar-fill an-bar-human" style="width:' + w + '%"></span></div>' +
        '</div>';
      }).join('') + '</div>';
    }

    if (tab === 'errors') {
      var errs = ov.error_paths || [];
      if (!errs.length) {
        return '<div class="empty-state an-compact-empty">' + ICONS.svg('check-circle', 'icon-lg') + '<div>爬虫未遇到 4xx / 5xx 异常路径</div></div>';
      }
      return '<div class="an-rank-list">' + errs.map(function (ep) {
        return '<div class="an-rank-row">' +
          '<div class="an-rank-top">' +
            '<div class="an-rank-name an-path-col">' +
              '<span class="an-path-mono" title="' + esc(ep.path) + '">' + esc(ep.path) + '</span>' +
              resourceBadgeHTML(ep.resource_type) +
            '</div>' +
            '<div class="an-rank-meta an-num">' +
              '<span class="an-meta-search">蜘蛛 ' + fmtNum(ep.search_bot) + '</span>' +
              '<span class="an-meta-ai">AI ' + fmtNum(ep.ai_bot) + '</span>' +
              '<span class="badge badge-danger">' + fmtNum(ep.error_hits) + ' 次异常</span>' +
            '</div>' +
          '</div>' +
        '</div>';
      }).join('') + '</div>' +
      '<div class="an-panel-foot">' +
        '<span>发现旧链接失效？可前往 <a href="#settings">站点设置 · 重定向管理</a> 配置 301 跳转。</span>' +
      '</div>';
    }

    var topPaths = ov.top_paths || {};
    var list = tab === 'human'
      ? (topPaths.human || [])
      : (tab === 'search_bot' ? (topPaths.search_bot || []) : (topPaths.ai_bot || []));
    if (!list.length) {
      return '<div class="empty-state an-compact-empty">' + ICONS.svg('file-text', 'icon-lg') + '<div>当前维度暂无受访内容</div></div>';
    }
    var maxP = list[0].hits || 1;
    var barCls = tab === 'human' ? 'an-bar-human' : (tab === 'search_bot' ? 'an-bar-search' : 'an-bar-ai');
    return '<div class="an-rank-list">' + list.map(function (it) {
      var w = Math.max(2, Math.round((it.hits / maxP) * 100));
      var titleHTML = it.post_id
        ? '<a href="#posts/' + Number(it.post_id) + '" class="an-path-title">' + esc(it.title || it.path) + '</a>'
        : '<span class="an-path-title">' + esc(it.title || it.path) + '</span>';
      var showSubPath = it.title && it.title !== it.path;
      return '<div class="an-rank-row">' +
        '<div class="an-rank-top">' +
          '<div class="an-path-stack">' +
            '<div class="an-rank-name">' + titleHTML + (tab !== 'human' ? resourceBadgeHTML(it.resource_type) : '') + '</div>' +
            (showSubPath ? '<div class="an-path-mono" title="' + esc(it.path) + '">' + esc(it.path) + '</div>' : '') +
          '</div>' +
          '<div class="an-rank-meta an-num">' +
            '<strong>' + fmtNum(it.hits) + '</strong>' +
            '<span class="an-pct">' + Number(it.share_pct || 0).toFixed(1) + '%</span>' +
          '</div>' +
        '</div>' +
        '<div class="an-bar-track"><span class="an-bar-fill ' + barCls + '" style="width:' + w + '%"></span></div>' +
      '</div>';
    }).join('') + '</div>';
  }

  function renderEventsTableBody(data) {
    var items = (data && data.items) || [];
    if (!items.length) {
      return '<div class="empty-state" style="padding:36px 16px;">' +
        ICONS.svg('bot', 'icon-xl') +
        '<div class="empty-state-title">没有匹配的爬虫抓取记录</div>' +
        '<div style="font-size:12px;">调整筛选条件，或等待搜索引擎蜘蛛 / AI 爬虫来访</div>' +
      '</div>';
    }

    var rowsHTML = items.map(function (ev) {
      var typeBadge = ev.traffic_type === 'ai_bot'
        ? '<span class="badge badge-warning">AI 爬虫</span>'
        : '<span class="badge badge-success">搜索蜘蛛</span>';
      return '<tr>' +
        '<td data-label="时间" class="an-cell-nowrap an-num">' + esc(API.formatDate(ev.occurred_at)) + '</td>' +
        '<td data-label="爬虫">' +
          '<div class="an-ev-bot">' +
            '<strong>' + esc(ev.bot_name) + '</strong>' +
            '<div class="an-ev-tags">' + typeBadge + botRoleBadgeHTML(ev.bot_role, ev.traffic_type) + '</div>' +
          '</div>' +
        '</td>' +
        '<td data-label="抓取路径">' +
          '<div class="an-ev-path">' +
            '<span class="an-path-mono" title="' + esc(ev.path) + '">' + esc(ev.path) + '</span>' +
            resourceBadgeHTML(ev.resource_type) +
          '</div>' +
        '</td>' +
        '<td data-label="状态码" class="an-cell-nowrap">' + statusCodeBadgeHTML(ev.status_code) + '</td>' +
        '<td data-label="来源 IP" class="an-cell-nowrap an-mono">' + esc(ev.ip_addr || '-') + '</td>' +
        '<td data-label="耗时 / UA">' +
          '<div class="an-ev-ua">' +
            '<span class="an-num an-ev-ms">' + Number(ev.duration_ms || 0) + ' ms</span>' +
            '<span class="an-ua-ellipsis" title="' + esc(ev.user_agent || '') + '">' + esc(ev.user_agent || '-') + '</span>' +
          '</div>' +
        '</td>' +
      '</tr>';
    }).join('');

    var total = Number(data.total || 0);
    var page = Number(data.page || 1);
    var totalPages = Number(data.total_pages || 1);

    return '' +
      '<div tabindex="0" role="region" aria-label="爬虫抓取明细列表" class="table-wrap an-table-wrap">' +
        '<table class="table an-events-table">' +
          '<thead><tr>' +
            '<th scope="col">时间</th>' +
            '<th scope="col">爬虫</th>' +
            '<th scope="col">抓取路径</th>' +
            '<th scope="col">状态码</th>' +
            '<th scope="col">来源 IP</th>' +
            '<th scope="col">耗时 / User-Agent</th>' +
          '</tr></thead>' +
          '<tbody>' + rowsHTML + '</tbody>' +
        '</table>' +
      '</div>' +
      '<div class="pagination">' +
        '<span>共 <strong class="an-num">' + fmtNum(total) + '</strong> 条爬虫记录 · 第 ' + page + ' / ' + Math.max(1, totalPages) + ' 页</span>' +
        '<div class="toolbar-group">' +
          '<button type="button" class="btn btn-sm" id="an-ev-prev"' + (page <= 1 ? ' disabled' : '') + '>' + ICONS.svg('chevron-left') + '<span>上一页</span></button>' +
          '<button type="button" class="btn btn-sm" id="an-ev-next"' + (page >= totalPages ? ' disabled' : '') + '><span>下一页</span>' + ICONS.svg('chevron-right') + '</button>' +
        '</div>' +
      '</div>';
  }

  function openRetentionModal(currentDays, onSaved) {
    var days = Number(currentDays || 30);
    var presets = [7, 14, 30, 60, 90];
    var presetBtns = presets.map(function (d) {
      return '<button type="button" class="btn btn-sm an-preset-day' + (d === days ? ' btn-primary' : '') + '" data-preset-days="' + d + '">' + d + ' 天</button>';
    }).join('');

    var ov = API.openModal({
      title: '爬虫明细日志保留策略',
      body:
        '<p class="an-modal-desc">按日流量趋势与热门排行会长期聚合保留；近期单条爬虫来访明细与小时趋势将按此处配置的天数自动滚动清理。</p>' +
        '<div class="form-group">' +
          '<label class="form-label" for="an-retention-input">明细保留天数（7 – 365 天）</label>' +
          '<div class="toolbar-group" style="margin-bottom:10px;">' + presetBtns + '</div>' +
          '<input id="an-retention-input" class="input" type="number" min="7" max="365" value="' + days + '">' +
        '</div>' +
        '<div id="an-retention-err" class="form-error" hidden></div>',
      footer:
        '<button type="button" class="btn" data-modal-close>取消</button>' +
        '<button type="button" class="btn btn-primary" id="btn-an-retention-save">' + ICONS.svg('check') + '<span>保存并立即清理</span></button>'
    });
    if (!ov) return;

    var inputEl = ov.querySelector('#an-retention-input');
    var errEl = ov.querySelector('#an-retention-err');
    var saveBtn = ov.querySelector('#btn-an-retention-save');

    ov.querySelectorAll('[data-preset-days]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var val = btn.getAttribute('data-preset-days');
        if (inputEl) inputEl.value = val;
        ov.querySelectorAll('[data-preset-days]').forEach(function (b) {
          b.classList.toggle('btn-primary', b === btn);
        });
      });
    });

    saveBtn.addEventListener('click', async function () {
      errEl.hidden = true;
      var val = parseInt(inputEl ? inputEl.value : '', 10);
      if (isNaN(val) || val < 7 || val > 365) {
        errEl.textContent = '请输入 7 到 365 之间的整数天数';
        errEl.hidden = false;
        return;
      }
      API.setButtonLoading(saveBtn, true, '保存中...');
      try {
        var res = await API.post('/api/analytics/cleanup', { retention_days: val });
        API.closeModal();
        API.toast(res.message || ('已更新保留期为 ' + val + ' 天'), 'success');
        if (typeof onSaved === 'function') onSaved(res.retention_days || val);
      } catch (err) {
        errEl.textContent = err.message || '保存失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(saveBtn, false);
      }
    });
  }

  function renderAnalyticsView(ws) {
    clearTimeout(searchTimer);
    var routeSeq = ws.dataset.routeSeq || '';

    var rangeTabsHTML = RANGE_OPTIONS.map(function (opt) {
      var active = state.range === opt.key;
      return '<button type="button" role="tab" class="an-seg-btn' + (active ? ' is-active' : '') + '" data-an-range="' + opt.key + '" aria-selected="' + (active ? 'true' : 'false') + '">' + esc(opt.label) + '</button>';
    }).join('');

    ws.innerHTML =
      '<div class="an-page">' +
        '<div class="toolbar an-topbar">' +
          '<div class="an-seg" role="tablist" aria-label="统计时间范围" id="an-range-tabs">' + rangeTabsHTML + '</div>' +
          '<div class="toolbar-group">' +
            '<button type="button" class="btn btn-sm" id="btn-an-retention">' + ICONS.svg('clock') + '<span id="an-retention-label">明细保留 30 天</span></button>' +
            '<button type="button" class="btn btn-sm" id="btn-an-refresh">' + ICONS.svg('refresh-cw') + '<span>刷新</span></button>' +
          '</div>' +
        '</div>' +

        '<div id="an-cdn-banner" hidden></div>' +
        '<div id="an-kpi-host"><div class="boot-loading" style="min-height:110px;"><span class="spinner"></span><span>加载流量概览...</span></div></div>' +

        '<div class="card an-chart-card">' +
          '<div class="card-header an-card-head-wrap">' +
            '<h2 class="card-title">访问与抓取趋势</h2>' +
            '<div class="an-legend-group" role="group" aria-label="切换趋势曲线">' +
              '<button type="button" class="an-legend-btn' + (state.visibleSeries.human ? ' is-on' : '') + '" data-an-series="human" aria-pressed="' + (state.visibleSeries.human ? 'true' : 'false') + '"><span class="an-tip-dot an-dot-human"></span><span>真人 PV</span></button>' +
              '<button type="button" class="an-legend-btn' + (state.visibleSeries.search ? ' is-on' : '') + '" data-an-series="search" aria-pressed="' + (state.visibleSeries.search ? 'true' : 'false') + '"><span class="an-tip-dot an-dot-search"></span><span>搜索蜘蛛</span></button>' +
              '<button type="button" class="an-legend-btn' + (state.visibleSeries.ai ? ' is-on' : '') + '" data-an-series="ai" aria-pressed="' + (state.visibleSeries.ai ? 'true' : 'false') + '"><span class="an-tip-dot an-dot-ai"></span><span>AI 爬虫</span></button>' +
            '</div>' +
          '</div>' +
          '<div class="card-body" id="an-chart-host"></div>' +
        '</div>' +

        '<div class="an-split-grid">' +
          '<div class="card">' +
            '<div class="card-header an-card-head-tabs">' +
              '<h2 class="card-title">爬虫与资源构成</h2>' +
              '<div class="an-inline-tabs" role="tablist" aria-label="爬虫与资源构成切换" id="an-breakdown-tabs">' +
                '<button type="button" role="tab" class="an-tab-btn" data-an-btab="ai" aria-selected="' + (state.breakdownTab === 'ai' ? 'true' : 'false') + '">AI 爬虫</button>' +
                '<button type="button" role="tab" class="an-tab-btn" data-an-btab="search" aria-selected="' + (state.breakdownTab === 'search' ? 'true' : 'false') + '">搜索引擎</button>' +
                '<button type="button" role="tab" class="an-tab-btn" data-an-btab="resources" aria-selected="' + (state.breakdownTab === 'resources' ? 'true' : 'false') + '">GEO 资源</button>' +
              '</div>' +
            '</div>' +
            '<div class="card-body" id="an-breakdown-host"></div>' +
          '</div>' +

          '<div class="card">' +
            '<div class="card-header an-card-head-tabs">' +
              '<h2 class="card-title">受访内容与来源</h2>' +
              '<div class="an-inline-tabs" role="tablist" aria-label="受访内容维度切换" id="an-content-tabs">' +
                '<button type="button" role="tab" class="an-tab-btn" data-an-ctab="human" aria-selected="' + (state.contentTab === 'human' ? 'true' : 'false') + '">真人最爱</button>' +
                '<button type="button" role="tab" class="an-tab-btn" data-an-ctab="search_bot" aria-selected="' + (state.contentTab === 'search_bot' ? 'true' : 'false') + '">蜘蛛常抓</button>' +
                '<button type="button" role="tab" class="an-tab-btn" data-an-ctab="ai_bot" aria-selected="' + (state.contentTab === 'ai_bot' ? 'true' : 'false') + '">AI 常读</button>' +
                '<button type="button" role="tab" class="an-tab-btn" data-an-ctab="referrers" aria-selected="' + (state.contentTab === 'referrers' ? 'true' : 'false') + '">外部来源</button>' +
                '<button type="button" role="tab" class="an-tab-btn" data-an-ctab="errors" aria-selected="' + (state.contentTab === 'errors' ? 'true' : 'false') + '">抓取异常</button>' +
              '</div>' +
            '</div>' +
            '<div class="card-body" id="an-content-host"></div>' +
          '</div>' +
        '</div>' +

        '<div class="card an-events-card">' +
          '<div class="card-header an-card-head-wrap">' +
            '<h2 class="card-title">爬虫抓取明细</h2>' +
            '<div class="toolbar-group an-ev-filters">' +
              '<select id="an-f-type" class="select an-select-sm" aria-label="按爬虫类型筛选">' +
                '<option value="">全部爬虫</option>' +
                '<option value="ai_bot"' + (state.eventFilter.type === 'ai_bot' ? ' selected' : '') + '>AI 爬虫</option>' +
                '<option value="search_bot"' + (state.eventFilter.type === 'search_bot' ? ' selected' : '') + '>搜索引擎蜘蛛</option>' +
              '</select>' +
              '<select id="an-f-bot" class="select an-select-sm" aria-label="按具体爬虫筛选"><option value="">全部名称</option></select>' +
              '<select id="an-f-status" class="select an-select-sm" aria-label="按状态码筛选">' +
                '<option value="">全部状态码</option>' +
                '<option value="2xx"' + (state.eventFilter.status === '2xx' ? ' selected' : '') + '>2xx 正常</option>' +
                '<option value="3xx"' + (state.eventFilter.status === '3xx' ? ' selected' : '') + '>3xx / 304 复爬</option>' +
                '<option value="4xx"' + (state.eventFilter.status === '4xx' ? ' selected' : '') + '>4xx 客户端错误</option>' +
                '<option value="5xx"' + (state.eventFilter.status === '5xx' ? ' selected' : '') + '>5xx 服务端异常</option>' +
              '</select>' +
              '<div class="search-box an-ev-search">' + ICONS.svg('search') + '<input id="an-f-q" class="input" type="search" placeholder="筛选路径 / IP / UA..." value="' + esc(state.eventFilter.q) + '" aria-label="搜索爬虫记录"></div>' +
            '</div>' +
          '</div>' +
          '<div class="card-body" style="padding:0;" id="an-events-host"></div>' +
        '</div>' +
      '</div>';

    API.animateEnter(ws);

    var kpiHost = document.getElementById('an-kpi-host');
    var chartHost = document.getElementById('an-chart-host');
    var breakdownHost = document.getElementById('an-breakdown-host');
    var contentHost = document.getElementById('an-content-host');
    var eventsHost = document.getElementById('an-events-host');
    var cdnBanner = document.getElementById('an-cdn-banner');
    var retentionLabel = document.getElementById('an-retention-label');
    var refreshBtn = document.getElementById('btn-an-refresh');

    function isStale() {
      return (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws);
    }

    function paintOverviewDerived() {
      if (!state.overview) return;
      var ov = state.overview;
      chartHost.innerHTML = renderTrendChart(ov.trend, ov.granularity);
      bindChartHover(chartHost.querySelector('.an-chart-stage'), ov.trend, ov.granularity);
      breakdownHost.innerHTML = renderBreakdownPanel(ov);
      contentHost.innerHTML = renderContentPanel(ov);
    }

    async function loadOverview(showSpinner) {
      var seq = ++overviewSeq;
      if (showSpinner && kpiHost.querySelector('.an-kpi-grid')) {
        API.setContainerLoading(ws.querySelector('.an-page'), true, '刷新流量数据...');
      }
      try {
        var data = await API.get('/api/analytics/overview?range=' + encodeURIComponent(state.range));
        if (seq !== overviewSeq || isStale()) return;
        state.overview = data;

        if (retentionLabel) {
          retentionLabel.textContent = '明细保留 ' + Number(data.retention_days || 30) + ' 天';
        }
        if (cdnBanner) {
          var hdr = data.cdn_hint && data.cdn_hint.real_ip_header;
          if (!hdr || hdr === 'X-Forwarded-For') {
            cdnBanner.hidden = false;
            cdnBanner.innerHTML =
              '<div class="inline-notice an-cdn-hint">' +
                ICONS.svg('info') +
                '<span>接入腾讯云 EdgeOne 时，建议仅缓存 <code>/assets/*</code> 与 <code>/uploads/*</code>（HTML、<code>.md</code> 与 <code>llms.txt</code> 不缓存），并在 <a href="#settings">站点设置 · 系统设置</a> 将真实 IP 请求头设为 <code>EO-Connecting-IP</code>。</span>' +
              '</div>';
          } else {
            cdnBanner.hidden = true;
            cdnBanner.innerHTML = '';
          }
        }

        kpiHost.innerHTML = renderKPICards(data.summary);
        paintOverviewDerived();
      } catch (err) {
        if (seq !== overviewSeq || isStale()) return;
        kpiHost.innerHTML = '<div class="card"><div class="empty-state">' + ICONS.svg('alert-triangle', 'icon-xl') + '<div>加载流量概览失败：' + esc(err.message) + '</div></div></div>';
      } finally {
        if (seq === overviewSeq && !isStale()) {
          API.setContainerLoading(ws.querySelector('.an-page'), false);
        }
      }
    }

    async function loadEvents(retryOpts) {
      var opts = retryOpts || {};
      var seq = ++eventsSeq;
      var f = state.eventFilter;
      var params = new URLSearchParams();
      if (f.type) params.set('type', f.type);
      if (f.bot) params.set('bot', f.bot);
      if (f.status) params.set('status', f.status);
      if (f.q) params.set('q', f.q);
      params.set('page', String(f.page));
      params.set('page_size', String(f.pageSize));

      if (eventsHost.querySelector('table')) {
        API.setContainerLoading(eventsHost, true, '筛选爬虫明细...');
      } else {
        eventsHost.innerHTML = '<div class="boot-loading" style="min-height:140px;"><span class="spinner"></span><span>加载爬虫抓取明细...</span></div>';
      }

      try {
        var data = await API.get('/api/analytics/events?' + params.toString());
        if (seq !== eventsSeq || isStale()) return;

        var bots = Array.isArray(data.available_bots) ? data.available_bots : [];
        // 若当前选中的爬虫已不在可用列表中，自动清空名称筛选并重拉一次（防死循环）
        if (f.bot && bots.indexOf(f.bot) === -1 && !opts.retriedBot) {
          state.eventFilter.bot = '';
          state.eventFilter.page = 1;
          var curBotSel = document.getElementById('an-f-bot');
          if (curBotSel) curBotSel.value = '';
          return loadEvents({ retriedBot: true, retriedPage: Boolean(opts.retriedPage) });
        }

        var items = Array.isArray(data.items) ? data.items : [];
        // 若总条数大于 0 但当前页为空，自动回退至有效末页并重拉一次（防困死空页）
        if (Number(data.total || 0) > 0 && items.length === 0 && state.eventFilter.page > 1 && !opts.retriedPage) {
          var fallbackPage = Math.max(1, Number(data.total_pages || 1));
          if (fallbackPage !== state.eventFilter.page) {
            state.eventFilter.page = fallbackPage;
            return loadEvents({ retriedBot: Boolean(opts.retriedBot), retriedPage: true });
          }
        }

        state.events = data;

        // 同步可用爬虫下拉选项并保留当前选中值。
        var botSel = document.getElementById('an-f-bot');
        if (botSel) {
          var selOpts = '<option value="">全部名称</option>' + bots.map(function (b) {
            return '<option value="' + esc(b) + '"' + (f.bot === b ? ' selected' : '') + '>' + esc(b) + '</option>';
          }).join('');
          botSel.innerHTML = selOpts;
        }

        eventsHost.innerHTML = renderEventsTableBody(data);
        var prevBtn = document.getElementById('an-ev-prev');
        var nextBtn = document.getElementById('an-ev-next');
        if (prevBtn) {
          prevBtn.addEventListener('click', function () {
            if (state.eventFilter.page > 1) {
              state.eventFilter.page--;
              loadEvents();
            }
          });
        }
        if (nextBtn) {
          nextBtn.addEventListener('click', function () {
            if (state.eventFilter.page < Number(data.total_pages || 1)) {
              state.eventFilter.page++;
              loadEvents();
            }
          });
        }
      } catch (err) {
        if (seq !== eventsSeq || isStale()) return;
        eventsHost.innerHTML = '<div class="empty-state">' + ICONS.svg('alert-triangle', 'icon-lg') + '<div>加载爬虫明细失败：' + esc(err.message) + '</div></div>';
      } finally {
        if (seq === eventsSeq && !isStale()) {
          API.setContainerLoading(eventsHost, false);
        }
      }
    }

    // 绑定时间范围切换（点击 + 方向键）
    var rangeTabs = document.getElementById('an-range-tabs');
    function selectRangeTab(btn) {
      var nextRange = btn.getAttribute('data-an-range');
      if (!nextRange || nextRange === state.range) return;
      state.range = nextRange;
      rangeTabs.querySelectorAll('[data-an-range]').forEach(function (b) {
        var on = b === btn;
        b.classList.toggle('is-active', on);
        b.setAttribute('aria-selected', on ? 'true' : 'false');
      });
      loadOverview(true);
    }
    rangeTabs.querySelectorAll('[data-an-range]').forEach(function (btn) {
      btn.addEventListener('click', function () { selectRangeTab(btn); });
    });
    bindTablistKeyboard(rangeTabs, selectRangeTab);

    // 绑定图例显示开关
    ws.querySelectorAll('[data-an-series]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var key = btn.getAttribute('data-an-series');
        var cur = state.visibleSeries;
        var activeCount = (cur.human ? 1 : 0) + (cur.search ? 1 : 0) + (cur.ai ? 1 : 0);
        if (cur[key] && activeCount <= 1) return;
        cur[key] = !cur[key];
        btn.classList.toggle('is-on', cur[key]);
        btn.setAttribute('aria-pressed', cur[key] ? 'true' : 'false');
        paintOverviewDerived();
      });
    });

    // 绑定爬虫构成 Tabs
    var breakdownTabs = document.getElementById('an-breakdown-tabs');
    function selectBreakdownTab(btn) {
      var key = btn.getAttribute('data-an-btab');
      if (!key) return;
      state.breakdownTab = key;
      breakdownTabs.querySelectorAll('[data-an-btab]').forEach(function (b) {
        b.setAttribute('aria-selected', b === btn ? 'true' : 'false');
      });
      if (state.overview) breakdownHost.innerHTML = renderBreakdownPanel(state.overview);
    }
    breakdownTabs.querySelectorAll('[data-an-btab]').forEach(function (btn) {
      btn.addEventListener('click', function () { selectBreakdownTab(btn); });
    });
    bindTablistKeyboard(breakdownTabs, selectBreakdownTab);

    // 绑定受访内容 Tabs
    var contentTabs = document.getElementById('an-content-tabs');
    function selectContentTab(btn) {
      var key = btn.getAttribute('data-an-ctab');
      if (!key) return;
      state.contentTab = key;
      contentTabs.querySelectorAll('[data-an-ctab]').forEach(function (b) {
        b.setAttribute('aria-selected', b === btn ? 'true' : 'false');
      });
      if (state.overview) contentHost.innerHTML = renderContentPanel(state.overview);
    }
    contentTabs.querySelectorAll('[data-an-ctab]').forEach(function (btn) {
      btn.addEventListener('click', function () { selectContentTab(btn); });
    });
    bindTablistKeyboard(contentTabs, selectContentTab);

    // 绑定顶部保留策略与刷新按钮
    var retBtn = document.getElementById('btn-an-retention');
    if (retBtn) {
      retBtn.addEventListener('click', function () {
        var curDays = (state.overview && state.overview.retention_days) || 30;
        openRetentionModal(curDays, function () {
          loadOverview(true);
          loadEvents();
        });
      });
    }
    if (refreshBtn) {
      refreshBtn.addEventListener('click', async function () {
        API.setButtonLoading(refreshBtn, true, '刷新中...');
        try {
          await Promise.all([loadOverview(false), loadEvents()]);
        } finally {
          API.setButtonLoading(refreshBtn, false);
        }
      });
    }

    // 绑定明细筛选器
    var typeSel = document.getElementById('an-f-type');
    var botSel = document.getElementById('an-f-bot');
    var statusSel = document.getElementById('an-f-status');
    var qInput = document.getElementById('an-f-q');

    if (typeSel) {
      typeSel.addEventListener('change', function () {
        state.eventFilter.type = typeSel.value;
        state.eventFilter.bot = '';
        if (botSel) botSel.value = '';
        state.eventFilter.page = 1;
        loadEvents();
      });
    }
    if (botSel) {
      botSel.addEventListener('change', function () {
        state.eventFilter.bot = botSel.value;
        state.eventFilter.page = 1;
        loadEvents();
      });
    }
    if (statusSel) {
      statusSel.addEventListener('change', function () {
        state.eventFilter.status = statusSel.value;
        state.eventFilter.page = 1;
        loadEvents();
      });
    }
    if (qInput) {
      qInput.addEventListener('input', function () {
        clearTimeout(searchTimer);
        searchTimer = setTimeout(function () {
          if (isStale()) return;
          state.eventFilter.q = qInput.value.trim();
          state.eventFilter.page = 1;
          loadEvents();
        }, 260);
      });
    }

    loadOverview(false);
    loadEvents();
  }

  window.ZBlogAnalytics = {
    renderAnalyticsView: renderAnalyticsView
  };
})();
