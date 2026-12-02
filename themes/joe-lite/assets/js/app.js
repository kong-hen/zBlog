(() => {
  'use strict';
  const D = document, W = window, R = D.documentElement, B = D.body, bd = B.dataset, L = location, N = navigator, raf = requestAnimationFrame,
    $ = (s, p) => (p || D).querySelector(s), $$ = (s, p) => [...(p || D).querySelectorAll(s)],
    on = (e, t, f, o) => e?.addEventListener(t, f, o),
    at = (e, k, v) => (v == null ? e.getAttribute(k) : e.setAttribute(k, v)),
    tx = (e, v) => e && (e.textContent = v),
    ce = (t, c, x, p, e = D.createElement(t)) => (c && (e.className = c), x && tx(e, x), p && Object.assign(e, p), e),
    idle = (f) => (W.requestIdleCallback ? requestIdleCallback(f, { timeout: 2e3 }) : setTimeout(f, 800)),
    io = (els, fn, opt, o) => W.IntersectionObserver && (o = new IntersectionObserver(fn, opt), els.forEach((e) => o.observe(e)), o),
    scr = (fn, k) => (on(W, 'scroll', () => !k && (k = 1, raf(() => (fn(), k = 0))), { passive: 1 }), fn()),
    req = (u, m, b) => fetch(u, { method: m, headers: m ? { 'Content-Type': 'application/json', 'X-Requested-With': 'zblog-web' } : {}, body: b && JSON.stringify(b) }).then(async (r) => ({ ok: r.ok, s: r.status, d: await r.json().catch(() => ({})) }), () => ({ ok: 0, d: {} })),
    js = (src, ol, oe, s = ce('script', 0, 0, { src, async: 1 })) => (on(s, 'load', ol), on(s, 'error', oe), s),
    uh = () => /(^|;\s*)zblog_user_hint=1(;|$)/.test(D.cookie),
    days = (s) => Math.floor((Date.now() - Date.parse(s || '')) / 864e5),
    dt = 'data-theme',
    dk = () => at(R, dt) === 'dark',
    cl = (e, c, v) => e?.classList.toggle(c, v),
    ex = (e, v) => e && at(e, 'aria-expanded', !!v),
    has = (e, c) => e?.classList.contains(c),
    rm = matchMedia('(prefers-reduced-motion:reduce)'),
    st = (d, p = D, a = 'data-post-stat') => d && ['views', 'likes'].forEach((k) => d[k] === +d[k] && $$(`[${a}="${k}"]`, p).forEach((e) => tx(e, d[k]))),
    cnt = (ids) => req('/api/v1/posts/counts?ids=' + encodeURIComponent(ids));

  // 静态搜索索引核心（同时暴露给 /search/ 按需脚本复用）
  let ip;
  const idx = () => (ip ||= req('/search-index.json').then((r) => r.ok && r.d?.map ? r.d : (ip = 0, []))),
    join = (...xs) => xs.filter(Boolean).join(' · '),
    find = (l, q, t = q.trim().toLowerCase().split(/\s+/)) => (t[0] ? l.reduce((a, x, f, s) => (
      f = [x.t, x.g, x.c, x.s].map((v) => ('' + (v || '')).toLowerCase()),
      s = t.reduce((p, k, v) => p && (v = [8, 5, 4, 2].reduce((n, w, i) => n + (f[i].includes(k) ? w + (!i && f[0].startsWith(k) ? 4 : 0) : 0), 0)) ? p + v : 0, 1),
      s && a.push([s, x]), a
    ), []).sort((a, b) => b[0] - a[0] || (b[1].d || '').localeCompare(a[1].d || '')).map((x) => x[1]) : []),
    ns = (t) => D.createElementNS('http://www.w3.org/2000/svg', t),
    ic = (id, s = ns('svg')) => (at(s, 'class', 'icon'), at(s, 'aria-hidden', 'true'), at(s.appendChild(ns('use')), 'href', `${bd.sprite || ''}#${id}`), s),
    cp = (x, t) => (N.clipboard?.writeText(x) || Promise.reject()).catch(() => (B.append(t = ce('textarea', 0, 0, { value: x })), t.select(), D.execCommand('copy'), t.remove()));
  let te, tt;
  const toast = (m) => (tx(te ||= B.appendChild(ce('div', 'z-toast', 0, { role: 'status' })), m), cl(te, 'is-show', 1), clearTimeout(tt), tt = setTimeout(cl, 2200, te, 'is-show', 0));
  const Z = W.__z = { D, W, $, $$, on, at, tx, ce, idle, io, scr, req, js, uh, days, dk, cl, ex, rm, st, cnt, idx, find, join, ic, cp, toast, raf, vt: (_, f) => f() };

  // 用户认证与闲时动效按需加载薄代理
  let ap;
  const la = (u = bd.authSrc) => u && (ap ||= new Promise((ok) => D.head.append(js(u, () => ok(W.__zAuth), () => (ap = 0, ok())))));
  const A = W.__zAuth = { state: null };
  'open,require,ready,logout'.split(',').forEach((k) => (A[k] = async (...a) => (await la())?.[k](...a)));
  const pv = () => req('/api/v1/visit', 'POST', { p: L.pathname, r: D.referrer }),
    vc = 'visibilitychange',
    ov = () => !D.hidden && (D.removeEventListener(vc, ov), pv());
  idle(() => (uh() && la(), !rm.matches && bd.fxSrc && D.head.append(js(bd.fxSrc)), !N.webdriver && !bd.nv && (D.hidden ? on(D, vc, ov) : pv())));

  // 页面加载过渡动画（首帧零阻塞淡出 + 站内同源跳转转场 + BFCache 瞬间复位）
  const ld = $('#zblog-loader');
  let lt;
  const hL = () => (clearTimeout(lt), cl(ld, 'is-done', 1));
  ld && (raf(hL), on(W, 'pageshow', hL));

  // 昼夜切换（同步顶栏圆形按钮与右下角悬浮按钮）
  const da = (v) => `[data-action="${v}"]`, tbs = $$(da('theme')), sT = () => tbs.forEach((b) => at(b, 'aria-label', b.title = `切换${dk() ? '浅' : '深'}色模式`));
  sT();

  // 单层顶栏吸顶态、底部阅读进度条与返回顶部
  const hd = $('.site-header'), pr = $('.header-progress'), tb = $(da('top'));
  let ly = W.scrollY;
  scr(() => {
    const y = W.scrollY, mx = R.scrollHeight - W.innerHeight;
    hd && (y <= 80 || y !== ly) && cl(hd, 'is-scrolled', y > 80 && y > ly);
    pr && (pr.style.transform = `scaleX(${mx > 0 ? Math.min(1, Math.max(0, y / mx)) : 0})`);
    cl(tb, 'is-visible', y > 320); ly = y;
  });

  // 建站运行天数（可选）
  const up = $('[data-founded-at]'), ud = up && days(up.dataset.foundedAt);
  up && ud >= 0 && tx($('[data-uptime-days]', up), ud);

  // 桌面端顶部导航溢出自动折叠（严守 SSR NavMaxVisible 上限 + 窄屏 Priority+ 二次保护）
  const nav = $('.header-nav'), no = '#nav-overflow-', mr = $(no + 'more'), mm = $(no + 'menu'), ob = mr && $('button', mr), IA = 'is-active', IO = 'is-open';
  const cm = () => (cl(mr, IO, 0), ex(ob, 0));
  if (nav && mr && mm) {
    const it = $$(':scope>[data-nav-item]', nav), sf = $$(':scope>[data-nav-static]', mm), N = it.length, hs = sf.length > 0, p = 'header-dropdown__', cn = (e) => e.cloneNode(1);
    let c0 = N, rf;
    const ft = () => {
      const av = nav.clientWidth; if (!av) return;
      it.forEach((e) => (e.hidden = 0)); mr.hidden = 0;
      const mw = (mr.offsetWidth || 72) + 4;
      let u = 0, c = N;
      it.forEach((e, i) => {
        u += (i ? 4 : 0) + e.offsetWidth;
        if (c == N && u > av - (hs || i < N - 1 ? mw : 0)) c = i;
      });
      if (!hs && u <= av) c = N;
      it.forEach((e, i) => (e.hidden = i >= c));
      if (mr.hidden = !hs && c >= N, c == c0) return;
      c0 = c; tx(mm, '');
      const dp = (s, zc, tr, k = cn(s), h = s.tagName == 'A' ? k : ce('div')) => (tr && k.lastElementChild?.remove(), h != k ? h.append(...k.childNodes) : (h.hidden = 0), h.className = zc, cl(h, IA, has(s, IA)), h);
      it.slice(c).forEach((el) => {
        if (el.tagName == 'A') return mm.append(dp(el, p + 'ov'));
        const g = ce('div', p + 'grp'), tr = $('.' + p + 'trigger', el), sb = ce('div', p + 'sub');
        tr && g.append(dp(tr, p + 'hd', 1));
        sb.append(...$$('.' + p + 'menu a', el).map(cn));
        g.append(sb); mm.append(g);
      });
      mm.append(...sf); cl(ob, IA, !!$('.' + IA, mm));
    };
    const sc = () => (rf ||= raf(() => (rf = 0, ft())));
    on(ob, 'click', () => ex(ob, cl(mr, IO)));
    ft(); W.ResizeObserver && new ResizeObserver(sc).observe(nav); on(W, 'resize', sc);
  }

  // 移动抽屉与搜索弹层
  const mp = '.mobile-', mk = $(mp + 'mask'), dw = $(mp + 'drawer'), ms = $(mp + 'search'), mb = $(da('menu')), pop = $('.search-popover');
  const cls = (o) => (cl(dw, IO, 0), ms && (ms.hidden = 1), mk && (mk.hidden = !o), ex(mb, 0), B.style.overflow = o ? 'hidden' : '');
  on(D, 'click', (e) => {
    const t = e.target, q = (s) => t.closest(s), au = q('[data-auth-trigger]'), ac = q('[data-action]')?.dataset.action, cb = q('[data-copy-value]')?.dataset;
    if (au) return e.preventDefault(), cls(), A.open(au.dataset.authTrigger || 'login');
    if (ac == 'theme') Z.vt(e, () => {
      const nx = dk() ? 'light' : 'dark';
      nx == 'dark' ? at(R, dt, nx) : R.removeAttribute(dt);
      try { localStorage.setItem('zblog-theme', nx); } catch {}
      sT(); W.dispatchEvent(new CustomEvent('zblog:themechange', { detail: { theme: nx } }));
    });
    else if (ac == 'top') W.scrollTo({ top: 0, behavior: rm.matches ? 'auto' : 'smooth' });
    else if (ac == 'menu') { const o = !has(dw, IO) && dw && mk; cls(o); o && (cl(dw, IO, 1), ex(mb, 1)); }
    else if (ac == 'mobile-search') { const o = ms?.hidden && mk; cls(o); o && (ms.hidden = 0, $('input', ms)?.focus(), idx()); }
    else (t == mk || ac == 'close-overlay') && cls();
    cb?.copyValue && cp(cb.copyValue).then(() => toast(`已复制${cb.copyLabel ? ` ${cb.copyLabel}` : ''}：${cb.copyValue}`));
    has(mr, IO) && !q(no + 'more') && cm();
    pop && !q('.header-search') && (pop.hidden = 1);
    const a = ld && !('onpagereveal' in W) && !rm.matches && !e.defaultPrevented && !e.button && !(e.metaKey | e.ctrlKey | e.shiftKey | e.altKey) && q('a[href]'), h = a && at(a, 'href');
    h && h[0] != '#' && (!a.target || a.target == '_self') && !a.download && a.origin == L.origin && a.pathname + a.search != L.pathname + L.search && (cl(ld, 'is-done', 0), clearTimeout(lt), lt = setTimeout(hL, 3e3));
  });
  on(D, 'keydown', (e) => e.key == 'Escape' && (cls(), cm(), pop && (pop.hidden = 1)));

  // 顶栏与移动弹层即时搜索建议
  const lv = (i, b, tm, sq = 0, c = 'search-result-item') => {
    const go = async (q = i.value.trim(), n = ++sq) => {
      const r = q && find(await idx(), q);
      n === sq && (tx(b, ''), (b.hidden = !r) || (r.length ? r.slice(0, 8).forEach((x) => b.appendChild(ce('a', c, 0, { href: x.u || '#' })).append(ce('span', c + '__title', x.t), ce('span', c + '__meta', join(x.d, x.c, x.s)))) : b.append(ce('div', 'search-popover__status', '未找到相关文章'))));
    };
    i && b && (on(i, 'focus', () => (idx(), go())), on(i, 'input', () => (clearTimeout(tm), tm = setTimeout(go, 150))));
  };
  lv($('.header-search__input'), pop);
  ms && lv($('input', ms), $('.mobile-search__results', ms));

  // 列表/推荐卡批量计数同步
  const cs = $$(':is(.post-card,.recommend-card)[data-post-id]'), is = [...new Set(cs.map((e) => e.dataset.postId).filter(Boolean))];
  is.length && idle(() => cnt(is).then((r) => r.ok && r.d.counts && cs.forEach((e) => st(r.d.counts[e.dataset.postId], e, 'data-stat'))));
})();
