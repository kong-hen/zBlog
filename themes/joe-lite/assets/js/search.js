(() => {
  'use strict';
  const init = () => {
    const z = window.__z;
    if (!z) return;
    const { $, on, ce, idx, find, join } = z;
    const pf = $('[data-search-page-form]'), pl = $('[data-search-page-results]'), ps = $('[data-search-page-status]');
    if (!pf || !pl) return;
    const inp = $('input[name="q"]', pf);
    let sq = 0;
    const show = async (q) => {
      const n = ++sq;
      pl.textContent = '';
      if (!q.trim()) { if (ps) ps.textContent = '输入关键词检索全站文章。'; return; }
      const rs = find(await idx(), q);
      if (n !== sq) return;
      pl.textContent = '';
      if (ps) ps.textContent = `找到 ${rs.length} 篇相关文章`;
      rs.forEach((it) => {
        const card = ce('article', 'search-hit'), h2 = ce('h2', 'search-hit__title'), a = ce('a', '', it.t || '');
        a.href = it.u || '#'; h2.append(a);
        card.append(h2, ce('p', 'search-hit__summary', it.s || ''), ce('div', 'search-hit__meta', join(it.d, it.c, ...(it.g || []).map((g) => '#' + g))));
        pl.append(card);
      });
    };
    const q0 = new URLSearchParams(location.search).get('q') || '';
    if (inp) inp.value = q0;
    show(q0);
    on(pf, 'submit', (e) => {
      e.preventDefault();
      const q = inp ? inp.value : '', u = new URL(location.href);
      q.trim() ? u.searchParams.set('q', q.trim()) : u.searchParams.delete('q');
      history.replaceState(null, '', u);
      show(q);
    });
  };
  document.readyState === 'loading' ? document.addEventListener('DOMContentLoaded', init) : init();
})();
