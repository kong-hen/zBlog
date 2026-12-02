(() => {
  'use strict';
  const z = window.__z;
  if (!z) return;
  const { D, W, $, $$, on, at, tx, ce, cl, io, rm, raf } = z;
  if (rm.matches) return;
  const rc = (e) => e?.getBoundingClientRect(), sp = (e, k, v) => e.style.setProperty(k, v), E = 'cubic-bezier(.22,1,.36,1)', CS = '.post-card,.recommend-card,.link-card,.author-card,.post-nav__card';

  // 1. 闲时注入非关键交互特效样式（Hero 极光、头图悬停、封面扫光、卡片光标聚光灯）
  if (!$('#zblog-fx-css')) D.head.append(ce('style', 0,
    `@media (prefers-reduced-motion:no-preference){@keyframes z-in{from{opacity:0}to{opacity:.28}}@keyframes z-aura{from{scale:1}to{scale:1.08}}@keyframes z-shine{from{translate:-140%}to{translate:260%}}.site-hero::before{content:"";position:absolute;inset:-18% -8%;z-index:1;pointer-events:none;background:radial-gradient(58% 76% at 28% 36%,var(--color-brand),rgba(5,209,211,.35) 52%,transparent 74%);transform:translate3d(var(--hx,0px),var(--hy,0px),0);transition:transform .25s;animation:z-in .9s var(--ease-out) forwards,z-aura 16s ease-in-out infinite alternate}.site-hero__bg{transition:transform .9s var(--ease-out)}.site-hero:hover .site-hero__bg{transform:scale(1.03)}.post-card__banner,.z-rh{position:relative}.z-rh{overflow:hidden}.z-r{position:absolute;border-radius:50%;background:currentColor;pointer-events:none}:is(.recommend-card__media,.post-card__banner,.hot-banner)::after{content:"";position:absolute;inset:0;width:42%;z-index:2;pointer-events:none;background:linear-gradient(90deg,transparent,rgba(255,255,255,.24),transparent);transform:skewX(-22deg);translate:-140%}:is(.recommend-card:hover .recommend-card__media,.post-card:hover .post-card__banner,.hot-banner:hover)::after{animation:z-shine .7s var(--ease-out)}@media (hover:hover) and (pointer:fine){:is(${CS}){position:relative;overflow:hidden;&::after{content:"";position:absolute;inset:0;border-radius:inherit;pointer-events:none;opacity:0;transition:opacity .25s;background:radial-gradient(240px circle at var(--mx,0px) var(--my,0px),var(--color-brand),transparent 68%)}&:hover::after{opacity:.12}}}}`,
    { id: 'zblog-fx-css' }));

  // 2. 主题切换圆形扩散 View Transition + WAAPI 按钮旋转反馈
  z.vt = (e, fn) => {
    const b = e?.target?.closest?.('[data-action="theme"]'), u = D.documentElement, g = rc(b), w = innerWidth, h = innerHeight, x = g ? g.left + g.width / 2 : w / 2, y = g ? g.top + g.height / 2 : 0;
    b && $$('.icon', b).forEach((i) => i.animate?.({ rotate: ['-135deg', '0deg'], scale: [.65, 1] }, { duration: 440, easing: 'cubic-bezier(.34,1.56,.64,1)' }));
    if (!D.startViewTransition || rm.matches) return fn();
    cl(u, 'is-theme-vt', 1);
    try {
      const t = D.startViewTransition(fn);
      t.ready.then(() => u.animate({ clipPath: [`circle(0px at ${x}px ${y}px)`, `circle(${Math.hypot(Math.max(x, w - x), Math.max(y, h - y))}px at ${x}px ${y}px)`] }, { duration: 460, easing: E, pseudoElement: '::view-transition-new(root)' })).catch(() => {});
      t.finished.finally(() => cl(u, 'is-theme-vt', 0));
    } catch (_) { cl(u, 'is-theme-vt', 0); fn(); }
  };

  // 3. 桌面端卡片光标聚光灯 + Hero 光斑微视差
  if (matchMedia('(hover:hover) and (pointer:fine)').matches) {
    let cE, cx, cy, qf, hr = $('.site-hero');
    on(D, 'pointermove', (e) => {
      cE = e.target.closest?.(CS);
      if (!cE && !hr?.contains(e.target)) return;
      cx = e.clientX; cy = e.clientY;
      qf ||= raf(() => {
        qf = 0;
        const b = cE && rc(cE), hb = hr && rc(hr);
        b && (sp(cE, '--mx', `${cx - b.left | 0}px`), sp(cE, '--my', `${cy - b.top | 0}px`));
        hb && cy >= hb.top && cy <= hb.bottom && (sp(hr, '--hx', `${((cx - hb.left) / hb.width - .5) * 32 | 0}px`), sp(hr, '--hy', `${((cy - hb.top) / hb.height - .5) * 24 | 0}px`));
      });
    }, { passive: 1 });
    hr && on(hr, 'pointerleave', () => (sp(hr, '--hx', '0px'), sp(hr, '--hy', '0px')));
  }

  // 4. 按钮轻触微涟漪（WAAPI 驱动，零定时器残留）
  on(D, 'pointerdown', (e) => {
    const b = !e.button && e.target.closest?.('.btn-primary,.btn-secondary,.float-btn');
    if (!b || b.disabled) return;
    cl(b, 'z-rh', 1);
    const g = rc(b), sz = Math.max(g.width, g.height) || 40, s = ce('span', 'z-r');
    s.style.cssText = `width:${sz}px;height:${sz}px;left:${e.clientX - g.left - sz / 2}px;top:${e.clientY - g.top - sz / 2}px`;
    b.append(s);
    const an = s.animate?.({ opacity: [.24, 0], scale: [0, 2.6] }, { duration: 460, easing: E });
    an ? an.finished.then(() => s.remove(), () => s.remove()) : s.remove();
  }, { passive: 1 });

  // 5. 跨浏览器 Top-Layer <dialog> 退场动画回退（仅当缺少原生 allow-discrete 退场时激活）
  let canEx = !1;
  if (W.CSS?.supports?.('(overlay:auto) and (transition-behavior:allow-discrete)') && D.body) {
    const p = ce('div'); p.style.cssText = 'transition:display 1s allow-discrete!important;display:block';
    D.body.append(p); getComputedStyle(p).display; p.style.display = 'none';
    canEx = getComputedStyle(p).display === 'block'; p.remove();
  }
  if (!canEx) {
    const clsTop = async (el) => {
      if (!el?.open || at(el, 'data-closing') !== null) return;
      at(el, 'data-closing', '');
      await Promise.race([Promise.allSettled((el.getAnimations?.({ subtree: 1 }) || []).map((a) => a.finished)), new Promise((r) => setTimeout(r, 600))]);
      if (at(el, 'data-closing') === null) return;
      el.removeAttribute('data-closing'); el.open && el.close();
    };
    on(D, 'cancel', (e) => e.target?.matches?.('dialog[open]') && (e.preventDefault(), clsTop(e.target)), 1);
    let bd;
    const isBd = (g, e, r) => g?.matches?.('.lightbox,.z-auth-dlg') && e.target === g && (g.matches('.lightbox') || !(r = rc(g)) || e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom);
    on(D, 'pointerdown', (e) => (bd = isBd(e.target, e) && e.target), 1);
    on(D, 'click', (e) => {
      const g = e.target.closest?.('dialog[open]'), ok = g && ((bd === g && isBd(g, e)) || e.target.closest?.('.lightbox__close,.z-auth-close'));
      bd = 0;
      ok && (e.preventDefault(), e.stopImmediatePropagation(), clsTop(g));
    }, 1);
  }

  // 6. 博主统计与运行天数 Count-Up
  const ns = $$('.author-card__num,[data-uptime-days]');
  ns.length && io(ns, (es, o) => es.forEach((e) => {
    if (!e.isIntersecting) return;
    const el = e.target, raw = el.textContent.trim(), n = +raw; o.unobserve(el);
    if (!(n > 1) || `${n}` !== raw) return;
    let t0;
    const f = (t) => {
      const p = Math.min(1, (t - (t0 ||= t)) / 520);
      tx(el, p < 1 ? Math.round(n * (1 - (1 - p) ** 3)) : raw);
      p < 1 && raf(f);
    };
    raf(f);
  }), { threshold: .3 });
})();
