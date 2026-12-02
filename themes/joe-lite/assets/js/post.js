((z) => {
  'use strict';
  if (!z) return;
  const { D, W, $, $$, on, at, tx, ce, dk, cl, req, js, toast, st } = z;

  // 过期提醒与 TOC 吸顶高亮
  const od = $('.post-overdue'), os = od?.dataset, th = +os?.thresholdDays, odd = od && z.days(os.updatedAt),
    tl = $$('.toc-link'), hd = $$('.prose :is(h2,h3,h4)[id]'), as = $('.site-aside'), sl = $('.aside-toc-slot'), wr = $('.aside-toc-wrap'), ft = $('.site-footer'), rc = (e) => e.getBoundingClientRect();
  th > 0 && odd >= th && (tx($('[data-overdue-days]', od), odd), od.hidden = 0);
  let pin;
  const sP = () => {
    if (!as || !sl || !wr) return;
    const l = as.lastElementChild, ws = wr.style, ss = sl.style, h = wr.offsetHeight, onP = W.innerWidth > 992 && l && l != sl && rc(l).bottom < 72, m = (ft ? rc(ft).top : 1e9) - h - 16;
    onP ? (!pin && (ss.minHeight = h + 'px'), ws.left = rc(as).left + 'px', ws.top = m < 76 ? m + 'px' : '') : pin && (ss.minHeight = ws.left = ws.top = '');
    cl(wr, 'is-fixed', pin = onP);
  };
  tl.length && hd.length && ((mp = tl.map((a) => [a.closest('.toc-item'), decodeURIComponent(a.hash)])) => (
    z.scr((c) => (c = hd.reduce((a, h) => (rc(h).top <= 96 ? h : a), hd[0]), mp.forEach(([it, h]) => cl(it, 'is-active', h == '#' + c.id)), sP())),
    on(W, 'resize', sP)
  ))();
  const tb = $('[data-action="toc"]'), tp = $('.mobile-toc-panel'), sT = (o) => (tp.hidden = !o, z.ex(tb, o));
  tb && tp && (on(tb, 'click', () => sT(tp.hidden)), on(tp, 'click', (e) => e.target.closest('a,[data-action="close-toc"]') && sT(0)));

  // 复制代码与链接
  const bC = (b, g, f, t) => on(b, 'click', () => z.cp(g()).then(() => (f(1), clearTimeout(t), t = setTimeout(f, 1800, 0)))),
    sC = (b, ok) => (cl(b, 'is-copied', ok), b.replaceChildren(z.ic(ok ? 'icon-check' : 'icon-copy'), ok ? ' 已复制' : ' 复制')),
    sh = $('[data-copy-url]');
  $$('.prose pre').forEach((p, b) => {
    (b = $('.code-copy', p.closest('.code-block') || p)) || (sC(b = ce('button', 'code-copy code-copy--floating', 0, { type: 'button' })), at(b, 'aria-label', '复制代码'), p.append(b));
    bC(b, () => ($('code', p) || p).textContent, sC.bind(0, b));
  });
  sh && bC(sh, () => sh.dataset.copyUrl || location.href, (ok) => (cl(sh, 'is-done', ok), tx($('[data-copy-label]', sh), ok ? '已复制' : '复制链接')));

  // 原生 <dialog> 灯箱
  const dlg = $('#zblog-lightbox'), im = dlg?.showModal && $('img', dlg);
  if (im) {
    let d;
    on($('.prose'), 'click', ({ target: g }) => g.tagName == 'IMG' && !g.matches('.owo-emoji') && (im.src = g.currentSrc || g.src, tx(im.nextElementSibling, im.alt = g.alt), dlg.showModal()));
    on(dlg, 'pointerdown', (e) => (d = e.target == dlg));
    on(dlg, 'click', ({ target: g }) => ((g == dlg ? d : g.closest('.lightbox__close')) && dlg.close(), d = 0));
  }

  // 阅读量与登录态点赞同步
  const ad = $('.post-detail')?.dataset, id = !ad?.draftPreview && +ad?.postId;
  if (id) {
    const U = '/api/v1/posts/' + id + '/', lb = $('[data-action="like"]');
    z.idle(() => req(U + 'view', 'POST').then((r) => r.ok && st(r.d)));
    if (lb) {
      let ok = 0, lp;
      const dr = () => (cl(lb, 'is-liked', ok), at(lb, 'aria-pressed', !!ok), tx($('[data-like-label]', lb), ok ? '已赞' : '点赞')),
        ld = () => (lp ||= z.cnt(id).then((r) => (lp = 0, r.ok && (st(r.d.counts?.[id]), dr(ok = r.d.liked_ids?.includes(id)))))),
        go = async (f, au = W.__zAuth, r) => (f || !(au.state?.authenticated ?? z.uh()) ? (toast('请先登录后再点赞'), await au.require('login', f) && !(await ld(), ok)) : 1) && ((r = await req(U + 'like', 'POST')).s == 401 && !f ? go(1) : r.ok ? (st(r.d), dr(ok = r.d.liked)) : toast(r.d.error || '操作失败'));
      ld();
      on(W, 'zblog:authchange', (e) => (e.detail?.authenticated ? ld() : dr(ok = 0)));
      on(lb, 'click', () => (lb.disabled = 1, go().finally(() => (lb.disabled = 0))));
    }
  }

  // 内置/外挂评论视口按需懒加载
  const cs = $('#comments');
  if (cs) {
    const ds = cs.dataset, pv = ds.provider, onTh = (fn) => on(W, 'zblog:themechange', () => fn(dk())), th = (d = dk()) => d ? 'dark' : 'light', dv = (id) => ce('div', 0, 0, { id }), co = 'anonymous';
    let c = {}, dn = 0;
    try { c = JSON.parse(ds.config) || {}; } catch {}
    const mt = () => {
      if (dn++) return;
      if (pv == 'builtin') return ds.commentsSrc && D.head.append(js(ds.commentsSrc));
      const bx = $('[data-comments-mount]', cs); if (!bx) return;
      tx(bx, '');
      if (pv == 'giscus' && c.repo && c.repo_id && c.category_id) {
        const g = 'https://giscus.app', s = js(g + '/client.js'); s.crossOrigin = co;
        Object.assign(s.dataset, { repo: c.repo, repoId: c.repo_id, category: c.category || 'Announcements', categoryId: c.category_id, mapping: c.mapping || 'pathname', reactionsEnabled: '1', inputPosition: 'top', theme: th(), lang: c.lang || 'zh-CN' });
        bx.append(s);
        onTh((d) => $('iframe.giscus-frame', bx)?.contentWindow?.postMessage({ giscus: { setConfig: { theme: th(d) } } }, g));
      } else if (pv == 'twikoo' && c.env_id) {
        const u = c.js_url, s = js(u || 'https://unpkg.com/twikoo@1.6.39/dist/twikoo.all.min.js', () => W.twikoo?.init({ envId: c.env_id, el: '#tcomment', region: c.region, lang: c.lang })), k = c.integrity || !u && ds.sri;
        s.crossOrigin = co; k && (s.integrity = k);
        bx.append(dv('tcomment'), s);
      } else if (pv == 'artalk' && c.server && c.site) {
        const srv = c.server.replace(/\/+$/, '');
        D.head.append(ce('link', 0, 0, { rel: 'stylesheet', href: srv + '/dist/Artalk.css' }));
        bx.append(dv('artalk-comments'), js(srv + '/dist/Artalk.js', (ins) => (ins = W.Artalk?.init({ el: '#artalk-comments', server: srv, site: c.site, locale: c.locale, darkMode: dk() }), onTh((d) => ins?.setDarkMode?.(d)))));
      }
    };
    (/^#comment/.test(location.hash) || !z.io([cs], (es, o) => es[0]?.isIntersecting && (o.disconnect(), mt()), { rootMargin: '300px' })) && mt();
  }
})(window.__z);
