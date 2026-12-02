(() => {
  'use strict';
  const z = window.__z;
  if (!z || window.__zOwo) return;
  const { D, $, on, at, ce, cl, ex } = z;
  let dataPromise = null;

  const loadData = (url) => (dataPromise ||= fetch(url, { credentials: 'same-origin' })
    .then((r) => {
      if (!r.ok) throw new Error('load failed');
      return r.json();
    })
    .then((d) => {
      if (!Array.isArray(d)) throw new Error('invalid owo data');
      return d;
    })
    .catch((err) => {
      dataPromise = null;
      throw err;
    }));

  const insertAtCursor = (ta, code) => {
    const start = ta.selectionStart ?? ta.value.length;
    const end = ta.selectionEnd ?? start;
    ta.setRangeText(code, start, end, 'end');
    ta.dispatchEvent(new Event('input', { bubbles: true }));
    ta.focus();
  };

  let activePanel = null;
  let activeBtn = null;

  const close = () => {
    if (activePanel) activePanel.hidden = true;
    if (activeBtn) ex(activeBtn, false);
    activePanel = activeBtn = null;
  };

  on(D, 'click', (e) => {
    if (activePanel && !activePanel.contains(e.target) && !activeBtn?.contains(e.target)) close();
  });
  on(D, 'keydown', (e) => {
    if (e.key === 'Escape' && activePanel) close();
  });

  const renderPanel = (panel, groups, ta) => {
    panel.textContent = '';
    if (!Array.isArray(groups) || !groups.length) {
      panel.append(ce('div', 'cmt-owo-status', '暂无可用表情'));
      return;
    }
    const tabs = ce('div', 'cmt-owo-tabs');
    at(tabs, 'role', 'tablist');
    const grid = ce('div', 'cmt-owo-grid');
    let cur = 0;

    const showGroup = (idx) => {
      cur = idx;
      [...tabs.children].forEach((b, i) => cl(b, 'is-active', i === idx));
      grid.textContent = '';
      (groups[idx]?.items || []).forEach((it) => {
        const itemBtn = ce('button', 'cmt-owo-item', '', { type: 'button', title: it.label });
        at(itemBtn, 'aria-label', it.label);
        itemBtn.append(ce('img', '', '', { src: it.icon, alt: it.label, width: 24, height: 24, loading: 'lazy', decoding: 'async' }));
        on(itemBtn, 'click', () => {
          insertAtCursor(ta, it.code);
          close();
        });
        grid.append(itemBtn);
      });
    };

    groups.forEach((g, idx) => {
      const tb = ce('button', 'cmt-owo-tab', g.name || g.key, { type: 'button' });
      at(tb, 'role', 'tab');
      on(tb, 'click', () => showGroup(idx));
      tabs.append(tb);
    });
    panel.append(tabs, grid);
    showGroup(cur);
  };

  window.__zOwo = {
    async toggle(btn, ta, jsonUrl) {
      const wrap = btn?.parentElement;
      if (!wrap || !ta) return;
      let panel = $('.cmt-owo-panel', wrap);
      if (panel && !panel.hidden) {
        close();
        return;
      }
      if (!panel) {
        panel = ce('div', 'cmt-owo-panel');
        wrap.append(panel);
      }
      if (activePanel && activePanel !== panel) close();
      panel.hidden = false;
      ex(btn, true);
      activePanel = panel;
      activeBtn = btn;
      if (panel.dataset.loaded) return;
      panel.textContent = '';
      panel.append(ce('div', 'cmt-owo-status', '正在加载表情...'));
      try {
        const groups = await loadData(jsonUrl);
        renderPanel(panel, groups, ta);
        panel.dataset.loaded = '1';
      } catch {
        panel.textContent = '';
        panel.append(ce('div', 'cmt-owo-status', '表情加载失败，请重试'));
      }
    },
  };
})();
