(() => {
  'use strict';
  const z = window.__z;
  if (!z) return;
  const { D, W, $, $$, on, at, tx, ce, cl, ic, toast, req } = z;

  const guest = $('[data-account-guest]'), app = $('[data-account-app]');
  if (!guest || !app) return;

  const isSettings = app.dataset.accountMode === 'settings';
  if (!isSettings && W.location.hash === '#settings') {
    W.location.replace('/account/settings/');
    return;
  }

  const TABS = ['messages', 'comments', 'likes'];
  const tabs = $$('.acc-tab[role="tab"]', app);
  const panels = new Map(TABS.map((k) => [k, $(`#acc-panel-${k}`, app)]));
  const lists = new Map(['messages', 'comments', 'likes'].map((k) => [k, $(`[data-acc-list="${k}"]`, app)]));
  const pagers = new Map(['messages', 'comments', 'likes'].map((k) => [k, $(`[data-acc-pager="${k}"]`, app)]));
  const readAllBtn = $('[data-acc-read-all]', app);
  const dlg = $('#acc-confirm-dlg');

  const S = {
    user: null,
    tab: 'messages',
    msgUnreadOnly: false,
    msgPage: 1,
    cmtStatus: 'all',
    cmtPage: 1,
    likePage: 1,
  };

  const sUrl = (r) => (/^(?:https?:\/\/|\/(?!\/))[^\s"'<>]+$/i.test((r || '').trim()) ? r.trim() : '');
  const ch1 = (s) => ((s || '').trim() ? [...s.trim()][0].toUpperCase() : 'U');
  const dName = (u) => (u && (u.nickname || u.username)) || '用户';
  const fmtTime = (iso) => {
    const ts = Date.parse(iso || '');
    if (!Number.isFinite(ts)) return '';
    const d = Math.max(0, Math.floor((Date.now() - ts) / 1000));
    if (d < 60) return '刚刚';
    if (d < 3600) return `${Math.floor(d / 60)} 分钟前`;
    if (d < 86400) return `${Math.floor(d / 3600)} 小时前`;
    if (d < 2592e3) return `${Math.floor(d / 86400)} 天前`;
    return new Date(ts).toISOString().slice(0, 10);
  };
  const exactTime = (iso) => (iso ? new Date(iso).toLocaleString('zh-CN') : '');

  const mkAv = (name, url) => {
    const fb = ce('span', 'acc-av', ch1(name));
    at(fb, 'aria-hidden', 'true');
    const src = sUrl(url);
    if (!src) return fb;
    const im = ce('img', 'acc-av', 0, { src, alt: '', loading: 'lazy', decoding: 'async' });
    at(im, 'aria-hidden', 'true');
    on(im, 'error', () => im.replaceWith(fb));
    return im;
  };

  const askConfirm = (title, desc, btnLabel) => new Promise((resolve) => {
    if (!dlg?.showModal) return resolve(W.confirm(desc));
    if (dlg.open) dlg.close();
    tx($('#acc-confirm-title', dlg), title);
    tx($('#acc-confirm-desc', dlg), desc);
    const okBtn = $('.acc-confirm__danger', dlg);
    if (okBtn) tx(okBtn, btnLabel || '确认删除');
    const onDone = () => {
      const confirmed = dlg.returnValue === 'confirm';
      dlg.returnValue = '';
      dlg.removeEventListener('close', onDone);
      resolve(confirmed);
    };
    on(dlg, 'close', onDone);
    try {
      dlg.showModal();
    } catch (_) {
      dlg.removeEventListener('close', onDone);
      resolve(W.confirm(desc));
    }
  });

  const emitUnread = (unread) => {
    const n = Math.max(0, Number(unread) || 0);
    tx($('[data-acc-stat="unread"]', app), String(n));
    const badge = $('[data-tab-badge="messages"]', app);
    if (badge) {
      badge.hidden = n <= 0;
      tx(badge, n > 99 ? '99+' : String(n));
    }
    if (readAllBtn) readAllBtn.disabled = n <= 0;
    W.dispatchEvent(new CustomEvent('zblog:unreadchange', { detail: { unread: n } }));
  };

  const renderSummary = (sum) => {
    if (!sum) return;
    emitUnread(sum.unread_notifications);
    tx($('[data-acc-stat="comments"]', app), String(sum.total_comments || 0));
    tx($('[data-acc-stat="likes"]', app), String(sum.total_likes || 0));
    const cc = $('[data-tab-cnt="comments"]', app);
    if (cc) { cc.hidden = !(sum.total_comments > 0); tx(cc, String(sum.total_comments || 0)); }
    const lc = $('[data-tab-cnt="likes"]', app);
    if (lc) { lc.hidden = !(sum.total_likes > 0); tx(lc, String(sum.total_likes || 0)); }
  };

  const loadSummary = async () => {
    const r = await req('/api/v1/account/summary');
    if (r.ok && r.d) renderSummary(r.d);
  };

  const renderProfileHeader = (u) => {
    if (!u) return;
    const avBox = $('[data-acc-avatar]', app);
    if (avBox) avBox.replaceChildren(mkAv(dName(u), u.avatar));
    tx($('[data-acc-name]', app), dName(u));
    tx($('[data-acc-meta]', app), `@${u.username || ''} · ${u.email || ''}`);
    const bioEl = $('[data-acc-bio]', app);
    if (bioEl) {
      bioEl.hidden = !u.bio;
      tx(bioEl, u.bio || '');
    }
    fillSettingsForms(u);
  };

  const pForm = $('[data-acc-profile-form]', app), wForm = $('[data-acc-pwd-form]', app);
  const pMsg = $('[data-acc-profile-msg]', app), wMsg = $('[data-acc-pwd-msg]', app);
  const setFormMsg = (el, txt, kind) => el && (tx(el, txt || ''), el.className = 'cmt-status' + (kind ? ` cmt-status--${kind}` : ''));

  const fillSettingsForms = (u) => {
    if (!pForm || !u) return;
    pForm.nickname.value = u.nickname || '';
    pForm.avatar.value = u.avatar || '';
    pForm.website.value = u.website || '';
    pForm.bio.value = u.bio || '';
  };

  const renderPager = (key, page, totalPages, onGo) => {
    const box = pagers.get(key);
    if (!box) return;
    box.textContent = '';
    if (totalPages <= 1) return;
    const mk = (txt, disabled, next) => {
      const b = ce('button', 'cmt-page-btn', txt, { type: 'button', disabled });
      on(b, 'click', () => onGo(next));
      return b;
    };
    box.append(
      mk('上一页', page <= 1, page - 1),
      ce('span', 'cmt-page-info', `第 ${page} / ${totalPages} 页`),
      mk('下一页', page >= totalPages, page + 1),
    );
  };

  const showStatus = (key, text, isErr) => {
    const box = lists.get(key);
    if (!box) return;
    box.textContent = '';
    const el = ce('div', 'acc-status' + (isErr ? ' acc-status--err' : ''), text);
    if (isErr) {
      const retry = ce('button', 'btn-secondary acc-btn-sm', '重试', { type: 'button' });
      retry.style.marginLeft = '10px';
      on(retry, 'click', () => loadTab(key));
      el.append(retry);
    }
    box.append(el);
    const pg = pagers.get(key);
    if (pg) pg.textContent = '';
  };

  const showEmpty = (key, iconId, text) => {
    const box = lists.get(key);
    if (!box) return;
    box.textContent = '';
    const emp = ce('div', 'acc-empty');
    emp.append(ic(iconId), ce('span', 0, text));
    box.append(emp);
    const pg = pagers.get(key);
    if (pg) pg.textContent = '';
  };

  const msgTypeInfo = (typ) => {
    switch (typ) {
      case 'comment_reply': return ['回复提醒', 'acc-badge--brand'];
      case 'comment_approved': return ['审核通过', 'acc-badge--ok'];
      case 'comment_rejected': return ['审核未通过', 'acc-badge--bad'];
      default: return ['系统通知', 'acc-badge--warn'];
    }
  };

  const cmtStatusInfo = (st) => {
    switch (st) {
      case 'approved': return ['已通过', 'acc-badge--ok'];
      case 'pending': return ['待审核', 'acc-badge--warn'];
      case 'spam': return ['未通过', 'acc-badge--bad'];
      default: return [st || '未知', 'acc-badge--brand'];
    }
  };

  let msgSeq = 0, cmtSeq = 0, likeSeq = 0;

  const loadMessages = async () => {
    const seq = ++msgSeq;
    showStatus('messages', '正在加载站内消息...');
    const qs = `only_unread=${S.msgUnreadOnly ? 1 : 0}&page=${S.msgPage}&page_size=20`;
    const r = await req(`/api/v1/account/notifications?${qs}`);
    if (seq !== msgSeq) return;
    if (!r.ok) return showStatus('messages', r.d?.error || '加载消息失败', true);
    const d = r.d || {};
    if (d.page) S.msgPage = Math.max(1, Number(d.page) || 1);
    emitUnread(d.unread_count);
    const items = Array.isArray(d.items) ? d.items : [];
    const box = lists.get('messages');
    if (!items.length) return showEmpty('messages', 'icon-bell', S.msgUnreadOnly ? '暂无未读消息。' : '暂无任何站内消息。');
    box.textContent = '';
    items.forEach((it) => {
      const row = ce('article', 'acc-row' + (it.is_read ? '' : ' is-unread'));
      const head = ce('div', 'acc-row__head'), tags = ce('div', 'acc-row__tags');
      if (!it.is_read) {
        const dot = ce('span', 'acc-unread-dot');
        at(dot, 'aria-label', '未读');
        tags.append(dot);
      }
      const [label, cls] = msgTypeInfo(it.type);
      tags.append(ce('span', `acc-badge ${cls}`, label));
      if (it.actor_name) tags.append(ce('span', 'acc-row__time', it.actor_name));
      const tm = ce('time', 'acc-row__time', fmtTime(it.created_at), { title: exactTime(it.created_at) });
      head.append(tags, tm);

      const title = ce('div', 'acc-row__title');
      const link = sUrl(it.link_url);
      if (link) {
        const a = ce('a', 0, it.title || '站内消息', { href: link });
        on(a, 'click', () => {
          if (!it.is_read) {
            fetch(`/api/v1/account/notifications/${it.id}/read`, {
              method: 'POST', credentials: 'same-origin', keepalive: true,
              headers: { 'X-Requested-With': 'zblog-web' },
            }).catch(() => {});
          }
        });
        title.append(a);
      } else {
        tx(title, it.title || '站内消息');
      }

      row.append(head, title);
      if (it.content) row.append(ce('div', 'acc-row__body', it.content));

      const foot = ce('div', 'acc-row__foot'), acts = ce('div', 'acc-row__actions');
      if (link) {
        const go = ce('a', 'acc-link-btn', 0, { href: link });
        go.append(ic('icon-external-link'), ce('span', 0, '查看详情'));
        on(go, 'click', () => {
          if (!it.is_read) {
            fetch(`/api/v1/account/notifications/${it.id}/read`, {
              method: 'POST', credentials: 'same-origin', keepalive: true,
              headers: { 'X-Requested-With': 'zblog-web' },
            }).catch(() => {});
          }
        });
        acts.append(go);
      }
      if (!it.is_read) {
        const rb = ce('button', 'acc-link-btn', 0, { type: 'button' });
        rb.append(ic('icon-check'), ce('span', 0, '标为已读'));
        on(rb, 'click', async () => {
          if (rb.disabled) return;
          rb.disabled = true;
          const res = await req(`/api/v1/account/notifications/${it.id}/read`, 'POST');
          if (!res.ok) { rb.disabled = false; return toast(res.d?.error || '操作失败'); }
          emitUnread(res.d?.unread_count);
          loadMessages();
        });
        acts.append(rb);
      }
      const db = ce('button', 'acc-link-btn acc-link-btn--danger', 0, { type: 'button' });
      db.append(ic('icon-trash'), ce('span', 0, '删除'));
      on(db, 'click', async () => {
        if (!(await askConfirm('删除站内消息', '确认删除这条站内消息吗？删除后不可恢复。', '确认删除'))) return;
        db.disabled = true;
        const res = await req(`/api/v1/account/notifications/${it.id}`, 'DELETE');
        if (!res.ok) { db.disabled = false; return toast(res.d?.error || '删除失败'); }
        toast('消息已删除');
        emitUnread(res.d?.unread_count);
        if (items.length === 1 && S.msgPage > 1) S.msgPage--;
        loadMessages();
      });
      acts.append(db);
      foot.append(acts);
      row.append(foot);
      box.append(row);
    });
    renderPager('messages', d.page || S.msgPage, d.total_pages || 1, (nx) => { S.msgPage = nx; loadMessages(); });
  };

  const loadComments = async () => {
    const seq = ++cmtSeq;
    showStatus('comments', '正在加载评论记录...');
    const qs = `status=${encodeURIComponent(S.cmtStatus)}&page=${S.cmtPage}&page_size=20`;
    const r = await req(`/api/v1/account/comments?${qs}`);
    if (seq !== cmtSeq) return;
    if (!r.ok) return showStatus('comments', r.d?.error || '加载评论记录失败', true);
    const d = r.d || {};
    if (d.page) S.cmtPage = Math.max(1, Number(d.page) || 1);
    const items = Array.isArray(d.items) ? d.items : [];
    const box = lists.get('comments');
    if (!items.length) return showEmpty('comments', 'icon-message', '暂无符合条件的评论记录。');
    box.textContent = '';
    items.forEach((it) => {
      const row = ce('article', 'acc-row');
      const head = ce('div', 'acc-row__head'), tags = ce('div', 'acc-row__tags');
      const [sLabel, sCls] = cmtStatusInfo(it.status);
      tags.append(ce('span', `acc-badge ${sCls}`, sLabel));
      tags.append(ce('span', 'acc-row__time', it.target_type === 'page' ? '独立页' : '文章'));
      if (it.reply_to_author) tags.append(ce('span', 'acc-row__time', `回复 @${it.reply_to_author}`));
      const tm = ce('time', 'acc-row__time', fmtTime(it.created_at), { title: exactTime(it.created_at) });
      head.append(tags, tm);

      const title = ce('div', 'acc-row__title');
      const targetUrl = sUrl(it.target_url);
      if (targetUrl) {
        title.append(ce('a', 0, it.target_title || '查看原文', { href: targetUrl }));
      } else {
        tx(title, it.target_title || '关联内容暂不可访问');
      }

      const body = ce('div', 'acc-row__body', 0, { innerHTML: it.content_html || '' });
      const foot = ce('div', 'acc-row__foot'), acts = ce('div', 'acc-row__actions');
      if (targetUrl) {
        const go = ce('a', 'acc-link-btn', 0, { href: targetUrl });
        go.append(ic('icon-external-link'), ce('span', 0, '定位评论'));
        acts.append(go);
      }
      const db = ce('button', 'acc-link-btn acc-link-btn--danger', 0, { type: 'button' });
      db.append(ic('icon-trash'), ce('span', 0, '删除评论'));
      on(db, 'click', async () => {
        if (!(await askConfirm('删除评论记录', '确认删除这条评论吗？若包含他人回复将一并级联清理且不可恢复。', '确认删除'))) return;
        db.disabled = true;
        const res = await req(`/api/v1/account/comments/${it.id}`, 'DELETE');
        if (!res.ok) { db.disabled = false; return toast(res.d?.error || '删除评论失败'); }
        toast(`已删除 ${res.d?.deleted_count || 1} 条评论记录`);
        if (items.length === 1 && S.cmtPage > 1) S.cmtPage--;
        loadSummary();
        loadComments();
      });
      acts.append(db);
      foot.append(acts);
      row.append(head, title, body, foot);
      box.append(row);
    });
    renderPager('comments', d.page || S.cmtPage, d.total_pages || 1, (nx) => { S.cmtPage = nx; loadComments(); });
  };

  const loadLikes = async () => {
    const seq = ++likeSeq;
    showStatus('likes', '正在加载点赞记录...');
    const r = await req(`/api/v1/account/likes?page=${S.likePage}&page_size=20`);
    if (seq !== likeSeq) return;
    if (!r.ok) return showStatus('likes', r.d?.error || '加载点赞记录失败', true);
    const d = r.d || {};
    if (d.page) S.likePage = Math.max(1, Number(d.page) || 1);
    const items = Array.isArray(d.items) ? d.items : [];
    const box = lists.get('likes');
    if (!items.length) return showEmpty('likes', 'icon-heart', '还没有点赞过文章，去首页逛逛吧。');
    box.textContent = '';
    items.forEach((it) => {
      const card = ce('article', 'acc-like');
      const coverSrc = sUrl(it.cover_image);
      if (coverSrc) {
        const img = ce('img', 'acc-like__cover', 0, { src: coverSrc, alt: it.title || '', loading: 'lazy', decoding: 'async' });
        on(img, 'error', () => img.remove());
        card.append(img);
      }
      const main = ce('div', 'acc-like__main');
      const title = ce('div', 'acc-row__title');
      const u = sUrl(it.url);
      title.append(u ? ce('a', 0, it.title || '无题文章', { href: u }) : ce('span', 0, it.title || '无题文章'));
      main.append(title);
      if (it.summary) main.append(ce('div', 'acc-row__body', it.summary));
      const meta = ce('div', 'acc-like__meta');
      if (it.category_name) meta.append(ce('span', 'acc-badge acc-badge--brand', it.category_name));
      const vSp = ce('span'); vSp.append(ic('icon-eye'), ce('span', 0, String(it.views || 0)));
      const lSp = ce('span'); lSp.append(ic('icon-heart'), ce('span', 0, String(it.likes || 0)));
      meta.append(vSp, lSp, ce('span', 0, `赞于 ${fmtTime(it.liked_at)}`));
      main.append(meta);

      const side = ce('div', 'acc-like__side');
      if (u) {
        const readBtn = ce('a', 'acc-link-btn', 0, { href: u });
        readBtn.append(ic('icon-external-link'), ce('span', 0, '阅读文章'));
        side.append(readBtn);
      }
      const unBtn = ce('button', 'acc-link-btn acc-link-btn--danger', 0, { type: 'button' });
      unBtn.append(ic('icon-heart'), ce('span', 0, '取消点赞'));
      on(unBtn, 'click', async () => {
        if (unBtn.disabled) return;
        unBtn.disabled = true;
        const res = await req(`/api/v1/account/likes/${it.post_id}`, 'DELETE');
        if (!res.ok) { unBtn.disabled = false; return toast(res.d?.error || '取消点赞失败'); }
        toast('已取消点赞');
        if (items.length === 1 && S.likePage > 1) S.likePage--;
        loadSummary();
        loadLikes();
      });
      side.append(unBtn);
      card.append(main, side);
      box.append(card);
    });
    renderPager('likes', d.page || S.likePage, d.total_pages || 1, (nx) => { S.likePage = nx; loadLikes(); });
  };

  const loadTab = (key) => {
    if (!S.user || isSettings) return;
    if (key === 'messages') loadMessages();
    else if (key === 'comments') loadComments();
    else if (key === 'likes') loadLikes();
  };

  const selectTab = (key, updateHash, focusTab) => {
    if (!TABS.includes(key)) key = 'messages';
    S.tab = key;
    tabs.forEach((b) => {
      const act = b.dataset.tab === key;
      at(b, 'aria-selected', String(act));
      b.tabIndex = act ? 0 : -1;
      if (act && focusTab) b.focus();
      if (act) b.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    });
    panels.forEach((p, k) => {
      if (!p) return;
      p.hidden = k !== key;
    });
    if (updateHash && W.location.hash !== `#${key}`) {
      history.replaceState(null, '', `#${key}`);
    }
    loadTab(key);
  };

  // Tablist 键盘交互（Selection by activation：方向键/Home/End 移动焦点，Enter/Space 或点击激活并拉取数据）
  tabs.forEach((b, idx) => {
    on(b, 'click', () => selectTab(b.dataset.tab, true, false));
    on(b, 'keydown', (e) => {
      let nextIdx = -1;
      if (e.key === 'ArrowRight') nextIdx = (idx + 1) % tabs.length;
      else if (e.key === 'ArrowLeft') nextIdx = (idx - 1 + tabs.length) % tabs.length;
      else if (e.key === 'Home') nextIdx = 0;
      else if (e.key === 'End') nextIdx = tabs.length - 1;
      else if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        return selectTab(b.dataset.tab, true, false);
      }
      if (nextIdx >= 0) {
        e.preventDefault();
        tabs.forEach((t, i) => (t.tabIndex = i === nextIdx ? 0 : -1));
        tabs[nextIdx].focus();
      }
    });
  });

  $$('[data-acc-jump]', app).forEach((b) => on(b, 'click', () => selectTab(b.dataset.accJump, true, false)));

  // 消息与评论筛选按钮
  $$('[data-msg-filter]', app).forEach((b) => on(b, 'click', () => {
    S.msgUnreadOnly = b.dataset.msgFilter === 'unread';
    S.msgPage = 1;
    $$('[data-msg-filter]', app).forEach((x) => cl(x, 'is-active', x === b));
    loadMessages();
  }));
  $$('[data-cmt-filter]', app).forEach((b) => on(b, 'click', () => {
    S.cmtStatus = b.dataset.cmtFilter || 'all';
    S.cmtPage = 1;
    $$('[data-cmt-filter]', app).forEach((x) => cl(x, 'is-active', x === b));
    loadComments();
  }));
  readAllBtn && on(readAllBtn, 'click', async () => {
    if (readAllBtn.disabled) return;
    readAllBtn.disabled = true;
    const r = await req('/api/v1/account/notifications/read-all', 'POST');
    if (!r.ok) { readAllBtn.disabled = false; return toast(r.d?.error || '操作失败'); }
    toast('已全部标为已读');
    emitUnread(0);
    loadMessages();
  });

  // 设置页表单提交
  pForm && on(pForm, 'submit', async (e) => {
    e.preventDefault();
    const nickname = pForm.nickname.value.trim(), avatar = pForm.avatar.value.trim(), website = pForm.website.value.trim(), bio = pForm.bio.value.trim();
    if (!nickname || nickname.length > 32) return setFormMsg(pMsg, '昵称须为 1-32 字。', 'err');
    if (avatar && !sUrl(avatar)) return setFormMsg(pMsg, '头像地址格式无效。', 'err');
    if (website && !/^https?:\/\/[^\s"'<>]+$/i.test(website)) return setFormMsg(pMsg, '个人网址须以 http(s):// 开头。', 'err');
    const sb = $('button[type="submit"]', pForm);
    sb.disabled = true; tx(sb, '保存中...'); setFormMsg(pMsg, '', '');
    try {
      const r = await req('/api/v1/auth/profile', 'PUT', { nickname, avatar, website, bio });
      if (!r.ok || !r.d?.user) return setFormMsg(pMsg, r.d?.error || '保存失败。', 'err');
      S.user = r.d.user;
      renderProfileHeader(S.user);
      await W.__zAuth?.ready(true);
      setFormMsg(pMsg, '基础资料已更新。', 'ok');
      toast('资料已更新');
    } finally {
      sb.disabled = false; tx(sb, '保存资料');
    }
  });

  wForm && on(wForm, 'submit', async (e) => {
    e.preventDefault();
    const current_password = wForm.current_password.value, new_password = wForm.new_password.value, cnf = wForm.confirm_password.value;
    if (!current_password) return setFormMsg(wMsg, '请输入当前密码。', 'err');
    if (new_password.length < 8 || new_password.length > 128) return setFormMsg(wMsg, '新密码须为 8-128 位字符。', 'err');
    if (new_password !== cnf) return setFormMsg(wMsg, '两次输入的新密码不一致。', 'err');
    const sb = $('button[type="submit"]', wForm);
    sb.disabled = true; tx(sb, '提交中...'); setFormMsg(wMsg, '', '');
    try {
      const r = await req('/api/v1/auth/password', 'PUT', { current_password, new_password });
      if (!r.ok) return setFormMsg(wMsg, r.d?.error || '修改密码失败。', 'err');
      wForm.reset();
      setFormMsg(wMsg, r.d?.message || '密码已更新。', 'ok');
      toast('密码已更新');
    } finally {
      sb.disabled = false; tx(sb, '更新密码');
    }
  });

  const syncHash = () => {
    const h = (W.location.hash || '').replace(/^#/, '');
    if (!isSettings && h === 'settings') {
      W.location.replace('/account/settings/');
      return 'messages';
    }
    return TABS.includes(h) ? h : 'messages';
  };
  on(W, 'hashchange', () => !isSettings && S.user && selectTab(syncHash(), false, false));

  const syncAuth = (detail) => {
    const authed = !!(detail && detail.authenticated && detail.user);
    const prevId = S.user?.id;
    S.user = authed ? detail.user : null;
    guest.hidden = authed;
    app.hidden = !authed;
    if (!authed) return;
    renderProfileHeader(S.user);
    if (!isSettings && prevId !== S.user.id) {
      loadSummary();
      selectTab(syncHash(), false, false);
    }
  };

  on(W, 'zblog:authchange', (e) => syncAuth(e.detail));
  const initAuth = async () => {
    const st = await W.__zAuth?.ready();
    syncAuth(st || W.__zAuth?.state);
  };
  initAuth();
})();
