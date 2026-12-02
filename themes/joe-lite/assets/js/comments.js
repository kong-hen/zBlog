(() => {
  'use strict';
  const z = window.__z;
  if (!z) return;
  const { D, W, $, on, at, ce, rm, ic, toast, req, uh } = z;
  const root = $('#comments[data-provider="builtin"]');
  if (!root || root.dataset.cmtInit) return;
  root.dataset.cmtInit = '1';

  const mount = $('[data-comments-mount]', root) || root;
  const countEl = $('[data-comments-count]', root);
  const tType = root.dataset.targetType || 'post';
  const tId = parseInt(root.dataset.targetId || '0', 10);
  if (!tId) return;

  const PAGE_SIZE = 20;
  let replyTo = null, busy = false, curUser = null, enabled = true, anchored = false, loadSeq = 0;

  const safeURL = (r) => (/^https?:\/\/[^\s"'<>]+$/i.test((r || '').trim()) ? r.trim() : '');
  const safeImg = (r) => (/^(?:https?:\/\/|\/(?!\/))[^\s"'<>]+$/i.test((r || '').trim()) ? r.trim() : '');
  const hashIdx = (s) => [...s].reduce((h, c) => (h * 31 + c.charCodeAt(0)) >>> 0, 0) % 6;
  const firstChar = (s) => ((s || '').trim() ? [...s.trim()][0].toUpperCase() : '?');
  const fmtTime = (iso) => {
    const ts = Date.parse(iso || '');
    if (!Number.isFinite(ts)) return '';
    const s = Math.max(0, Math.floor((Date.now() - ts) / 1000));
    if (s < 60) return '刚刚';
    if (s < 3600) return `${Math.floor(s / 60)} 分钟前`;
    if (s < 86400) return `${Math.floor(s / 3600)} 小时前`;
    if (s < 2592e3) return `${Math.floor(s / 86400)} 天前`;
    return new Date(ts).toISOString().slice(0, 10);
  };

  // 构建登录引导区 + 已登录发表表单 + 评论列表 + 分页骨架
  mount.textContent = '';

  const gate = ce('div', 'cmt-gate');
  const gateInfo = ce('div', 'cmt-gate__info');
  gateInfo.append(ic('icon-user'), ce('span', '', '登录后发表评论'));
  const gateBtn = ce('button', 'btn-primary cmt-submit', '登录 / 注册', { type: 'button' });
  on(gateBtn, 'click', () => W.__zAuth?.require('login'));
  gate.append(gateInfo, gateBtn);

  const form = ce('form', 'cmt-form', '', { noValidate: true, hidden: true });
  const userBar = ce('div', 'cmt-user-bar');
  const userWho = ce('div', 'cmt-user-bar__who');
  const userCfg = ce('a', 'cmt-user-bar__cfg', '账号设置', { href: '/account/settings/' });
  userBar.append(userWho, userCfg);

  const replyBar = ce('div', 'cmt-reply-bar', '', { hidden: true });
  const replyText = ce('span', 'cmt-reply-bar__text');
  const cancelReply = ce('button', 'cmt-reply-bar__cancel', '取消回复', { type: 'button' });
  replyBar.append(replyText, cancelReply);

  // 视觉隐藏防机器蜜罐字段
  const hp = ce('input', 'cmt-hp', '', { type: 'text', name: 'website', tabIndex: -1, autocomplete: 'off' });
  at(hp, 'aria-hidden', 'true');

  const bodyWrap = ce('div', 'cmt-field'), bodyLabel = ce('label', 'cmt-label', '评论内容 *');
  at(bodyLabel, 'for', 'cmt-content');
  const ta = ce('textarea', 'cmt-textarea', '', { id: 'cmt-content', name: 'content', rows: 4, required: true, maxLength: 2000, placeholder: '写下你的想法或讨论（支持 Ctrl / Cmd + Enter 快捷发送）...' });
  bodyWrap.append(bodyLabel, ta);

  const foot = ce('div', 'cmt-form__foot'), msgEl = ce('div', 'cmt-status');
  at(msgEl, 'role', 'status'); at(msgEl, 'aria-live', 'polite');
  const owoWrap = ce('div', 'cmt-owo-wrap'), owoBtn = ce('button', 'cmt-owo-btn', '', { type: 'button' });
  owoBtn.append(ic('icon-smile'), ' 表情');
  at(owoBtn, 'aria-expanded', 'false');
  owoWrap.append(owoBtn);
  let owoL = 0;
  on(owoBtn, 'click', () => {
    const j = root.dataset.owoJs, u = root.dataset.owoJson;
    if (!j || !u) return;
    if (W.__zOwo) return W.__zOwo.toggle(owoBtn, ta, u);
    if (owoL) return;
    owoL = 1;
    D.head.append(z.js(j, () => { owoL = 0; W.__zOwo?.toggle(owoBtn, ta, u); }, () => { owoL = 0; }));
  });
  const submitBtn = ce('button', 'btn-primary cmt-submit', '发表评论', { type: 'submit' });
  foot.append(owoWrap, msgEl, submitBtn);
  form.append(userBar, replyBar, hp, bodyWrap, foot);

  const listWrap = ce('div', 'cmt-list'), pagerWrap = ce('div', 'cmt-pager');
  mount.append(gate, form, listWrap, pagerWrap);

  const setMsg = (text, kind) => {
    msgEl.textContent = text || '';
    msgEl.className = 'cmt-status' + (kind ? ` cmt-status--${kind}` : '');
  };

  const mkAvatar = (name, avatarUrl, isAdmin) => {
    const fb = ce('div', `cmt-avatar ${isAdmin ? 'cmt-avatar--admin' : `cmt-avatar--c${hashIdx(name || '')}`}`, firstChar(name));
    at(fb, 'aria-hidden', 'true');
    const src = safeImg(avatarUrl);
    if (!src) return fb;
    const img = ce('img', 'cmt-avatar cmt-avatar--img', '', { src, alt: '', loading: 'lazy', decoding: 'async' });
    at(img, 'aria-hidden', 'true');
    on(img, 'error', () => img.replaceWith(fb));
    return img;
  };

  const syncAuth = (detail) => {
    curUser = detail && detail.authenticated && detail.user ? detail.user : null;
    if (!enabled) {
      gate.hidden = form.hidden = true;
      return;
    }
    if (curUser) {
      const name = curUser.nickname || curUser.username || '用户';
      userWho.textContent = '';
      userWho.append(
        mkAvatar(name, curUser.avatar, false),
        ce('span', 'cmt-user-bar__name', name),
        ce('span', 'cmt-user-bar__handle', `@${curUser.username || ''}`),
      );
      gate.hidden = true;
      form.hidden = false;
    } else {
      gate.hidden = false;
      form.hidden = true;
      replyTo = null;
      replyBar.hidden = true;
    }
  };

  const setReply = (target) => {
    replyTo = target;
    if (target) {
      replyText.textContent = `正在回复 @${target.author}`;
      replyBar.hidden = false;
      form.scrollIntoView({ behavior: rm.matches ? 'auto' : 'smooth', block: 'nearest' });
      ta.focus();
    } else {
      replyBar.hidden = true;
      replyText.textContent = '';
    }
  };
  on(cancelReply, 'click', () => setReply(null));

  const renderNode = (c, isChild) => {
    const item = ce('article', isChild ? 'cmt-item cmt-item--reply' : 'cmt-item');
    item.id = `comment-${c.id}`;

    const name = c.author_name || '匿名访客';
    const av = mkAvatar(name, c.author_avatar, c.is_admin);

    const main = ce('div', 'cmt-main');
    const meta = ce('div', 'cmt-meta');
    const authorWrap = ce('div', 'cmt-author');

    const link = safeURL(c.author_url);
    authorWrap.append(link ? ce('a', 'cmt-name cmt-name--link', name, { href: link, target: '_blank', rel: 'nofollow ugc noopener noreferrer' }) : ce('span', 'cmt-name', name));
    if (c.is_admin) authorWrap.append(ce('span', 'cmt-badge', '博主'));
    if (isChild && c.reply_to_author) authorWrap.append(ce('span', 'cmt-reply-to', `回复 @${c.reply_to_author}`));

    const right = ce('div', 'cmt-meta__right');
    const timeEl = ce('time', 'cmt-time', fmtTime(c.created_at));
    if (c.created_at) {
      at(timeEl, 'datetime', c.created_at);
      timeEl.title = new Date(c.created_at).toLocaleString('zh-CN');
    }
    const rBtn = ce('button', 'cmt-reply-btn', '回复', { type: 'button' });
    on(rBtn, 'click', async () => {
      if (!curUser) {
        toast?.('请先登录后再回复');
        const u = await W.__zAuth?.require('login');
        if (!u) return;
      }
      setReply({ id: c.id, author: name });
    });
    right.append(timeEl, rBtn);
    meta.append(authorWrap, right);

    const body = ce('div', 'cmt-body', '', { innerHTML: c.content_html || '' });
    main.append(meta, body);

    if (!isChild && Array.isArray(c.replies) && c.replies.length) {
      const repliesBox = ce('div', 'cmt-replies');
      c.replies.forEach((rep) => repliesBox.append(renderNode(rep, true)));
      main.append(repliesBox);
    }

    item.append(av, main);
    return item;
  };

  const renderPager = (page, totalPages) => {
    pagerWrap.textContent = '';
    if (totalPages <= 1) return;
    const mkBtn = (label, disabled, next) => {
      const b = ce('button', 'cmt-page-btn', label, { type: 'button', disabled });
      on(b, 'click', () => loadPage(next, true));
      return b;
    };
    pagerWrap.append(mkBtn('上一页', page <= 1, page - 1), ce('span', 'cmt-page-info', `第 ${page} / ${totalPages} 页`), mkBtn('下一页', page >= totalPages, page + 1));
  };

  const loadPage = async (page, scrollTop) => {
    const seq = ++loadSeq;
    if (!listWrap.childElementCount) {
      listWrap.textContent = '';
      listWrap.append(ce('div', 'comments-card__status', '正在加载评论...'));
    }
    try {
      const url = `/api/v1/comments?target_type=${encodeURIComponent(tType)}&target_id=${tId}&page=${page}&page_size=${PAGE_SIZE}`;
      const r = await req(url);
      if (seq !== loadSeq) return;
      if (!r.ok) throw new Error(r.d.message || r.d.error || '加载评论失败');
      const data = r.d;
      if (data.enabled === false) {
        enabled = false;
        syncAuth(null);
        listWrap.textContent = '';
        listWrap.append(ce('div', 'comments-card__status', '当前未开启内置评论功能。'));
        return;
      }
      if (data.moderation && !msgEl.textContent) setMsg('已开启先审后发，评论经博主审核后展示。', 'muted');
      const total = typeof data.total === 'number' ? data.total : 0;
      if (countEl) countEl.textContent = total > 0 ? `${total} 条` : '';

      const items = Array.isArray(data.items) ? data.items : [];
      listWrap.textContent = '';
      if (!items.length) {
        const empty = ce('div', 'cmt-empty');
        empty.append(ic('icon-message'), ce('span', '', '暂无评论，欢迎留下你的想法。'));
        listWrap.append(empty);
      } else {
        items.forEach((it) => listWrap.append(renderNode(it, false)));
        if (!anchored && /^#comment-\d+$/.test(W.location.hash)) {
          const hit = $(W.location.hash, listWrap);
          if (hit) {
            anchored = true;
            hit.scrollIntoView({ behavior: rm.matches ? 'auto' : 'smooth', block: 'center' });
            !rm.matches && hit.animate?.([
              { backgroundColor: 'var(--color-brand-soft)' },
              { backgroundColor: 'transparent' },
            ], { duration: 1600, easing: 'ease-out' });
          }
        }
      }
      const rootTotal = data.root_total ?? data.total_roots ?? items.length;
      const pageSize = data.page_size || PAGE_SIZE;
      const totalPages = data.total_pages || Math.max(1, Math.ceil(rootTotal / pageSize));
      renderPager(data.page || page, totalPages);
      if (scrollTop) root.scrollIntoView({ behavior: rm.matches ? 'auto' : 'smooth', block: 'start' });
    } catch (err) {
      if (seq !== loadSeq) return;
      listWrap.textContent = '';
      listWrap.append(ce('div', 'comments-card__status', err.message || '评论加载失败，请稍后刷新重试。'));
    }
  };

  on(ta, 'keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
      e.preventDefault();
      form.requestSubmit ? form.requestSubmit() : submitBtn.click();
    }
  });

  on(form, 'submit', async (e) => {
    e.preventDefault();
    if (busy) return;
    if (!curUser) {
      toast?.('请先登录后发表评论');
      W.__zAuth?.require('login');
      return;
    }
    const content = ta.value.trim();
    if (!content) { setMsg('请填写评论内容。', 'err'); ta.focus(); return; }

    busy = true; submitBtn.disabled = true; submitBtn.textContent = '提交中...';
    setMsg('', '');

    try {
      const payload = {
        target_type: tType,
        target_id: tId,
        content,
        website: hp.value,
      };
      if (replyTo) payload.parent_id = replyTo.id;

      const r = await req('/api/v1/comments', 'POST', payload);
      if (r.s === 401) {
        setMsg('登录状态已失效，请重新登录后再提交。', 'err');
        toast?.('登录状态已失效，请重新登录');
        await W.__zAuth?.require('login', true);
        return;
      }
      if (!r.ok) {
        setMsg(r.d.message || r.d.error || (r.s === 429 ? '操作过于频繁，请稍后再试。' : '提交失败，请检查输入后重试。'), 'err');
        return;
      }
      ta.value = '';
      setReply(null);
      if (r.s === 202 || r.d.status === 'pending') {
        setMsg(r.d.message || '评论已提交，审核通过后展示。', 'ok');
      } else {
        setMsg('评论发表成功！', 'ok');
        await loadPage(1, false);
      }
    } catch (_) {
      setMsg('网络异常，评论未能发送，请稍后重试。', 'err');
    } finally {
      busy = false; submitBtn.disabled = false; submitBtn.textContent = '发表评论';
    }
  });

  on(W, 'zblog:authchange', (e) => syncAuth(e.detail));
  if (W.__zAuth?.state) syncAuth(W.__zAuth.state);
  else {
    syncAuth(null);
    uh() && W.__zAuth?.ready();
  }
  loadPage(1, false);
})();
