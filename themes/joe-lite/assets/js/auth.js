(() => {
  'use strict';
  const z = window.__z;
  if (!z) return;
  const { D, W, $, on, at, ce, ex, ic, toast, req } = z;

  // 全局用户认证状态与登录/注册原生 <dialog> 弹窗（按需加载）
  const A = '/api/v1/auth/', st = { authenticated: false, user: null, registration_enabled: true, smtp_configured: true, unread: 0 };
  let mp = null, dlg = null, md = 'login', bz = false, cds = 0, cdt = 0, wts = [], mo = false, ui = null, dp0 = null;

  const sImg = (r) => (/^(?:https?:\/\/|\/(?!\/))[^\s"'<>]+$/i.test((r || '').trim()) ? r.trim() : '');
  const ch1 = (s) => ((s || '').trim() ? [...s.trim()][0].toUpperCase() : 'U');
  const dName = (u) => (u && (u.nickname || u.username)) || '用户';
  const canR = () => st.registration_enabled && st.smtp_configured;
  const err = (r, fb) => r?.d?.message || r?.d?.error || fb;
  const clsDw = () => $('.mobile-drawer.is-open [data-action="close-overlay"]')?.click();

  const av = (name, url, cls) => {
    const fb = ce('span', `${cls} ${cls === 'mobile-drawer__avatar' ? 'author-card__avatar-fallback' : `${cls}--fb`}`, ch1(name));
    at(fb, 'aria-hidden', 'true');
    const src = sImg(url);
    if (!src) return fb;
    const im = ce('img', cls, 0, { src, alt: '', loading: 'lazy', decoding: 'async' });
    at(im, 'aria-hidden', 'true');
    on(im, 'error', () => im.replaceWith(fb));
    return im;
  };

  const clsMenu = () => {
    mo = false;
    const m = $('.header-user__menu'), b = $('.header-user__btn');
    m && (m.hidden = true);
    ex(b, 0);
  };

  const btn = (cls, id, txt, fn, href, n) => {
    const b = ce(href ? 'a' : 'button', cls, 0, href ? { href } : { type: 'button' });
    b.append(ic(id), ce('span', 0, txt));
    n > 0 && b.append(ce('span', 'header-user__cnt', n > 99 ? '99+' : n));
    fn && on(b, 'click', fn);
    return b;
  };

  const rSlots = () => {
    const sl = $('[data-auth-slot]'), ms = $('[data-auth-mobile-slot]'), dp = $('[data-drawer-profile]'), u = st.user, nm = dName(u);
    if (dp) {
      dp0 ||= [...dp.childNodes].map((n) => n.cloneNode(true));
      if (st.authenticated && u) {
        const mt = ce('div', 'mobile-drawer__pmeta');
        mt.append(ce('div', 'mobile-drawer__name', nm), ce('div', 'mobile-drawer__bio', u.bio || `@${u.username || ''}`));
        dp.replaceChildren(av(nm, u.avatar, 'mobile-drawer__avatar'), mt);
      } else {
        dp.replaceChildren(...dp0.map((n) => n.cloneNode(true)));
      }
    }
    if (sl) {
      sl.textContent = '';
      if (st.authenticated && u) {
        const w = ce('div', 'header-user'), b = ce('button', 'header-user__btn', 0, { type: 'button' });
        at(b, 'aria-haspopup', 'true'); ex(b, 0);
        b.append(av(nm, u.avatar, 'header-user__avatar'), ce('span', 'header-user__name', nm));
        st.unread > 0 && (at(b, 'aria-label', `${nm}，${st.unread} 条未读消息`), b.append(ce('span', 'header-user__dot')));
        b.append(ic('icon-chevron-down'));
        const m = ce('div', 'header-user__menu', 0, { hidden: true });
        on(m, 'click', clsMenu);
        m.append(
          btn('header-user__item', 'icon-bell', '站内消息', 0, '/account/#messages', st.unread),
          btn('header-user__item', 'icon-message', '我的记录', 0, '/account/#comments'),
          btn('header-user__item', 'icon-user', '账号设置', 0, '/account/settings/'),
          btn('header-user__item header-user__item--danger', 'icon-log-out', '退出登录', () => api.logout()),
        );
        on(b, 'click', (e) => { e.stopPropagation(); mo = !mo; m.hidden = !mo; ex(b, mo); });
        w.append(b, m); sl.append(w);
      } else {
        const b = btn('header-auth__btn', 'icon-user', '登录');
        b.dataset.authTrigger = 'login'; at(b, 'aria-label', '登录'); sl.append(b);
      }
    }
    if (ms) {
      ms.textContent = '';
      if (st.authenticated && u) {
        const ac = ce('div', 'mobile-drawer__list');
        on(ac, 'click', clsDw);
        const mkRow = (id, txt, fn, href, n, danger) => {
          const r = ce(href ? 'a' : 'button', `mobile-drawer__link${danger ? ' header-user__item--danger' : ''}`, 0, href ? { href } : { type: 'button' });
          const lb = ce('span', 'mobile-drawer__label');
          lb.append(ic(id), ce('span', 0, txt));
          r.append(lb);
          n > 0 ? r.append(ce('span', 'header-user__cnt', n > 99 ? '99+' : n)) : !danger && r.append(ic('icon-chevron-right'));
          fn && on(r, 'click', fn);
          return r;
        };
        ac.append(
          mkRow('icon-bell', '站内消息', 0, '/account/#messages', st.unread),
          mkRow('icon-user', '账号设置', 0, '/account/settings/'),
          mkRow('icon-log-out', '退出登录', () => api.logout(), 0, 0, 1),
        );
        ms.append(ac);
      } else {
        const b = ce('button', 'mobile-drawer__link', 0, { type: 'button' }), lb = ce('span', 'mobile-drawer__label');
        b.dataset.authTrigger = 'login';
        lb.append(ic('icon-user'), ce('span', 0, '登录 / 注册'));
        b.append(lb, ic('icon-chevron-right')); ms.append(b);
      }
    }
  };

  on(D, 'click', (e) => mo && !e.target.closest('.header-user') && clsMenu());
  on(D, 'keydown', (e) => e.key === 'Escape' && mo && clsMenu());

  const msg = (t, k) => ui && (ui.st.textContent = t || '', ui.st.className = 'cmt-status' + (k ? ` cmt-status--${k}` : ''));

  const fld = (f, sp) => sp.map(([id, lb, t, ph, o]) => {
    const w = ce('div', 'cmt-field'), l = ce('label', 'cmt-label', lb);
    at(l, 'for', 'za-' + id);
    const inp = ce('input', 'cmt-input', 0, Object.assign({ id: 'za-' + id, type: t }, ph ? { placeholder: ph } : 0, o));
    w.append(l, inp); f.append(w); return inp;
  });

  const sCD = () => ui && (ui.cb.disabled = cds > 0 || !canR(), ui.cb.textContent = cds > 0 ? `${cds}s 后重发` : '发送验证码');

  const goCD = (s) => {
    cds = Math.max(1, parseInt(s, 10) || 60);
    clearInterval(cdt); sCD();
    cdt = setInterval(() => { if (--cds <= 0) { cds = 0; clearInterval(cdt); } sCD(); }, 1e3);
  };

  const tab = (nx) => {
    md = nx === 'register' ? 'register' : 'login';
    if (!ui) return;
    msg('', '');
    const ts = [['login', '登录'], ['register', '注册']];

    ui.ts.textContent = '';
    ts.forEach(([k, lb]) => {
      const b = ce('button', `z-auth-tab${md === k ? ' is-active' : ''}`, lb, { type: 'button' });
      at(b, 'role', 'tab'); at(b, 'aria-selected', md === k);
      on(b, 'click', () => tab(k));
      ui.ts.append(b);
    });

    ui.fL.hidden = md !== 'login';
    ui.fR.hidden = md !== 'register';

    if (md === 'register') {
      const al = canR();
      ui.rw.hidden = al;
      if (!al) ui.rw.textContent = st.registration_enabled ? '暂未启用 SMTP 发信。' : '暂未开放注册。';
      ui.re.forEach((e) => (e.disabled = !al));
      sCD();
    }
  };

  const doneW = (v) => wts.length && wts.splice(0).forEach((fn) => fn(v));

  const mkDlg = () => {
    if (dlg) return;
    dlg = ce('dialog', 'z-auth-dlg');
    at(dlg, 'aria-label', '登录与注册');
    const bx = ce('div', 'z-auth-box'), hd = ce('div', 'z-auth-head'), ts = ce('div', 'z-auth-tabs');
    at(ts, 'role', 'tablist');
    const xb = ce('button', 'z-auth-close', 0, { type: 'button' });
    at(xb, 'aria-label', '关闭'); xb.append(ic('icon-x'));
    on(xb, 'click', () => dlg.close());
    hd.append(ts, xb);

    const sEl = ce('div', 'cmt-status');
    at(sEl, 'role', 'status'); at(sEl, 'aria-live', 'polite');

    const mkF = (h) => ce('form', 'z-auth-form', 0, { noValidate: true, hidden: h });
    const mkS = (f, t) => f.appendChild(ce('button', 'btn-primary z-auth-submit', t, { type: 'submit' }));

    const fL = mkF(0), [lA, lP] = fld(fL, [
      ['la', '用户名或邮箱', 'text', '请输入用户名或邮箱', { autocomplete: 'username', required: true }],
      ['lp', '密码', 'password', '请输入密码', { autocomplete: 'current-password', required: true }],
    ]), lS = mkS(fL, '登录');

    const fR = mkF(1), rw = ce('div', 'z-auth-warn', 0, { hidden: true });
    fR.append(rw);
    const [rU, rE] = fld(fR, [
      ['ru', '用户名 *', 'text', '3-24 位字母数字_-', { autocomplete: 'username', maxLength: 24, required: true }],
      ['re', '邮箱 *', 'email', '请输入邮箱', { autocomplete: 'email', maxLength: 120, required: true }],
    ]);
    const cw = ce('div', 'cmt-field'), clb = ce('label', 'cmt-label', '邮箱验证码 *'), crow = ce('div', 'z-auth-code-row');
    at(clb, 'for', 'za-rc');
    const rC = ce('input', 'cmt-input', 0, { id: 'za-rc', type: 'text', inputMode: 'numeric', maxLength: 6, placeholder: '6 位验证码', autocomplete: 'one-time-code', required: true });
    const cb = ce('button', 'z-auth-code-btn', '发送验证码', { type: 'button' });
    crow.append(rC, cb); cw.append(clb, crow); fR.append(cw);
    const [rN, rP] = fld(fR, [
      ['rn', '昵称（选填）', 'text', '选填', { maxLength: 32 }],
      ['rp', '密码 *', 'password', '8-128 位字符', { autocomplete: 'new-password', minLength: 8, maxLength: 128, required: true }],
    ]), rS = mkS(fR, '注册并登录');

    bx.append(hd, fL, fR, sEl);
    dlg.append(bx); D.body.append(dlg);

    ui = { ts, st: sEl, fL, fR, rw, cb, re: [rU, rE, rC, rN, rP, rS] };

    let bd;
    const isBd = (e, r = dlg.getBoundingClientRect()) => e.target === dlg && (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom);
    on(dlg, 'pointerdown', (e) => (bd = isBd(e)));
    on(dlg, 'click', (e) => { const ok = bd && isBd(e); bd = 0; ok && dlg.close(); });
    on(dlg, 'close', () => { [lP, rP].forEach((x) => (x.value = '')); msg('', ''); doneW(null); });

    const run = async (b, wt, it, fn) => {
      if (bz) return;
      bz = b.disabled = 1; b.textContent = wt; msg('', '');
      try { await fn(); } finally { bz = b.disabled = 0; b.textContent = it; }
    };
    const fail = (m, el) => (msg(m, 'err'), el?.focus(), 0);
    const done = (u, m) => { apply({ authenticated: 1, user: u }, 1); doneW(st.user); dlg.close(); toast(m); api.ready(1); };
    const mRe = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

    on(cb, 'click', async () => {
      if (!canR() || cds > 0) return;
      const email = rE.value.trim();
      if (!mRe.test(email)) return fail('请输入有效邮箱', rE);
      cb.disabled = 1; msg('', '');
      const r = await req(`${A}send-code`, 'POST', { email });
      if (r.ok) { msg(r.d.message || '验证码已发送', 'ok'); goCD(r.d.cooldown_seconds || 60); }
      else { msg(err(r, '发送失败'), 'err'); r.d?.cooldown_seconds > 0 ? goCD(r.d.cooldown_seconds) : sCD(); }
    });

    on(fL, 'submit', (e) => {
      e.preventDefault();
      const account = lA.value.trim(), password = lP.value;
      if (!account || !password) return fail('请输入账号和密码', account ? lP : lA);
      run(lS, '登录中...', '登录', async () => {
        const r = await req(`${A}login`, 'POST', { account, password });
        r.ok && r.d.user ? done(r.d.user, `欢迎回来，${dName(r.d.user)}`) : fail(err(r, '账号或密码错误'));
      });
    });

    on(fR, 'submit', (e) => {
      e.preventDefault();
      if (!canR()) return;
      const username = rU.value.trim(), email = rE.value.trim(), code = rC.value.trim(), nickname = rN.value.trim(), password = rP.value;
      if (!/^[a-zA-Z0-9][a-zA-Z0-9_-]{1,22}[a-zA-Z0-9]$/.test(username)) return fail('用户名不合法', rU);
      if (!mRe.test(email)) return fail('请输入有效邮箱', rE);
      if (!/^\d{6}$/.test(code)) return fail('请输入 6 位验证码', rC);
      if (password.length < 8 || password.length > 128) return fail('密码 8-128 位', rP);
      run(rS, '注册中...', '注册并登录', async () => {
        const r = await req(`${A}register`, 'POST', { username, email, code, password, nickname });
        r.ok && r.d.user ? done(r.d.user, '注册成功') : fail(err(r, '注册失败'));
      });
    });
  };

  const apply = (d, emit) => {
    st.authenticated = !!(d?.authenticated && d.user);
    st.user = st.authenticated ? d.user : null;
    if (!st.authenticated) st.unread = 0;
    else if (d.unread_notifications != null) st.unread = Math.max(0, +d.unread_notifications || 0);
    ['registration_enabled', 'smtp_configured'].forEach((k) => typeof d?.[k] === 'boolean' && (st[k] = d[k]));
    rSlots();
    dlg?.open && (st.authenticated ? dlg.close() : tab(md));
    emit && W.dispatchEvent(new CustomEvent('zblog:authchange', { detail: { authenticated: st.authenticated, user: st.user } }));
    return st;
  };
  on(W, 'zblog:unreadchange', (e) => st.authenticated && (st.unread = Math.max(0, Number(e.detail?.unread) || 0), rSlots()));

  let mSeq = 0;
  const api = {
    state: st,
    ready: (force) => {
      if (!force && mp) return mp;
      const q = ++mSeq;
      const p = req(`${A}me`).then((r) => {
        if (q !== mSeq) return st;
        if (r.ok) return apply(r.d, true);
        if (r.s === 401 || r.s === 403) return apply({ authenticated: false, user: null }, true);
        if (mp === p) mp = null;
        return st;
      });
      return (mp = p);
    },
    open: (t) => {
      if (st.authenticated || t === 'profile' || t === 'password') {
        W.location.href = '/account/settings/';
        return Promise.resolve(st);
      }
      mkDlg();
      tab(t || 'login');
      !dlg.open && dlg.showModal();
      !mp && api.ready();
      return Promise.resolve(st);
    },
    require: async (t, force) => {
      await api.ready(force);
      if (st.authenticated && st.user) return st.user;
      return new Promise((res) => { wts.push(res); api.open(t || 'login'); });
    },
    logout: async () => {
      clsMenu();
      mSeq++;
      await req(`${A}logout`, 'POST');
      mSeq++;
      mp = Promise.resolve(apply({ authenticated: false, user: null }, true));
      dlg?.open && dlg.close();
      toast('已退出登录');
    },
  };

  W.__zAuth = api;
  api.ready();
})();
