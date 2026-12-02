/* zBlog 极简管理后台 SPA 主入口（12 项全 4 字导航、桌面端可收缩侧栏、初始化向导与全模块状态闭环） */
(function () {
  'use strict';

  var API = window.ZBlogAPI;
  var ICONS = window.ZBlogIcons;
  var EDITOR = window.ZBlogEditor;
  var esc = API.escapeHTML;

  var routeRenderSeq = 0;
  var dashboardLoadSeq = 0;
  var pagesLoadSeq = 0;
  var linksLoadSeq = 0;
  var settingsLoadSeq = 0;
  var taxPanelLoadSeq = 0;

  var SIDEBAR_COLLAPSE_KEY = 'zblog-admin-sidebar-collapsed';

  var NAV_ITEMS = [
    { key: 'dashboard', label: '数据概览', icon: 'layout-grid', hash: '#dashboard', group: 'overview' },
    { key: 'analytics', label: '流量分析', icon: 'activity', hash: '#analytics', group: 'overview' },
    { key: 'posts', label: '文章管理', icon: 'file-text', hash: '#posts', group: 'content' },
    { key: 'taxonomies', label: '分类标签', icon: 'folder', hash: '#taxonomies', group: 'content' },
    { key: 'pages', label: '页面管理', icon: 'layers', hash: '#pages', group: 'content' },
    { key: 'media', label: '媒体资源', icon: 'image', hash: '#media', group: 'content' },
    { key: 'comments', label: '评论管理', icon: 'message-square', hash: '#comments', group: 'community' },
    { key: 'users', label: '用户管理', icon: 'users', hash: '#users', group: 'community' },
    { key: 'nav', label: '顶部导航', icon: 'compass', hash: '#nav', group: 'system' },
    { key: 'links', label: '友情链接', icon: 'link-2', hash: '#links', group: 'system' },
    { key: 'notifications', label: '通知管理', icon: 'bell', hash: '#notifications', group: 'system' },
    { key: 'settings', label: '站点设置', icon: 'settings', hash: '#settings', group: 'system' }
  ];

  var DEFAULT_THEME_COLOR = '#409eff';
  var HEX_COLOR_RE = /^#[0-9a-fA-F]{6}$/;
  var PRESET_THEME_COLORS = [
    { hex: '#409eff', label: '经典蓝' },
    { hex: '#ff5500', label: '活力暖橙' },
    { hex: '#10b981', label: '翡翠绿' },
    { hex: '#8b5cf6', label: '极光紫' },
    { hex: '#e11d48', label: '玫瑰红' },
    { hex: '#4f46e5', label: '深靛蓝' }
  ];

  var appState = {
    setupRequired: false,
    authenticated: false,
    username: '',
    insecureHTTP: false,
    aiConfigured: false,
    siteURL: '',
    adminPath: API.adminBase,
    themeColor: DEFAULT_THEME_COLOR
  };

  function updateAdminFavicon(hexColor) {
    var color = HEX_COLOR_RE.test(String(hexColor || '').trim())
      ? String(hexColor).trim().toLowerCase()
      : DEFAULT_THEME_COLOR;
    var link = document.querySelector('link[rel="icon"]');
    if (!link) return;
    var encoded = encodeURIComponent(color);
    link.setAttribute(
      'href',
      "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32'%3E%3Crect width='32' height='32' rx='6' fill='" +
      encoded +
      "'/%3E%3Ctext x='16' y='22' text-anchor='middle' font-family='system-ui,sans-serif' font-size='18' font-weight='700' fill='%23fff'%3Ez%3C/text%3E%3C/svg%3E"
    );
  }

  function applyAdminThemePalette(palette) {
    if (!palette || typeof palette !== 'object') return;
    var rootStyle = document.documentElement.style;
    var pairs = [
      ['--tp-brand', palette.brand],
      ['--tp-brand-hover', palette.brand_hover],
      ['--tp-brand-text', palette.brand_text],
      ['--tp-brand-solid', palette.brand_solid],
      ['--tp-brand-soft', palette.brand_soft],
      ['--tp-dark-brand', palette.dark_brand],
      ['--tp-dark-brand-text', palette.dark_brand_text],
      ['--tp-dark-brand-solid', palette.dark_brand_solid],
      ['--tp-dark-brand-soft', palette.dark_brand_soft]
    ];
    pairs.forEach(function (pair) {
      if (pair[1]) {
        rootStyle.setProperty(pair[0], String(pair[1]));
      }
    });
    if (palette.brand) {
      appState.themeColor = String(palette.brand).toLowerCase();
      updateAdminFavicon(palette.brand);
    }
  }

  function getTheme() {
    return document.documentElement.getAttribute('data-theme') === 'dark' ? 'dark' : 'light';
  }

  function toggleTheme() {
    var next = getTheme() === 'dark' ? 'light' : 'dark';
    if (next === 'dark') {
      document.documentElement.setAttribute('data-theme', 'dark');
    } else {
      document.documentElement.removeAttribute('data-theme');
    }
    try { localStorage.setItem('zblog-theme', next); } catch (_) {}
    var btn = document.getElementById('btn-theme-toggle');
    if (btn) {
      btn.innerHTML = ICONS.svg(next === 'dark' ? 'sun' : 'moon');
      btn.setAttribute('title', next === 'dark' ? '切换浅色主题' : '切换深色主题');
    }
  }

  function renderInsecureBanner() {
    if (!appState.insecureHTTP) return '';
    return '<div class="insecure-banner" role="alert">' +
      ICONS.svg('shield-alert') +
      '<span>当前站点以非 HTTPS 方式运行（ZBLOG_SITE_URL 非 https://），公网部署建议经反向代理开启 TLS 加密。</span>' +
    '</div>';
  }

  var currentRouteHash = '#dashboard';
  var ignoringHashRevert = false;

  function navigate(hash) {
    if (window.location.hash === hash) {
      renderCurrentRoute();
    } else {
      window.location.hash = hash;
    }
  }

  async function refreshStatus() {
    var st = await API.get('/api/auth/status', { skipAuthRedirect: true });
    appState.setupRequired = Boolean(st.setup_required);
    appState.authenticated = Boolean(st.authenticated);
    appState.username = st.username || '';
    appState.insecureHTTP = Boolean(st.insecure_http);
    appState.aiConfigured = Boolean(st.ai_configured);
    appState.siteURL = st.site_url || '';
    appState.adminPath = st.admin_path || API.adminBase;
    if (st.max_upload_mb) {
      API.setMaxUploadMB(st.max_upload_mb);
    }
    if (st.theme_palette) {
      applyAdminThemePalette(st.theme_palette);
    } else if (st.theme_color) {
      appState.themeColor = String(st.theme_color).toLowerCase();
      updateAdminFavicon(st.theme_color);
    }
  }

  /* ==================== 初始化向导与登录页 ==================== */

  function renderSetupPage() {
    var root = document.getElementById('app');
    root.innerHTML =
      '<div class="auth-wrapper">' +
        renderInsecureBanner() +
        '<main class="auth-main">' +
          '<div class="auth-card">' +
            '<div class="auth-brand"><span class="auth-brand-mark">z</span><h1 class="auth-title">初始化 zBlog</h1></div>' +
            '<p class="auth-sub">首次运行，请创建唯一管理员账号与站点基础信息。完成后该入口将永久关闭。</p>' +
            '<form id="setup-form" novalidate>' +
              '<div class="form-group">' +
                '<label class="form-label" for="setup-user">管理员用户名</label>' +
                '<input id="setup-user" class="input" type="text" autocomplete="username" placeholder="例如 admin" required>' +
              '</div>' +
              '<div class="form-group">' +
                '<label class="form-label" for="setup-pass">登录密码</label>' +
                '<input id="setup-pass" class="input" type="password" autocomplete="new-password" placeholder="至少 8 位字符" required>' +
              '</div>' +
              '<div class="form-group">' +
                '<label class="form-label" for="setup-pass2">确认密码</label>' +
                '<input id="setup-pass2" class="input" type="password" autocomplete="new-password" placeholder="再次输入密码" required>' +
              '</div>' +
              '<div class="form-grid-2">' +
                '<div class="form-group">' +
                  '<label class="form-label" for="setup-site">站点名称（可选）</label>' +
                  '<input id="setup-site" class="input" type="text" placeholder="zBlog">' +
                '</div>' +
                '<div class="form-group">' +
                  '<label class="form-label" for="setup-author">博主昵称（可选）</label>' +
                  '<input id="setup-author" class="input" type="text" placeholder="博主">' +
                '</div>' +
              '</div>' +
              '<div id="setup-error" class="form-error" style="margin-bottom:12px;" hidden></div>' +
              '<button type="submit" class="btn btn-primary" id="btn-setup-submit" style="width:100%;">完成初始化并进入后台</button>' +
            '</form>' +
          '</div>' +
        '</main>' +
      '</div>';

    var form = document.getElementById('setup-form');
    var errEl = document.getElementById('setup-error');
    var submitBtn = document.getElementById('btn-setup-submit');

    form.addEventListener('submit', async function (e) {
      e.preventDefault();
      errEl.hidden = true;
      var username = document.getElementById('setup-user').value.trim();
      var password = document.getElementById('setup-pass').value;
      var password2 = document.getElementById('setup-pass2').value;
      var siteTitle = document.getElementById('setup-site').value.trim();
      var authorName = document.getElementById('setup-author').value.trim();

      if (username.length < 3) {
        errEl.textContent = '用户名至少需要 3 个字符';
        errEl.hidden = false;
        return;
      }
      if (password.length < 8) {
        errEl.textContent = '密码长度不能少于 8 位';
        errEl.hidden = false;
        return;
      }
      if (password !== password2) {
        errEl.textContent = '两次输入的密码不一致';
        errEl.hidden = false;
        return;
      }

      API.setButtonLoading(submitBtn, true, '正在初始化...');
      try {
        await API.post('/api/auth/setup', {
          username: username,
          password: password,
          site_title: siteTitle,
          author_name: authorName
        }, { skipAuthRedirect: true });
        await refreshStatus();
        API.toast('初始化完成，欢迎使用 zBlog', 'success');
        renderShell();
      } catch (err) {
        errEl.textContent = err.message || '初始化失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(submitBtn, false);
      }
    });
  }

  function renderLoginPage() {
    var root = document.getElementById('app');
    root.innerHTML =
      '<div class="auth-wrapper">' +
        renderInsecureBanner() +
        '<main class="auth-main">' +
          '<div class="auth-card">' +
            '<div class="auth-brand"><span class="auth-brand-mark">z</span><h1 class="auth-title">zBlog 管理后台</h1></div>' +
            '<p class="auth-sub">请输入管理员凭证继续</p>' +
            '<form id="login-form" novalidate>' +
              '<div class="form-group">' +
                '<label class="form-label" for="login-user">用户名</label>' +
                '<input id="login-user" class="input" type="text" autocomplete="username" placeholder="请输入管理员用户名" required>' +
              '</div>' +
              '<div class="form-group">' +
                '<label class="form-label" for="login-pass">密码</label>' +
                '<input id="login-pass" class="input" type="password" autocomplete="current-password" placeholder="请输入登录密码" required>' +
              '</div>' +
              '<div id="login-error" class="form-error" style="margin-bottom:12px;" hidden></div>' +
              '<button type="submit" class="btn btn-primary" id="btn-login-submit" style="width:100%;">登录</button>' +
            '</form>' +
          '</div>' +
        '</main>' +
      '</div>';

    var form = document.getElementById('login-form');
    var errEl = document.getElementById('login-error');
    var submitBtn = document.getElementById('btn-login-submit');

    form.addEventListener('submit', async function (e) {
      e.preventDefault();
      errEl.hidden = true;
      var username = document.getElementById('login-user').value.trim();
      var password = document.getElementById('login-pass').value;
      if (!username || !password) {
        errEl.textContent = '请输入用户名和密码';
        errEl.hidden = false;
        return;
      }

      API.setButtonLoading(submitBtn, true, '登录中...');
      try {
        await API.post('/api/auth/login', { username: username, password: password }, { skipAuthRedirect: true });
        await refreshStatus();
        API.toast('登录成功', 'success');
        renderShell();
      } catch (err) {
        errEl.textContent = err.message || '登录失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(submitBtn, false);
      }
    });
  }

  /* ==================== 主壳层与全局操作 ==================== */

  function openChangePasswordModal() {
    var ov = API.openModal({
      title: '修改管理员密码',
      body:
        '<form id="pwd-form" novalidate>' +
          '<div class="form-group"><label class="form-label" for="pwd-old">当前密码</label><input id="pwd-old" type="password" class="input" autocomplete="current-password" required></div>' +
          '<div class="form-group"><label class="form-label" for="pwd-new">新密码（至少 8 位）</label><input id="pwd-new" type="password" class="input" autocomplete="new-password" required></div>' +
          '<div class="form-group"><label class="form-label" for="pwd-new2">确认新密码</label><input id="pwd-new2" type="password" class="input" autocomplete="new-password" required></div>' +
          '<div id="pwd-err" class="form-error" hidden></div>' +
        '</form>',
      footer:
        '<button type="button" class="btn" data-modal-close>取消</button>' +
        '<button type="button" class="btn btn-primary" id="btn-pwd-save">确认修改</button>'
    });
    if (!ov) return;

    var form = ov.querySelector('#pwd-form');
    var saveBtn = ov.querySelector('#btn-pwd-save');
    var errEl = ov.querySelector('#pwd-err');

    async function doChangePassword() {
      errEl.hidden = true;
      var oldPwd = ov.querySelector('#pwd-old').value;
      var newPwd = ov.querySelector('#pwd-new').value;
      var newPwd2 = ov.querySelector('#pwd-new2').value;
      if (!oldPwd || newPwd.length < 8) {
        errEl.textContent = '请输入当前密码且新密码不少于 8 位';
        errEl.hidden = false;
        return;
      }
      if (newPwd !== newPwd2) {
        errEl.textContent = '两次输入的新密码不一致';
        errEl.hidden = false;
        return;
      }
      API.setButtonLoading(saveBtn, true, '提交中...');
      try {
        await API.post('/api/auth/password', { current_password: oldPwd, new_password: newPwd });
        API.closeModal();
        API.toast('密码已修改，请使用新密码重新登录', 'success');
        appState.authenticated = false;
        renderLoginPage();
      } catch (err) {
        errEl.textContent = err.message || '修改失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(saveBtn, false);
      }
    }

    if (form) {
      form.addEventListener('submit', function (e) {
        e.preventDefault();
        doChangePassword();
      });
    }
    saveBtn.addEventListener('click', doChangePassword);
  }

  function openImportMarkdownModal(onDone) {
    var ov = API.openModal({
      title: '导入标准 Markdown',
      body:
        '<div class="form-group">' +
          '<label class="form-label" for="imp-file">选择 .md 单篇文件或 .zip 归档包</label>' +
          '<input id="imp-file" type="file" accept=".md,.markdown,.zip" class="input" style="padding:6px;">' +
          '<div class="form-hint">支持带有 YAML Frontmatter 的单篇 .md，或由本系统导出的 posts/*.md 与 pages/*.md 压缩包。</div>' +
        '</div>' +
        '<div class="form-group">' +
          '<label class="form-label" for="imp-conflict">Slug 冲突策略</label>' +
          '<select id="imp-conflict" class="select">' +
            '<option value="skip">跳过已有同 Slug 条目（默认）</option>' +
            '<option value="overwrite">覆盖更新已有同 Slug 条目</option>' +
          '</select>' +
        '</div>' +
        '<div id="imp-result"></div>',
      footer:
        '<button type="button" class="btn" data-modal-close>关闭</button>' +
        '<button type="button" class="btn btn-primary" id="btn-imp-go">' + ICONS.svg('upload') + '<span>开始导入</span></button>'
    });
    if (!ov) return;

    var goBtn = ov.querySelector('#btn-imp-go');
    var fileEl = ov.querySelector('#imp-file');
    var conflictEl = ov.querySelector('#imp-conflict');
    var resultEl = ov.querySelector('#imp-result');

    goBtn.addEventListener('click', async function () {
      var file = fileEl.files && fileEl.files[0];
      if (!file) {
        API.toast('请先选择待导入的 .md 或 .zip 文件', 'warning');
        return;
      }
      API.setButtonLoading(goBtn, true, '正在解析并导入...');
      try {
        var fd = new FormData();
        fd.append('file', file);
        fd.append('conflict', conflictEl.value);
        var res = await API.request('POST', '/api/posts/import', { body: fd });
        var errList = (res.errors || []).map(function (e) { return '<li>' + esc(e) + '</li>'; }).join('');
        resultEl.innerHTML =
          '<div class="inline-notice inline-notice-info" style="margin-top:12px;">' +
            ICONS.svg('check-circle') +
            '<div>新增 <strong>' + (res.created || 0) + '</strong> 篇，更新 <strong>' + (res.updated || 0) + '</strong> 篇，跳过 <strong>' + (res.skipped || 0) + '</strong> 篇。' +
              (errList ? '<ul style="margin:6px 0 0;padding-left:18px;color:var(--color-danger);">' + errList + '</ul>' : '') +
            '</div>' +
          '</div>';
        API.toast('Markdown 导入完成', 'success');
        if (typeof onDone === 'function') onDone();
      } catch (err) {
        API.toast(err.message || '导入失败', 'error');
      } finally {
        API.setButtonLoading(goBtn, false);
      }
    });
  }

  function isSidebarCollapsed() {
    try {
      return localStorage.getItem(SIDEBAR_COLLAPSE_KEY) === '1';
    } catch (_) {
      return false;
    }
  }

  function renderShell() {
    var root = document.getElementById('app');
    var isDark = getTheme() === 'dark';
    var collapsed = isSidebarCollapsed();
    var adminName = appState.username || 'admin';
    var adminInitial = adminName.charAt(0).toUpperCase() || 'A';

    var navHTML = NAV_ITEMS.map(function (item, idx) {
      var divider = idx > 0 && NAV_ITEMS[idx - 1].group !== item.group
        ? '<div class="nav-divider" role="separator" aria-hidden="true"></div>'
        : '';
      return divider +
        '<a href="' + item.hash + '" class="nav-item" data-nav="' + item.key + '" title="' + esc(item.label) + '">' +
          ICONS.svg(item.icon) + '<span class="nav-label">' + esc(item.label) + '</span></a>';
    }).join('');

    root.innerHTML =
      '<div class="shell">' +
        renderInsecureBanner() +
        '<div class="shell-body">' +
          '<div class="sidebar-backdrop" id="sidebar-backdrop"></div>' +
          '<aside class="sidebar' + (collapsed ? ' collapsed' : '') + '" id="sidebar">' +
            '<div class="sidebar-header">' +
              '<a href="#dashboard" class="brand-link" title="zBlog 后台"><span class="brand-dot">z</span><span class="brand-text">zBlog 后台</span></a>' +
              '<button type="button" class="btn btn-ghost btn-icon btn-sm sidebar-collapse-btn" id="btn-sidebar-collapse" aria-expanded="' + (!collapsed ? 'true' : 'false') + '" aria-label="' + (collapsed ? '展开侧边栏' : '收缩侧边栏') + '" title="' + (collapsed ? '展开侧边栏' : '收缩侧边栏') + '">' +
                ICONS.svg(collapsed ? 'panel-left-open' : 'panel-left-close') +
              '</button>' +
              '<button type="button" class="btn btn-ghost btn-icon btn-sm mobile-menu-btn" id="btn-sidebar-close" aria-label="收起菜单">' + ICONS.svg('x') + '</button>' +
            '</div>' +
            '<nav class="sidebar-nav" aria-label="后台导航">' + navHTML + '</nav>' +
            '<div class="sidebar-footer" title="当前管理员：' + esc(adminName) + '">' +
              '<span class="sidebar-user-badge" aria-hidden="true">' + esc(adminInitial) + '</span>' +
              '<span class="sidebar-footer-text">当前管理员：' + esc(adminName) + '</span>' +
            '</div>' +
          '</aside>' +
          '<div class="main-column">' +
            '<header class="topbar">' +
              '<div class="topbar-left">' +
                '<button type="button" class="btn btn-ghost btn-icon mobile-menu-btn" id="btn-sidebar-open" aria-label="展开菜单">' + ICONS.svg('menu') + '</button>' +
                '<h1 class="topbar-title" id="topbar-title">数据概览</h1>' +
              '</div>' +
              '<div class="topbar-actions">' +
                '<a href="' + esc(appState.siteURL || '/') + '" target="_blank" rel="noopener" class="btn btn-ghost btn-sm">' + ICONS.svg('external-link') + '<span>查看站点</span></a>' +
                '<button type="button" class="btn btn-ghost btn-icon" id="btn-theme-toggle" title="' + (isDark ? '切换浅色主题' : '切换深色主题') + '">' + ICONS.svg(isDark ? 'sun' : 'moon') + '</button>' +
                '<button type="button" class="btn btn-ghost btn-icon" id="btn-change-pwd" title="修改密码">' + ICONS.svg('key') + '</button>' +
                '<button type="button" class="btn btn-ghost btn-icon" id="btn-logout" title="退出登录">' + ICONS.svg('log-out') + '</button>' +
              '</div>' +
            '</header>' +
            '<div class="workspace-scroll" id="workspace-scroll">' +
              '<main class="workspace" id="workspace"></main>' +
            '</div>' +
          '</div>' +
        '</div>' +
      '</div>';

    var sidebar = document.getElementById('sidebar');
    var backdrop = document.getElementById('sidebar-backdrop');
    var collapseBtn = document.getElementById('btn-sidebar-collapse');
    var closeDrawer = function () {
      sidebar.classList.remove('open');
      backdrop.classList.remove('open');
    };
    if (collapseBtn) {
      collapseBtn.addEventListener('click', function () {
        var nextCollapsed = !sidebar.classList.contains('collapsed');
        sidebar.classList.toggle('collapsed', nextCollapsed);
        collapseBtn.setAttribute('aria-expanded', nextCollapsed ? 'false' : 'true');
        var label = nextCollapsed ? '展开侧边栏' : '收缩侧边栏';
        collapseBtn.setAttribute('aria-label', label);
        collapseBtn.setAttribute('title', label);
        collapseBtn.innerHTML = ICONS.svg(nextCollapsed ? 'panel-left-open' : 'panel-left-close');
        try {
          localStorage.setItem(SIDEBAR_COLLAPSE_KEY, nextCollapsed ? '1' : '0');
        } catch (_) {}
      });
    }
    document.getElementById('btn-sidebar-open').addEventListener('click', function () {
      sidebar.classList.add('open');
      backdrop.classList.add('open');
    });
    document.getElementById('btn-sidebar-close').addEventListener('click', closeDrawer);
    backdrop.addEventListener('click', closeDrawer);
    var guardLinkNavigation = function (el) {
      if (!el) return;
      el.addEventListener('click', async function (e) {
        var targetHash = el.getAttribute('href') || '#dashboard';
        if (EDITOR && typeof EDITOR.isDirty === 'function' && EDITOR.isDirty()) {
          e.preventDefault();
          var ok = typeof EDITOR.confirmLeaveIfDirty === 'function'
            ? await EDITOR.confirmLeaveIfDirty()
            : true;
          if (!ok) {
            closeDrawer();
            return;
          }
          if (typeof EDITOR.unmount === 'function') EDITOR.unmount();
          closeDrawer();
          navigate(targetHash);
          return;
        }
        closeDrawer();
      });
    };

    guardLinkNavigation(sidebar.querySelector('.brand-link'));
    sidebar.querySelectorAll('.nav-item').forEach(guardLinkNavigation);

    document.getElementById('btn-theme-toggle').addEventListener('click', toggleTheme);
    document.getElementById('btn-change-pwd').addEventListener('click', openChangePasswordModal);
    document.getElementById('btn-logout').addEventListener('click', async function () {
      var ok = await API.confirmDialog({
        title: '退出登录',
        message: '确认退出当前管理后台会话吗？',
        confirmText: '退出登录'
      });
      if (!ok) return;
      if (EDITOR && typeof EDITOR.unmount === 'function') EDITOR.unmount();
      try {
        await API.post('/api/auth/logout', {});
      } catch (_) {}
      appState.authenticated = false;
      API.toast('已安全退出', 'info');
      renderLoginPage();
    });

    renderCurrentRoute();
  }

  /* ==================== 视图 1：概览与构建 ==================== */

  async function renderDashboard(ws) {
    var routeSeq = ws.dataset.routeSeq || '';
    var seq = ++dashboardLoadSeq;
    if (ws.querySelector('.stats-grid')) {
      API.setContainerLoading(ws, true, '刷新概览数据...');
    } else {
      ws.innerHTML = '<div class="boot-loading" style="min-height:260px;"><span class="spinner"></span><span>加载概览数据...</span></div>';
    }
    try {
      var data = await API.get('/api/dashboard');
      if (seq !== dashboardLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      var s = data.stats || {};
      var tt = data.traffic_today || {};
      var b = data.build || {};
      var recent = data.recent_posts || [];
      appState.aiConfigured = Boolean(data.ai_configured);

      var buildBadge = b.running
        ? '<span class="badge badge-brand"><span class="spinner" style="width:11px;height:11px;"></span>构建中</span>'
        : (b.last_error
          ? '<span class="badge badge-danger">最近构建异常</span>'
          : '<span class="badge badge-success">静态产物就绪</span>');

      var recentRows = recent.length === 0
        ? '<div class="empty-state" style="padding:32px 12px;">' + ICONS.svg('file-text', 'icon-xl') + '<div class="empty-state-title">还没有文章</div><button type="button" class="btn btn-primary btn-sm" id="btn-empty-write">写第一篇文章</button></div>'
        : '<div class="table-wrap"><table class="table"><tbody>' + recent.map(function (p) {
            return '<tr>' +
              '<td><a href="#posts/' + p.id + '" class="post-title-link">' + esc(p.title) + '</a><div class="post-slug-sub">/posts/' + esc(p.slug) + '.html</div></td>' +
              '<td><span class="badge ' + (p.status === 'published' ? 'badge-success' : '') + '">' + (p.status === 'published' ? '已发布' : '草稿') + '</span></td>' +
              '<td style="text-align:right;color:var(--text-muted);font-size:12px;white-space:nowrap;">' + API.formatDate(p.updated_at) + '</td>' +
            '</tr>';
          }).join('') + '</tbody></table></div>';

      var pendingComments = Number(s.pending_comments || 0);
      var commentSubHTML = pendingComments > 0
        ? '<span class="stat-pending-pill">待审核 ' + pendingComments + ' 条</span>'
        : '全部已审核 · 点击管理';

      ws.innerHTML =
        '<div class="stats-grid">' +
          '<div class="stat-card"><div class="stat-label">已发布文章</div><div class="stat-value">' + (s.published_posts || 0) + '</div><div class="stat-sub">草稿 ' + (s.draft_posts || 0) + ' 篇</div></div>' +
          '<a href="#comments" class="stat-card stat-card-link" id="stat-card-comments"><div class="stat-label">评论总数</div><div class="stat-value">' + (s.total_comments || 0) + '</div><div class="stat-sub">' + commentSubHTML + '</div></a>' +
          '<a href="#users" class="stat-card stat-card-link" id="stat-card-users"><div class="stat-label">注册用户</div><div class="stat-value">' + Number(s.total_users || 0) + '</div><div class="stat-sub">' + Number(s.active_users || 0) + ' 位正常可用</div></a>' +
          '<div class="stat-card"><div class="stat-label">分类与标签</div><div class="stat-value">' + (s.categories || 0) + ' / ' + (s.tags || 0) + '</div><div class="stat-sub">独立页面 ' + (s.pages || 0) + ' 个</div></div>' +
          '<div class="stat-card"><div class="stat-label">媒体资源</div><div class="stat-value">' + (s.media || 0) + '</div><div class="stat-sub">启用通知渠道 ' + (s.enabled_notify_channels || 0) + ' 个</div></div>' +
          '<a href="#analytics" class="stat-card stat-card-link" id="stat-card-analytics"><div class="stat-label">今日流量 / 累计阅读</div><div class="stat-value">' + (s.total_views || 0) + '</div><div class="stat-sub">今日真人 ' + Number(tt.human_pv || 0) + ' · 蜘蛛 ' + Number(tt.search_bot_hits || 0) + ' · AI ' + Number(tt.ai_bot_hits || 0) + '</div></a>' +
        '</div>' +

        '<div class="dashboard-grid">' +
          '<div class="card">' +
            '<div class="card-header"><h2 class="card-title">纯静态化构建引擎</h2>' + buildBadge + '</div>' +
            '<div class="card-body">' +
              '<div class="build-meta">' +
                '<div class="build-meta-item"><div class="build-meta-label">最近构建时间</div><div class="build-meta-val">' + (b.last_built_at ? API.formatDate(b.last_built_at) : '尚未构建') + '</div></div>' +
                '<div class="build-meta-item"><div class="build-meta-label">构建耗时 / 模式</div><div class="build-meta-val">' + (b.last_duration_ms || 0) + ' ms · ' + esc(b.last_kind || '-') + '</div></div>' +
                '<div class="build-meta-item"><div class="build-meta-label">已生成静态页面</div><div class="build-meta-val">' + (b.page_count || 0) + ' 页</div></div>' +
                '<div class="build-meta-item"><div class="build-meta-label">累计构建次数</div><div class="build-meta-val">' + (b.total_builds || 0) + ' 次</div></div>' +
              '</div>' +
              (b.last_error ? '<div class="inline-notice inline-notice-warn" style="margin-bottom:14px;">' + ICONS.svg('alert-triangle') + '<span>' + esc(b.last_error) + '</span></div>' : '') +
              '<div class="toolbar-group">' +
                '<button type="button" class="btn btn-primary" id="btn-ssg-rebuild">' + ICONS.svg('refresh-cw') + '<span>全量重新生成</span></button>' +
                '<a class="btn" href="' + API.apiURL('/api/posts/export') + '">' + ICONS.svg('download') + '<span>导出 Markdown (.zip)</span></a>' +
                '<button type="button" class="btn" id="btn-dash-import">' + ICONS.svg('upload') + '<span>导入 Markdown</span></button>' +
              '</div>' +
            '</div>' +
          '</div>' +

          '<div class="card">' +
            '<div class="card-header">' +
              '<h2 class="card-title">最近更新</h2>' +
              '<button type="button" class="btn btn-primary btn-sm" id="btn-dash-new">' + ICONS.svg('plus') + '<span>写文章</span></button>' +
            '</div>' +
            '<div class="card-body" style="padding:0;">' + recentRows + '</div>' +
          '</div>' +
        '</div>';

      API.setContainerLoading(ws, false);
      API.animateEnter(ws);

      var rebuildBtn = document.getElementById('btn-ssg-rebuild');
      rebuildBtn.addEventListener('click', async function () {
        API.setButtonLoading(rebuildBtn, true, '重建中...');
        try {
          var res = await API.post('/api/ssg/rebuild', {});
          API.toast((res.build && res.build.message) || '已触发全量静态化重建', 'success');
          renderDashboard(ws);
        } catch (err) {
          API.toast(err.message || '重建失败', 'error');
        } finally {
          API.setButtonLoading(rebuildBtn, false);
        }
      });

      document.getElementById('btn-dash-import').addEventListener('click', function () {
        openImportMarkdownModal(function () { renderDashboard(ws); });
      });
      document.getElementById('btn-dash-new').addEventListener('click', function () { navigate('#posts/new'); });
      var emptyWrite = document.getElementById('btn-empty-write');
      if (emptyWrite) emptyWrite.addEventListener('click', function () { navigate('#posts/new'); });
    } catch (err) {
      if (seq !== dashboardLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      API.setContainerLoading(ws, false);
      ws.innerHTML = '<div class="card"><div class="empty-state">' + ICONS.svg('alert-triangle', 'icon-xl') + '<div>加载概览失败：' + esc(err.message) + '</div></div></div>';
    }
  }

  /* ==================== 视图 2：文章列表 ==================== */

  var postsQuery = { status: '', category_id: '', q: '', page: 1 };

  async function renderPostsList(ws) {
    ws.innerHTML =
      '<div class="toolbar">' +
        '<div class="toolbar-group">' +
          '<div class="search-box">' + ICONS.svg('search') + '<input id="f-post-q" class="input" type="search" placeholder="搜索标题、Slug 或摘要..." value="' + esc(postsQuery.q) + '" aria-label="搜索文章"></div>' +
          '<select id="f-post-status" class="select" style="width:auto;" aria-label="按状态筛选">' +
            '<option value="">全部状态</option>' +
            '<option value="published"' + (postsQuery.status === 'published' ? ' selected' : '') + '>已发布</option>' +
            '<option value="draft"' + (postsQuery.status === 'draft' ? ' selected' : '') + '>草稿</option>' +
          '</select>' +
          '<select id="f-post-cat" class="select" style="width:auto;" aria-label="按分类筛选"><option value="">全部分类</option></select>' +
        '</div>' +
        '<div class="toolbar-group">' +
          '<a class="btn" href="' + API.apiURL('/api/posts/export') + '">' + ICONS.svg('download') + '<span>导出</span></a>' +
          '<button type="button" class="btn" id="btn-posts-import">' + ICONS.svg('upload') + '<span>导入</span></button>' +
          '<button type="button" class="btn btn-primary" id="btn-posts-new">' + ICONS.svg('plus') + '<span>写文章</span></button>' +
        '</div>' +
      '</div>' +
      '<div id="posts-table-wrap" class="async-panel"><div class="boot-loading" style="min-height:240px;"><span class="spinner"></span><span>加载文章列表...</span></div></div>';

    API.animateEnter(ws);

    var qInput = document.getElementById('f-post-q');
    var statusSel = document.getElementById('f-post-status');
    var catSel = document.getElementById('f-post-cat');
    var tableWrap = document.getElementById('posts-table-wrap');
    var loadSeq = 0;

    try {
      var catRes = await API.get('/api/categories');
      var cats = catRes.items || [];
      if (catSel && document.body.contains(catSel)) {
        catSel.innerHTML = buildCategoryOptionHTML(cats, postsQuery.category_id, '全部分类');
      }
    } catch (_) {}

    async function loadPostsTable(shouldScrollTop) {
      var seq = ++loadSeq;
      API.setContainerLoading(tableWrap, true, '加载文章列表...');
      try {
        var qs = new URLSearchParams();
        if (postsQuery.status) qs.set('status', postsQuery.status);
        if (postsQuery.category_id) qs.set('category_id', postsQuery.category_id);
        if (postsQuery.q) qs.set('q', postsQuery.q);
        qs.set('page', String(postsQuery.page));
        qs.set('page_size', '15');

        var pageData = await API.get('/api/posts?' + qs.toString());
        if (seq !== loadSeq || !document.body.contains(tableWrap)) return;
        API.setContainerLoading(tableWrap, false);
        if (pageData.page) {
          postsQuery.page = Math.max(1, Number(pageData.page) || 1);
        }

        var items = pageData.items || [];
        var cardModeLabel = { default: '左图右文', single: '单大图', multiple: '三图', none: '无图' };

        var bodyHTML = items.length === 0
          ? '<div class="empty-state">' + ICONS.svg('file-text', 'icon-xl') + '<div class="empty-state-title">没有匹配的文章</div><div>点击右上角「写文章」开始创作，或导入已有 Markdown 文档。</div></div>'
          : '<div class="table-wrap"><table class="table"><thead><tr>' +
              '<th>标题与路径</th><th>分类</th><th>状态</th><th>推荐位</th><th>卡片</th><th>阅读 / 赞</th><th>更新时间</th><th style="text-align:right;">操作</th>' +
            '</tr></thead><tbody>' +
            items.map(function (p) {
              return '<tr>' +
                '<td class="post-title-cell"><a href="#posts/' + p.id + '" class="post-title-link">' + esc(p.title) + '</a><div class="post-slug-sub">/posts/' + esc(p.slug) + '.html</div></td>' +
                '<td style="white-space:nowrap;">' + (p.category ? (p.category.parent ? '<span class="badge">' + esc(p.category.parent.name) + ' / ' + esc(p.category.name) + '</span>' : '<span class="badge">' + esc(p.category.name) + '</span>') : '<span style="color:var(--text-muted);">-</span>') + '</td>' +
                '<td style="white-space:nowrap;"><span class="badge ' + (p.status === 'published' ? 'badge-success' : '') + '">' + (p.status === 'published' ? '已发布' : '草稿') + '</span></td>' +
                '<td style="white-space:nowrap;"><div class="flag-group">' +
                  '<button type="button" class="flag-btn' + (p.is_pinned ? ' active' : '') + '" data-toggle="is_pinned" data-id="' + p.id + '" title="切换置顶">' + ICONS.svg('pin') + '<span>置顶</span></button>' +
                  '<button type="button" class="flag-btn' + (p.is_carousel ? ' active' : '') + '" data-toggle="is_carousel" data-id="' + p.id + '" title="切换轮播">' + ICONS.svg('film') + '<span>轮播</span></button>' +
                  '<button type="button" class="flag-btn' + (p.is_featured ? ' active' : '') + '" data-toggle="is_featured" data-id="' + p.id + '" title="切换推荐">' + ICONS.svg('star') + '<span>推荐</span></button>' +
                '</div></td>' +
                '<td style="white-space:nowrap;"><span class="badge">' + esc(cardModeLabel[p.card_mode] || p.card_mode) + '</span></td>' +
                '<td style="white-space:nowrap;font-size:12px;color:var(--text-muted);">' + (p.views || 0) + ' / ' + (p.likes || 0) + '</td>' +
                '<td style="white-space:nowrap;font-size:12px;color:var(--text-muted);">' + API.formatDate(p.updated_at) + '</td>' +
                '<td style="text-align:right;white-space:nowrap;">' +
                  '<a class="btn btn-ghost btn-icon btn-sm" href="#posts/' + p.id + '" title="编辑">' + ICONS.svg('edit-3') + '</a>' +
                  '<a class="btn btn-ghost btn-icon btn-sm" href="' + API.apiURL('/preview/posts/' + p.id) + '" target="_blank" rel="noopener" title="预览">' + ICONS.svg('eye') + '</a>' +
                  '<button type="button" class="btn btn-danger btn-icon btn-sm" data-del-post="' + p.id + '" data-title="' + esc(p.title) + '" title="删除">' + ICONS.svg('trash-2') + '</button>' +
                '</td>' +
              '</tr>';
            }).join('') +
            '</tbody></table></div>';

        tableWrap.innerHTML =
          '<div class="card">' +
            bodyHTML +
            '<div class="pagination">' +
              '<span>共 ' + (pageData.total || 0) + ' 篇文章</span>' +
              '<div class="toolbar-group">' +
                '<button type="button" class="btn btn-sm" id="btn-post-prev" ' + (postsQuery.page <= 1 ? 'disabled' : '') + '>' + ICONS.svg('chevron-left') + '<span>上一页</span></button>' +
                '<span>第 ' + (pageData.page || 1) + ' / ' + Math.max(1, pageData.total_pages || 1) + ' 页</span>' +
                '<button type="button" class="btn btn-sm" id="btn-post-next" ' + (postsQuery.page >= (pageData.total_pages || 1) ? 'disabled' : '') + '><span>下一页</span>' + ICONS.svg('chevron-right') + '</button>' +
              '</div>' +
            '</div>' +
          '</div>';

        API.animateEnter(tableWrap);
        if (shouldScrollTop) {
          API.scrollWorkspaceTop();
        }

        document.getElementById('btn-post-prev').addEventListener('click', function () {
          if (postsQuery.page > 1) { postsQuery.page--; loadPostsTable(true); }
        });
        document.getElementById('btn-post-next').addEventListener('click', function () {
          if (postsQuery.page < (pageData.total_pages || 1)) { postsQuery.page++; loadPostsTable(true); }
        });

        // 快速切换置顶/轮播/推荐（走轻量 flags 接口，不回传正文 Markdown，避免大文章触发上游 WAF）
        tableWrap.querySelectorAll('[data-toggle]').forEach(function (btn) {
          btn.addEventListener('click', async function () {
            if (btn.disabled) return;
            var id = Number(btn.getAttribute('data-id'));
            var field = btn.getAttribute('data-toggle');
            var post = items.find(function (x) { return x.id === id; });
            if (!post) return;
            var nextVal = !Boolean(post[field]);
            var payload = {};
            payload[field] = nextVal;
            var origHTML = btn.innerHTML;
            btn.disabled = true;
            btn.classList.add('is-loading');
            btn.innerHTML = '<span class="spinner" aria-hidden="true" style="width:11px;height:11px;border-width:1.5px;"></span><span>处理中</span>';
            try {
              var res = await API.put('/api/posts/' + id + '/flags', payload);
              var updated = (res && res.post) || null;
              if (updated) {
                post.is_pinned = Boolean(updated.is_pinned);
                post.is_carousel = Boolean(updated.is_carousel);
                post.is_featured = Boolean(updated.is_featured);
              } else {
                post[field] = nextVal;
              }
              btn.innerHTML = origHTML;
              btn.classList.toggle('active', Boolean(post[field]));
              btn.disabled = false;
              btn.classList.remove('is-loading');
              API.toast((res && res.build && res.build.message) || '推荐位状态已更新', 'success');
            } catch (err) {
              btn.innerHTML = origHTML;
              btn.disabled = false;
              btn.classList.remove('is-loading');
              API.toast(err.message || '更新失败', 'error');
            }
          });
        });

        tableWrap.querySelectorAll('[data-del-post]').forEach(function (btn) {
          btn.addEventListener('click', async function () {
            var id = Number(btn.getAttribute('data-del-post'));
            var title = btn.getAttribute('data-title');
            var ok = await API.confirmDialog({
              title: '删除文章',
              message: '确认永久删除文章「' + title + '」吗？此操作不可恢复。',
              confirmText: '确认删除',
              danger: true
            });
            if (!ok) return;
            try {
              await API.del('/api/posts/' + id);
              API.toast('文章已删除', 'success');
              if (items.length === 1 && postsQuery.page > 1) {
                postsQuery.page -= 1;
              }
              loadPostsTable();
            } catch (err) {
              API.toast(err.message || '删除失败', 'error');
            }
          });
        });
      } catch (err) {
        if (seq !== loadSeq || !document.body.contains(tableWrap)) return;
        API.setContainerLoading(tableWrap, false);
        tableWrap.innerHTML = '<div class="card"><div class="empty-state">' + ICONS.svg('alert-triangle', 'icon-xl') + '<div>加载失败：' + esc(err.message) + '</div></div></div>';
      }
    }

    var searchTimer = null;
    qInput.addEventListener('input', function () {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(function () {
        postsQuery.q = qInput.value.trim();
        postsQuery.page = 1;
        loadPostsTable();
      }, 320);
    });
    statusSel.addEventListener('change', function (e) {
      postsQuery.status = e.target.value;
      postsQuery.page = 1;
      loadPostsTable();
    });
    catSel.addEventListener('change', function (e) {
      postsQuery.category_id = e.target.value;
      postsQuery.page = 1;
      loadPostsTable();
    });
    document.getElementById('btn-posts-new').addEventListener('click', function () { navigate('#posts/new'); });
    document.getElementById('btn-posts-import').addEventListener('click', function () {
      openImportMarkdownModal(function () { loadPostsTable(); });
    });

    await loadPostsTable();
  }

  /* ==================== 视图 3：独立页 ==================== */

  async function renderPagesView(ws) {
    var routeSeq = ws.dataset.routeSeq || '';
    var seq = ++pagesLoadSeq;
    if (ws.querySelector('.table-wrap, .empty-state')) {
      API.setContainerLoading(ws, true, '加载独立页列表...');
    } else {
      ws.innerHTML = '<div class="boot-loading" style="min-height:220px;"><span class="spinner"></span><span>加载独立页列表...</span></div>';
    }
    try {
      var res = await API.get('/api/pages');
      if (seq !== pagesLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      var items = res.items || [];
      var tableHTML = items.length === 0
        ? '<div class="empty-state">' + ICONS.svg('layers', 'icon-xl') + '<div class="empty-state-title">暂无独立页面</div><div>可创建关于页（about）或友链页（links，模板选择友链页）。</div></div>'
        : '<div class="table-wrap"><table class="table"><thead><tr><th>标题与路径</th><th>模板</th><th>导航展示</th><th>排序</th><th>状态</th><th style="text-align:right;">操作</th></tr></thead><tbody>' +
          items.map(function (p) {
            return '<tr>' +
              '<td><div style="font-weight:600;color:var(--text-primary);">' + esc(p.title) + '</div><div class="post-slug-sub">/' + esc(p.slug) + '/</div></td>' +
              '<td style="white-space:nowrap;"><span class="badge">' + (p.template === 'links' ? '友链页' : '普通页') + '</span></td>' +
              '<td style="white-space:nowrap;">' + (p.show_in_nav ? '<span class="badge badge-brand">显示</span>' : '<span style="color:var(--text-muted);">隐藏</span>') + '</td>' +
              '<td>' + (p.sort_order || 0) + '</td>' +
              '<td style="white-space:nowrap;"><span class="badge ' + (p.status === 'published' ? 'badge-success' : '') + '">' + (p.status === 'published' ? '已发布' : '草稿') + '</span></td>' +
              '<td style="text-align:right;white-space:nowrap;">' +
                '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-edit-page="' + p.id + '" title="编辑">' + ICONS.svg('edit-3') + '</button>' +
                '<a class="btn btn-ghost btn-icon btn-sm" href="' + API.apiURL('/preview/pages/' + p.id) + '" target="_blank" rel="noopener" title="草稿预览">' + ICONS.svg('eye') + '</a>' +
                '<button type="button" class="btn btn-danger btn-icon btn-sm" data-del-page="' + p.id + '" data-title="' + esc(p.title) + '" title="删除">' + ICONS.svg('trash-2') + '</button>' +
              '</td>' +
            '</tr>';
          }).join('') +
          '</tbody></table></div>';

      ws.innerHTML =
        '<div class="toolbar"><div class="form-hint" style="margin:0;">独立页挂载于根路径 /{slug}/，系统自动拦截 posts、archives、api 等保留路径。</div>' +
        '<button type="button" class="btn btn-primary" id="btn-new-page">' + ICONS.svg('plus') + '<span>新建独立页</span></button></div>' +
        '<div class="card">' + tableHTML + '</div>';
      API.setContainerLoading(ws, false);
      API.animateEnter(ws);

      document.getElementById('btn-new-page').addEventListener('click', function () { navigate('#pages/new'); });
      ws.querySelectorAll('[data-edit-page]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var id = Number(btn.getAttribute('data-edit-page'));
          if (id > 0) navigate('#pages/' + id);
        });
      });
      ws.querySelectorAll('[data-del-page]').forEach(function (btn) {
        btn.addEventListener('click', async function () {
          var id = Number(btn.getAttribute('data-del-page'));
          var title = btn.getAttribute('data-title');
          var ok = await API.confirmDialog({ title: '删除独立页', message: '确认删除独立页「' + title + '」吗？', confirmText: '删除', danger: true });
          if (!ok) return;
          try {
            await API.del('/api/pages/' + id);
            API.toast('独立页已删除', 'success');
            renderPagesView(ws);
          } catch (err) {
            API.toast(err.message || '删除失败', 'error');
          }
        });
      });
    } catch (err) {
      if (seq !== pagesLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      API.setContainerLoading(ws, false);
      ws.innerHTML = '<div class="card"><div class="empty-state">加载失败：' + esc(err.message) + '</div></div>';
    }
  }

  /* ==================== 视图 4：友链 ==================== */

  async function renderLinksView(ws) {
    var routeSeq = ws.dataset.routeSeq || '';
    var seq = ++linksLoadSeq;
    if (ws.querySelector('.table-wrap, .empty-state')) {
      API.setContainerLoading(ws, true, '加载友链列表...');
    } else {
      ws.innerHTML = '<div class="boot-loading" style="min-height:220px;"><span class="spinner"></span><span>加载友链列表...</span></div>';
    }
    try {
      var res = await API.get('/api/links');
      if (seq !== linksLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      var items = res.items || [];
      var tableHTML = items.length === 0
        ? '<div class="empty-state">' + ICONS.svg('globe', 'icon-xl') + '<div class="empty-state-title">暂无友情链接</div><div>添加友链后，将在模板为「友链页」的独立页面（如 /links/）中以清爽白卡网格展示。</div></div>'
        : '<div class="table-wrap"><table class="table"><thead><tr><th>站点</th><th>网址</th><th>排序</th><th>启用状态</th><th style="text-align:right;">操作</th></tr></thead><tbody>' +
          items.map(function (l) {
            var avatarSrc = API.safeURL(l.avatar, true);
            var safeLinkURL = API.safeURL(l.url, false);
            return '<tr>' +
              '<td><div style="display:flex;align-items:center;gap:10px;">' +
                (avatarSrc ? '<img src="' + esc(avatarSrc) + '" alt="" style="width:28px;height:28px;border-radius:50%;object-fit:cover;flex-shrink:0;">' : '') +
                '<div><div style="font-weight:600;color:var(--text-primary);">' + esc(l.name) + '</div><div style="font-size:12px;color:var(--text-muted);">' + esc(l.description) + '</div></div>' +
              '</div></td>' +
              '<td>' + (safeLinkURL ? '<a href="' + esc(safeLinkURL) + '" target="_blank" rel="noopener noreferrer">' + esc(safeLinkURL) + '</a>' : '<span>' + esc(l.url) + '</span>') + '</td>' +
              '<td>' + (l.sort_order || 0) + '</td>' +
              '<td style="white-space:nowrap;">' +
                '<label class="switch" title="' + (l.is_active ? '点击停用' : '点击启用') + '">' +
                  '<input id="lk-toggle-' + l.id + '" name="link_active_' + l.id + '" type="checkbox" data-toggle-link="' + l.id + '"' + (l.is_active ? ' checked' : '') + '>' +
                  '<span class="switch-slider"></span>' +
                '</label>' +
              '</td>' +
              '<td style="text-align:right;white-space:nowrap;">' +
                '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-edit-link="' + l.id + '" title="编辑">' + ICONS.svg('edit-3') + '</button>' +
                '<button type="button" class="btn btn-danger btn-icon btn-sm" data-del-link="' + l.id + '" data-name="' + esc(l.name) + '" title="删除">' + ICONS.svg('trash-2') + '</button>' +
              '</td>' +
            '</tr>';
          }).join('') +
          '</tbody></table></div>';

      ws.innerHTML =
        '<div class="toolbar"><div class="form-hint" style="margin:0;">所有友链仅在后台维护，变更后自动重建静态友链页。</div>' +
        '<button type="button" class="btn btn-primary" id="btn-new-link">' + ICONS.svg('plus') + '<span>添加友链</span></button></div>' +
        '<div class="card">' + tableHTML + '</div>';
      API.setContainerLoading(ws, false);
      API.animateEnter(ws);

      document.getElementById('btn-new-link').addEventListener('click', function () { openLinkModal(null, function () { renderLinksView(ws); }); });
      ws.querySelectorAll('[data-toggle-link]').forEach(function (cb) {
        cb.addEventListener('change', async function () {
          var id = Number(cb.getAttribute('data-toggle-link'));
          var found = items.find(function (x) { return x.id === id; });
          if (!found) return;
          cb.disabled = true;
          try {
            await API.put('/api/links/' + id, {
              name: found.name,
              url: found.url,
              avatar: found.avatar || '',
              description: found.description || '',
              sort_order: found.sort_order || 0,
              is_active: cb.checked
            });
            found.is_active = cb.checked;
            API.toast(cb.checked ? '已启用该友链' : '已停用该友链', 'success');
          } catch (err) {
            cb.checked = !cb.checked;
            API.toast(err.message || '切换状态失败', 'error');
          } finally {
            cb.disabled = false;
          }
        });
      });
      ws.querySelectorAll('[data-edit-link]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var id = Number(btn.getAttribute('data-edit-link'));
          var found = items.find(function (x) { return x.id === id; });
          if (found) openLinkModal(found, function () { renderLinksView(ws); });
        });
      });
      ws.querySelectorAll('[data-del-link]').forEach(function (btn) {
        btn.addEventListener('click', async function () {
          var id = Number(btn.getAttribute('data-del-link'));
          var name = btn.getAttribute('data-name');
          var ok = await API.confirmDialog({ title: '删除友链', message: '确认删除友链「' + name + '」吗？', confirmText: '删除', danger: true });
          if (!ok) return;
          try {
            await API.del('/api/links/' + id);
            API.toast('友链已删除', 'success');
            renderLinksView(ws);
          } catch (err) {
            API.toast(err.message || '删除失败', 'error');
          }
        });
      });
    } catch (err) {
      if (seq !== linksLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      API.setContainerLoading(ws, false);
      ws.innerHTML = '<div class="card"><div class="empty-state">加载失败：' + esc(err.message) + '</div></div>';
    }
  }

  function openLinkModal(link, onSaved) {
    var l = link || { id: 0, name: '', url: '', avatar: '', description: '', sort_order: 0, is_active: true };
    var ov = API.openModal({
      title: l.id ? '编辑友链' : '添加友链',
      body:
        '<div class="form-group"><label class="form-label" for="lk-name">站点名称</label><input id="lk-name" name="name" class="input" value="' + esc(l.name) + '" required></div>' +
        '<div class="form-group"><label class="form-label" for="lk-url">站点网址</label><input id="lk-url" name="url" type="url" class="input" value="' + esc(l.url) + '" placeholder="https://example.com" required></div>' +
        '<div class="form-group"><label class="form-label" for="lk-avatar">头像地址（可选）</label><input id="lk-avatar" name="avatar" class="input" value="' + esc(l.avatar) + '" placeholder="https://... 或 /uploads/..."></div>' +
        '<div class="form-group"><label class="form-label" for="lk-desc">一句话简介</label><input id="lk-desc" name="description" class="input" value="' + esc(l.description) + '"></div>' +
        '<div class="form-grid-2">' +
          '<div class="form-group"><label class="form-label" for="lk-sort">排序</label><input id="lk-sort" name="sort_order" type="number" class="input" value="' + (l.sort_order || 0) + '"></div>' +
          '<div class="form-group" style="display:flex;align-items:flex-end;"><div class="switch-row" style="width:100%;"><label class="switch-label" for="lk-active">启用展示</label><label class="switch"><input id="lk-active" name="is_active" type="checkbox"' + (l.is_active ? ' checked' : '') + '><span class="switch-slider"></span></label></div></div>' +
        '</div>' +
        '<div id="lk-err" class="form-error" hidden></div>',
      footer:
        '<button type="button" class="btn" data-modal-close>取消</button>' +
        '<button type="button" class="btn btn-primary" id="btn-lk-save">保存</button>'
    });
    if (!ov) return;

    var saveBtn = ov.querySelector('#btn-lk-save');
    var errEl = ov.querySelector('#lk-err');
    saveBtn.addEventListener('click', async function () {
      errEl.hidden = true;
      var payload = {
        name: ov.querySelector('#lk-name').value.trim(),
        url: ov.querySelector('#lk-url').value.trim(),
        avatar: ov.querySelector('#lk-avatar').value.trim(),
        description: ov.querySelector('#lk-desc').value.trim(),
        sort_order: Number(ov.querySelector('#lk-sort').value || 0),
        is_active: ov.querySelector('#lk-active').checked
      };
      if (!payload.name || !payload.url) {
        errEl.textContent = '请填写站点名称与合法网址';
        errEl.hidden = false;
        return;
      }
      API.setButtonLoading(saveBtn, true, '保存中...');
      try {
        if (l.id) await API.put('/api/links/' + l.id, payload);
        else await API.post('/api/links', payload);
        API.closeModal();
        API.toast('友链已保存', 'success');
        onSaved();
      } catch (err) {
        errEl.textContent = err.message || '保存失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(saveBtn, false);
      }
    });
  }

  /* ==================== 视图 4：分类标签（Tabs 页签合并视图） ==================== */

  var taxonomiesTab = 'categories';

  function renderTaxonomiesView(ws, forcedTab) {
    if (forcedTab === 'categories' || forcedTab === 'tags') {
      taxonomiesTab = forcedTab;
    }

    ws.innerHTML =
      '<div class="tabs" id="taxonomies-tabs">' +
        '<button type="button" class="tab-btn' + (taxonomiesTab === 'categories' ? ' active' : '') + '" data-tax-tab="categories">分类管理</button>' +
        '<button type="button" class="tab-btn' + (taxonomiesTab === 'tags' ? ' active' : '') + '" data-tax-tab="tags">标签管理</button>' +
      '</div>' +
      '<div id="taxonomies-panel" class="async-panel"></div>';

    API.animateEnter(ws);
    var panel = document.getElementById('taxonomies-panel');
    function loadActiveTab() {
      if (taxonomiesTab === 'tags') {
        renderTagsPanel(panel);
      } else {
        renderCategoriesPanel(panel);
      }
    }

    ws.querySelectorAll('[data-tax-tab]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var next = btn.getAttribute('data-tax-tab');
        if (next === taxonomiesTab) return;
        taxonomiesTab = next;
        ws.querySelectorAll('[data-tax-tab]').forEach(function (b) {
          b.classList.toggle('active', b === btn);
        });
        loadActiveTab();
      });
    });

    loadActiveTab();
  }

  function buildCategoryOptionHTML(cats, selectedID, emptyLabel) {
    var html = '<option value="">' + esc(emptyLabel || '未分类') + '</option>';
    (cats || []).forEach(function (c) {
      var isChild = Boolean(c.parent_id && Number(c.parent_id) > 0);
      var prefix = isChild ? '\u00A0\u00A0\u2514 ' : '';
      var sel = selectedID && String(selectedID) === String(c.id) ? ' selected' : '';
      html += '<option value="' + c.id + '"' + sel + '>' + esc(prefix + c.name) + '</option>';
    });
    return html;
  }

  async function renderCategoriesPanel(container) {
    var seq = ++taxPanelLoadSeq;
    API.setContainerLoading(container, true, '加载分类列表...');
    try {
      var res = await API.get('/api/categories');
      if (seq !== taxPanelLoadSeq || !document.body.contains(container)) return;
      var cats = res.items || [];

      var catRows = cats.length === 0
        ? '<div class="empty-state">' + ICONS.svg('folder', 'icon-xl') + '<div class="empty-state-title">暂无分类</div><div>点击右上角新增一级分类或二级子分类，用于组织文章与生成聚合页。</div></div>'
        : '<div class="table-wrap"><table class="table"><thead><tr><th>名称与 Slug</th><th>描述</th><th>已发布文章</th><th>排序</th><th style="text-align:right;">操作</th></tr></thead><tbody>' +
          cats.map(function (c) {
            var isChild = Boolean(c.parent_id && Number(c.parent_id) > 0);
            var childCount = Number(c.child_count || 0);
            var directCount = c.direct_post_count != null ? Number(c.direct_post_count) : Number(c.post_count || 0);
            var totalCount = Number(c.post_count || 0);

            var nameCell = isChild
              ? '<div class="cat-name-cell cat-name-child">' +
                  '<span class="cat-tree-branch" aria-hidden="true">' + ICONS.svg('corner-down-right') + '</span>' +
                  '<div>' +
                    '<div class="cat-name-main">' + esc(c.name) + '<span class="badge">二级</span></div>' +
                    '<div class="post-slug-sub">/categories/' + esc(c.slug) + '/</div>' +
                  '</div>' +
                '</div>'
              : '<div class="cat-name-cell">' +
                  '<span class="cat-folder-ico" aria-hidden="true">' + ICONS.svg('folder') + '</span>' +
                  '<div>' +
                    '<div class="cat-name-main">' + esc(c.name) +
                      (childCount > 0 ? '<span class="cat-sub-meta">含 ' + childCount + ' 个子分类</span>' : '') +
                    '</div>' +
                    '<div class="post-slug-sub">/categories/' + esc(c.slug) + '/</div>' +
                  '</div>' +
                '</div>';

            var countCell = '<span class="badge">' + totalCount + ' 篇</span>';
            if (!isChild && childCount > 0 && directCount !== totalCount) {
              countCell += '<div class="cat-count-sub">直属 ' + directCount + ' 篇</div>';
            }

            var addSubBtn = !isChild
              ? '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-add-subcat="' + c.id + '" title="添加子分类">' + ICONS.svg('folder-plus') + '</button>'
              : '';

            return '<tr class="' + (isChild ? 'cat-child-row' : 'cat-root-row') + '">' +
              '<td>' + nameCell + '</td>' +
              '<td style="color:var(--text-muted);font-size:13px;">' + esc(c.description || '-') + '</td>' +
              '<td style="white-space:nowrap;">' + countCell + '</td>' +
              '<td>' + (c.sort_order || 0) + '</td>' +
              '<td style="text-align:right;white-space:nowrap;">' +
                addSubBtn +
                '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-edit-cat="' + c.id + '" title="编辑">' + ICONS.svg('edit-3') + '</button>' +
                '<button type="button" class="btn btn-danger btn-icon btn-sm" data-del-cat="' + c.id + '" data-name="' + esc(c.name) + '" data-child-count="' + childCount + '" title="删除">' + ICONS.svg('trash-2') + '</button>' +
              '</td></tr>';
          }).join('') + '</tbody></table></div>';

      API.setContainerLoading(container, false);
      container.innerHTML =
        '<div class="toolbar"><div class="form-hint" style="margin:0;">支持一级分类与二级子分类，父分类自动聚合全部子分类文章；同级内排序值越小越靠前。</div>' +
        '<button type="button" class="btn btn-primary" id="btn-new-cat">' + ICONS.svg('plus') + '<span>新增分类</span></button></div>' +
        '<div class="card">' + catRows + '</div>';
      API.animateEnter(container);

      document.getElementById('btn-new-cat').addEventListener('click', function () {
        openCategoryModal(null, cats, function () { renderCategoriesPanel(container); });
      });
      container.querySelectorAll('[data-add-subcat]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var pid = Number(btn.getAttribute('data-add-subcat'));
          openCategoryModal(null, cats, function () { renderCategoriesPanel(container); }, pid);
        });
      });
      container.querySelectorAll('[data-edit-cat]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var c = cats.find(function (x) { return x.id === Number(btn.getAttribute('data-edit-cat')); });
          if (c) openCategoryModal(c, cats, function () { renderCategoriesPanel(container); });
        });
      });
      container.querySelectorAll('[data-del-cat]').forEach(function (btn) {
        btn.addEventListener('click', async function () {
          var id = Number(btn.getAttribute('data-del-cat'));
          var name = btn.getAttribute('data-name');
          var childCnt = Number(btn.getAttribute('data-child-count') || 0);
          var msg = childCnt > 0
            ? '删除一级分类「' + name + '」后，其下 ' + childCnt + ' 个子分类将自动提升为一级分类，直属文章变为未分类状态，是否继续？'
            : '删除分类「' + name + '」后，其下文章将变为未分类状态，是否继续？';
          var ok = await API.confirmDialog({ title: '删除分类', message: msg, confirmText: '删除', danger: true });
          if (!ok) return;
          try {
            await API.del('/api/categories/' + id);
            API.toast('分类已删除', 'success');
            renderCategoriesPanel(container);
          } catch (err) {
            API.toast(err.message || '删除失败', 'error');
          }
        });
      });
    } catch (err) {
      if (seq !== taxPanelLoadSeq || !document.body.contains(container)) return;
      API.setContainerLoading(container, false);
      container.innerHTML = '<div class="card"><div class="empty-state">加载失败：' + esc(err.message) + '</div></div>';
    }
  }

  async function renderTagsPanel(container) {
    var seq = ++taxPanelLoadSeq;
    API.setContainerLoading(container, true, '加载标签列表...');
    try {
      var res = await API.get('/api/tags');
      if (seq !== taxPanelLoadSeq || !document.body.contains(container)) return;
      var tags = res.items || [];

      var tagRows = tags.length === 0
        ? '<div class="empty-state">' + ICONS.svg('tag', 'icon-xl') + '<div class="empty-state-title">暂无标签</div><div>可在写文章时直接创建标签，或点击右上角预先维护常用标签。</div></div>'
        : '<div class="table-wrap"><table class="table"><thead><tr><th>名称与 Slug</th><th>已发布文章</th><th style="text-align:right;">操作</th></tr></thead><tbody>' +
          tags.map(function (t) {
            return '<tr>' +
              '<td><div style="font-weight:600;color:var(--text-primary);">' + esc(t.name) + '</div><div class="post-slug-sub">/tags/' + esc(t.slug) + '/</div></td>' +
              '<td style="white-space:nowrap;"><span class="badge">' + (t.post_count || 0) + ' 篇</span></td>' +
              '<td style="text-align:right;white-space:nowrap;">' +
                '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-edit-tag="' + t.id + '" title="编辑">' + ICONS.svg('edit-3') + '</button>' +
                '<button type="button" class="btn btn-danger btn-icon btn-sm" data-del-tag="' + t.id + '" data-name="' + esc(t.name) + '" title="删除">' + ICONS.svg('trash-2') + '</button>' +
              '</td></tr>';
          }).join('') + '</tbody></table></div>';

      API.setContainerLoading(container, false);
      container.innerHTML =
        '<div class="toolbar"><div class="form-hint" style="margin:0;">关联文章达到站点阈值后标签页自动放行搜索引擎收录。</div>' +
        '<div class="toolbar-group">' +
          '<button type="button" class="btn" id="btn-clean-tags">清理未关联标签</button>' +
          '<button type="button" class="btn btn-primary" id="btn-new-tag">' + ICONS.svg('plus') + '<span>新增标签</span></button>' +
        '</div></div>' +
        '<div class="card">' + tagRows + '</div>';
      API.animateEnter(container);

      document.getElementById('btn-new-tag').addEventListener('click', function () { openTagModal(null, function () { renderTagsPanel(container); }); });
      document.getElementById('btn-clean-tags').addEventListener('click', async function () {
        var ok = await API.confirmDialog({ title: '清理孤立标签', message: '将删除所有未关联任何文章（含草稿）的空标签，是否继续？', confirmText: '清理' });
        if (!ok) return;
        try {
          var cleanRes = await API.post('/api/tags/clean', {});
          API.toast('已清理 ' + (cleanRes.deleted || 0) + ' 个未关联标签', 'success');
          renderTagsPanel(container);
        } catch (err) {
          API.toast(err.message || '清理失败', 'error');
        }
      });
      container.querySelectorAll('[data-edit-tag]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var t = tags.find(function (x) { return x.id === Number(btn.getAttribute('data-edit-tag')); });
          if (t) openTagModal(t, function () { renderTagsPanel(container); });
        });
      });
      container.querySelectorAll('[data-del-tag]').forEach(function (btn) {
        btn.addEventListener('click', async function () {
          var id = Number(btn.getAttribute('data-del-tag'));
          var name = btn.getAttribute('data-name');
          var ok = await API.confirmDialog({ title: '删除标签', message: '确认删除标签「' + name + '」吗？', confirmText: '删除', danger: true });
          if (!ok) return;
          try {
            await API.del('/api/tags/' + id);
            API.toast('标签已删除', 'success');
            renderTagsPanel(container);
          } catch (err) {
            API.toast(err.message || '删除失败', 'error');
          }
        });
      });
    } catch (err) {
      if (seq !== taxPanelLoadSeq || !document.body.contains(container)) return;
      API.setContainerLoading(container, false);
      container.innerHTML = '<div class="card"><div class="empty-state">加载失败：' + esc(err.message) + '</div></div>';
    }
  }

  function openCategoryModal(cat, allCats, onSaved, presetParentID) {
    var c = cat || { id: 0, parent_id: presetParentID || null, name: '', slug: '', description: '', sort_order: 0, child_count: 0 };
    var currentParentID = c.parent_id ? Number(c.parent_id) : (presetParentID ? Number(presetParentID) : 0);
    var hasChildren = Boolean(c.id && Number(c.child_count || 0) > 0);
    var rootCandidates = (allCats || []).filter(function (item) {
      return !item.parent_id && item.id !== c.id;
    });
    var parentOptions = '<option value="">无（作为一级分类）</option>' + rootCandidates.map(function (item) {
      var sel = currentParentID && currentParentID === Number(item.id) ? ' selected' : '';
      return '<option value="' + item.id + '"' + sel + '>' + esc(item.name) + '</option>';
    }).join('');

    var ov = API.openModal({
      title: c.id ? '编辑分类' : (currentParentID ? '新增二级子分类' : '新增分类'),
      body:
        '<div class="form-group">' +
          '<label class="form-label" for="cat-parent">所属父分类</label>' +
          '<select id="cat-parent" name="parent_id" class="select"' + (hasChildren ? ' disabled' : '') + '>' + parentOptions + '</select>' +
          (hasChildren
            ? '<div class="form-hint">该分类下已有子分类，移出子分类后方可调整为二级分类</div>'
            : '<div class="form-hint">选择一级分类即可设为二级子分类；留空则作为一级分类</div>') +
        '</div>' +
        '<div class="form-group"><label class="form-label" for="cat-name">分类名称</label><input id="cat-name" name="name" class="input" value="' + esc(c.name) + '"></div>' +
        '<div class="form-group"><label class="form-label" for="cat-slug">Slug</label><input id="cat-slug" name="slug" class="input" value="' + esc(c.slug) + '" placeholder="例如 backend"></div>' +
        '<div class="form-group"><label class="form-label" for="cat-desc">描述（用于分类页 SEO）</label><textarea id="cat-desc" name="description" class="textarea" rows="3">' + esc(c.description) + '</textarea></div>' +
        '<div class="form-group"><label class="form-label" for="cat-sort">排序值</label><input id="cat-sort" name="sort_order" type="number" class="input" value="' + (c.sort_order || 0) + '"></div>' +
        '<div id="cat-err" class="form-error" hidden></div>',
      footer: '<button type="button" class="btn" data-modal-close>取消</button><button type="button" class="btn btn-primary" id="btn-cat-save">保存</button>'
    });
    if (!ov) return;
    var saveBtn = ov.querySelector('#btn-cat-save');
    var errEl = ov.querySelector('#cat-err');
    var parentEl = ov.querySelector('#cat-parent');
    saveBtn.addEventListener('click', async function () {
      errEl.hidden = true;
      var parentVal = parentEl && !parentEl.disabled ? String(parentEl.value || '').trim() : '';
      var payload = {
        parent_id: parentVal ? Number(parentVal) : null,
        name: ov.querySelector('#cat-name').value.trim(),
        slug: ov.querySelector('#cat-slug').value.trim(),
        description: ov.querySelector('#cat-desc').value.trim(),
        sort_order: Number(ov.querySelector('#cat-sort').value || 0)
      };
      API.setButtonLoading(saveBtn, true, '保存中...');
      try {
        if (c.id) await API.put('/api/categories/' + c.id, payload);
        else await API.post('/api/categories', payload);
        API.closeModal();
        API.toast('分类已保存', 'success');
        onSaved();
      } catch (err) {
        errEl.textContent = err.message || '保存失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(saveBtn, false);
      }
    });
  }

  function openTagModal(tag, onSaved) {
    var t = tag || { id: 0, name: '', slug: '' };
    var ov = API.openModal({
      title: t.id ? '编辑标签' : '新增标签',
      body:
        '<div class="form-group"><label class="form-label" for="tg-name">标签名称</label><input id="tg-name" name="name" class="input" value="' + esc(t.name) + '"></div>' +
        '<div class="form-group"><label class="form-label" for="tg-slug">Slug</label><input id="tg-slug" name="slug" class="input" value="' + esc(t.slug) + '" placeholder="例如 golang"></div>' +
        '<div id="tg-err" class="form-error" hidden></div>',
      footer: '<button type="button" class="btn" data-modal-close>取消</button><button type="button" class="btn btn-primary" id="btn-tg-save">保存</button>'
    });
    if (!ov) return;
    var saveBtn = ov.querySelector('#btn-tg-save');
    var errEl = ov.querySelector('#tg-err');
    saveBtn.addEventListener('click', async function () {
      errEl.hidden = true;
      var payload = { name: ov.querySelector('#tg-name').value.trim(), slug: ov.querySelector('#tg-slug').value.trim() };
      API.setButtonLoading(saveBtn, true, '保存中...');
      try {
        if (t.id) await API.put('/api/tags/' + t.id, payload);
        else await API.post('/api/tags', payload);
        API.closeModal();
        API.toast('标签已保存', 'success');
        onSaved();
      } catch (err) {
        errEl.textContent = err.message || '保存失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(saveBtn, false);
      }
    });
  }

  /* ==================== 视图 5：媒体库 ==================== */

  var mediaPage = 1;
  var mediaTypeFilter = '';
  var mediaSearchQuery = '';

  async function renderMediaLibrary(ws) {
    var filterTabs = [
      { key: '', label: '全部' },
      { key: 'image', label: '图片' },
      { key: 'archive', label: '压缩包' },
      { key: 'package', label: '软件包' },
      { key: 'video', label: '视频' },
      { key: 'audio', label: '音频' },
      { key: 'document', label: '文档' },
      { key: 'other', label: '其他' }
    ];
    var tabsHTML = filterTabs.map(function (t) {
      var active = mediaTypeFilter === t.key;
      return '<button type="button" class="tab-btn' + (active ? ' active' : '') + '" role="tab" aria-selected="' + (active ? 'true' : 'false') + '" data-media-type="' + t.key + '">' + esc(t.label) + '</button>';
    }).join('');

    ws.innerHTML =
      '<div class="upload-dropzone" id="media-dropzone">' +
        ICONS.svg('upload', 'icon-lg') +
        '<div style="font-weight:500;color:var(--text-primary);margin-top:6px;">点击选择或拖拽文件至此处上传</div>' +
        '<div class="form-hint">支持压缩包（ZIP/RAR/7Z/TAR）、软件包（APK/EXE/DMG/DEB 等）、视频、音频、图片（自动转为轻量 WebP）及文档，单文件上限 ' + API.getMaxUploadMB() + ' MB（禁止 SVG/HTML/脚本）</div>' +
        '<input type="file" id="media-file-input" multiple hidden>' +
      '</div>' +
      '<div class="upload-progress-box" id="media-upload-progress" hidden>' +
        '<div class="upload-progress-head">' +
          '<span class="upload-progress-name" id="media-progress-name" role="status" aria-live="polite">准备上传...</span>' +
          '<span class="upload-progress-stats" id="media-progress-stats">0%</span>' +
        '</div>' +
        '<progress class="z-progress" id="media-progress-bar" max="100" value="0" aria-label="媒体上传进度"></progress>' +
      '</div>' +
      '<div class="media-filter-bar">' +
        '<div class="tabs" role="tablist" aria-label="媒体资源分类筛选">' + tabsHTML + '</div>' +
        '<input type="search" id="media-search-input" class="input media-search-input" placeholder="按文件名搜索..." value="' + esc(mediaSearchQuery) + '">' +
      '</div>' +
      '<div id="media-list-wrap" class="async-panel"><div class="boot-loading" style="min-height:200px;"><span class="spinner"></span><span>加载媒体资源...</span></div></div>';

    API.animateEnter(ws);
    var dropzone = document.getElementById('media-dropzone');
    var fileInput = document.getElementById('media-file-input');
    var wrap = document.getElementById('media-list-wrap');
    var progressBox = document.getElementById('media-upload-progress');
    var progressName = document.getElementById('media-progress-name');
    var progressStats = document.getElementById('media-progress-stats');
    var progressBar = document.getElementById('media-progress-bar');
    var searchInput = document.getElementById('media-search-input');
    var mediaUploading = false;

    async function handleFiles(fileList) {
      var files = Array.prototype.slice.call(fileList || []);
      if (files.length === 0 || mediaUploading) return;
      mediaUploading = true;
      progressBox.hidden = false;
      var okCount = 0;

      for (var i = 0; i < files.length; i++) {
        var f = files[i];
        if (!document.body.contains(progressBox)) break;
        progressName.textContent = '正在上传（' + (i + 1) + '/' + files.length + '）：' + f.name;
        progressStats.textContent = '0%';
        progressBar.max = 100;
        progressBar.value = 0;
        try {
          await API.uploadMediaFile(f, '', function (p) {
            if (!document.body.contains(progressBox)) return;
            if (p.processing) {
              progressBar.removeAttribute('value');
              progressStats.textContent = API.formatBytes(p.total) + ' · 服务端校验与存储中...';
            } else if (p.determinate) {
              progressBar.max = 100;
              progressBar.value = p.percent;
              progressStats.textContent = API.formatBytes(p.loaded) + ' / ' + API.formatBytes(p.total) + ' (' + p.percent + '%)';
            } else {
              progressBar.removeAttribute('value');
              progressStats.textContent = API.formatBytes(p.loaded);
            }
          });
          okCount++;
        } catch (err) {
          API.toast(f.name + '：' + (err.message || '上传失败'), 'error');
        }
      }

      mediaUploading = false;
      if (document.body.contains(progressBox)) {
        progressBox.hidden = true;
      }
      if (okCount > 0) {
        API.toast('已成功上传 ' + okCount + ' 个文件', 'success');
        mediaPage = 1;
        loadGrid();
      }
    }

    dropzone.addEventListener('click', function () { fileInput.click(); });
    fileInput.addEventListener('change', function () {
      handleFiles(fileInput.files);
      fileInput.value = '';
    });
    dropzone.addEventListener('dragover', function (e) { e.preventDefault(); dropzone.classList.add('drag-over'); });
    dropzone.addEventListener('dragleave', function () { dropzone.classList.remove('drag-over'); });
    dropzone.addEventListener('drop', function (e) {
      e.preventDefault();
      dropzone.classList.remove('drag-over');
      handleFiles(e.dataTransfer && e.dataTransfer.files);
    });

    ws.querySelectorAll('[data-media-type]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        mediaTypeFilter = btn.getAttribute('data-media-type') || '';
        ws.querySelectorAll('[data-media-type]').forEach(function (b) {
          var active = b === btn;
          b.classList.toggle('active', active);
          b.setAttribute('aria-selected', active ? 'true' : 'false');
        });
        mediaPage = 1;
        loadGrid();
      });
    });

    var searchTimer = null;
    searchInput.addEventListener('input', function () {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(function () {
        mediaSearchQuery = searchInput.value.trim();
        mediaPage = 1;
        loadGrid();
      }, 250);
    });

    var mediaLoadSeq = 0;

    async function loadGrid(shouldScrollTop) {
      var seq = ++mediaLoadSeq;
      API.setContainerLoading(wrap, true, '加载媒体资源...');
      try {
        var qs = '/api/media?page=' + mediaPage + '&page_size=24';
        if (mediaTypeFilter) qs += '&type=' + encodeURIComponent(mediaTypeFilter);
        if (mediaSearchQuery) qs += '&q=' + encodeURIComponent(mediaSearchQuery);
        var res = await API.get(qs);
        if (seq !== mediaLoadSeq || !document.body.contains(wrap)) return;
        API.setContainerLoading(wrap, false);
        if (res.page) {
          mediaPage = Math.max(1, Number(res.page) || 1);
        }
        var items = res.items || [];
        if (items.length === 0) {
          var emptyTitle = (mediaTypeFilter || mediaSearchQuery) ? '未找到匹配的媒体资源' : '媒体库为空';
          wrap.innerHTML = '<div class="card"><div class="empty-state">' + ICONS.svg('folder', 'icon-xl') + '<div class="empty-state-title">' + emptyTitle + '</div><div>支持上传图片、视频、压缩包、APK/安装包、文档等多种资源并在文章正文插入复用。</div></div></div>';
          API.animateEnter(wrap);
          return;
        }
        wrap.innerHTML =
          '<div class="media-grid">' +
          items.map(function (m) {
            var mdText = API.buildMediaInsertMarkdown(m);
            var dlHref = m.url && m.url.indexOf('/uploads/') === 0
              ? esc(m.url) + (m.url.indexOf('?') === -1 ? '?download=1' : '&download=1')
              : esc(m.url);
            return '<div class="media-card">' +
              API.renderMediaThumbHTML(m, 'card') +
              '<div class="media-body">' +
                '<div class="media-name" title="' + esc(m.filename) + '">' + esc(m.filename) + '</div>' +
                '<div class="media-meta">' + esc(API.formatMediaMeta(m)) + '</div>' +
                '<div class="media-actions">' +
                  '<button type="button" class="btn btn-sm" data-copy-md="' + esc(mdText) + '">' + ICONS.svg('copy') + '<span>MD</span></button>' +
                  '<button type="button" class="btn btn-sm btn-ghost" data-copy-url="' + esc(m.url) + '">链接</button>' +
                  '<a class="btn btn-sm btn-ghost btn-icon" href="' + dlHref + '" download="' + esc(m.filename) + '" title="下载文件" aria-label="下载 ' + esc(m.filename) + '">' + ICONS.svg('download') + '</a>' +
                  '<button type="button" class="btn btn-danger btn-icon btn-sm" data-del-media="' + m.id + '" data-name="' + esc(m.filename) + '" title="删除">' + ICONS.svg('trash-2') + '</button>' +
                '</div>' +
              '</div>' +
            '</div>';
          }).join('') +
          '</div>' +
          '<div class="card" style="margin-top:16px;"><div class="pagination" style="border-top:none;">' +
            '<span>共 ' + (res.total || 0) + ' 项资源</span>' +
            '<div class="toolbar-group">' +
              '<button type="button" class="btn btn-sm" id="btn-m-prev" ' + (mediaPage <= 1 ? 'disabled' : '') + '>上一页</button>' +
              '<span>第 ' + (res.page || 1) + ' / ' + Math.max(1, res.total_pages || 1) + ' 页</span>' +
              '<button type="button" class="btn btn-sm" id="btn-m-next" ' + (mediaPage >= (res.total_pages || 1) ? 'disabled' : '') + '>下一页</button>' +
            '</div>' +
          '</div></div>';

        API.animateEnter(wrap);
        if (shouldScrollTop) {
          API.scrollWorkspaceTop();
        }

        wrap.querySelectorAll('[data-copy-md]').forEach(function (b) {
          b.addEventListener('click', function () { API.copyText(b.getAttribute('data-copy-md'), '已复制 Markdown 引用语法'); });
        });
        wrap.querySelectorAll('[data-copy-url]').forEach(function (b) {
          b.addEventListener('click', function () { API.copyText(b.getAttribute('data-copy-url'), '已复制资源路径'); });
        });
        wrap.querySelectorAll('[data-del-media]').forEach(function (b) {
          b.addEventListener('click', async function () {
            var id = Number(b.getAttribute('data-del-media'));
            var name = b.getAttribute('data-name');
            var ok = await API.confirmDialog({ title: '删除媒体资源', message: '确认删除「' + name + '」吗？若仍被文章或独立页引用将被系统安全拦截。', confirmText: '删除', danger: true });
            if (!ok) return;
            try {
              await API.del('/api/media/' + id);
              API.toast('资源已删除', 'success');
              if (items.length === 1 && mediaPage > 1) {
                mediaPage -= 1;
              }
              loadGrid(false);
            } catch (err) {
              API.toast(err.message || '删除失败', 'error');
            }
          });
        });
        document.getElementById('btn-m-prev').addEventListener('click', function () {
          if (mediaPage > 1) {
            mediaPage--;
            loadGrid(true);
          }
        });
        document.getElementById('btn-m-next').addEventListener('click', function () {
          if (mediaPage < (res.total_pages || 1)) {
            mediaPage++;
            loadGrid(true);
          }
        });
      } catch (err) {
        if (seq !== mediaLoadSeq || !document.body.contains(wrap)) return;
        API.setContainerLoading(wrap, false);
        wrap.innerHTML = '<div class="card"><div class="empty-state">加载失败：' + esc(err.message) + '</div></div>';
      }
    }

    loadGrid(false);
  }

  /* ==================== 视图 6：站点设置（4 标签页） ==================== */

  var settingsTab = 'site';

  async function renderSettings(ws) {
    var routeSeq = ws.dataset.routeSeq || '';
    var seq = ++settingsLoadSeq;
    if (ws.querySelector('#settings-form')) {
      API.setContainerLoading(ws, true, '加载站点设置...');
    } else {
      ws.innerHTML = '<div class="boot-loading" style="min-height:240px;"><span class="spinner"></span><span>加载站点设置...</span></div>';
    }
    try {
      var data = await API.get('/api/settings');
      if (seq !== settingsLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      if (data.theme_palette) {
        applyAdminThemePalette(data.theme_palette);
      }
      var cfg = data.site || {};
      var ai = data.ai || {};
      var sys = data.system || {};
      var sameAs = Array.isArray(cfg.author_same_as) ? cfg.author_same_as.slice() : [];
      var commentObj = {};
      try { commentObj = JSON.parse(cfg.comment_config_json || '{}') || {}; } catch (_) {}

      var trustedProxiesList = Array.isArray(sys.trusted_proxies) ? sys.trusted_proxies : [];
      var envTrustedProxiesList = Array.isArray(sys.env_trusted_proxies) ? sys.env_trusted_proxies : trustedProxiesList;
      var trustedProxiesText = String(sys.trusted_proxies_text || trustedProxiesList.join(', ') || '127.0.0.1/32, ::1/128').trim();
      var envTrustedBaselineText = envTrustedProxiesList.join(', ') || '127.0.0.1/32, ::1/128';
      var trustedProxiesSource = String(sys.trusted_proxies_source || 'default');
      var TRUSTED_PRESET_LOCAL = '127.0.0.1/32, ::1/128';
      var TRUSTED_PRESET_PRIVATE = '127.0.0.1/32, ::1/128, 172.16.0.0/12, 192.168.0.0/16';
      var TRUSTED_PRESET_CDN_IPV4 = '127.0.0.1/32, ::1/128, 172.16.0.0/12, 192.168.0.0/16, 0.0.0.0/0';
      var TRUSTED_PRESET_ALL = '0.0.0.0/0, ::/0';
      var trustedProxyPresets = [TRUSTED_PRESET_LOCAL, TRUSTED_PRESET_PRIVATE, TRUSTED_PRESET_CDN_IPV4, TRUSTED_PRESET_ALL];
      var trustedProxiesMode = trustedProxyPresets.indexOf(trustedProxiesText) >= 0 ? trustedProxiesText : 'custom';

      var realIPHeaderVal = String(sys.real_ip_header || cfg.real_ip_header || 'X-Forwarded-For').trim() || 'X-Forwarded-For';
      var realIPHeaderSource = String(sys.real_ip_header_source || 'default');
      var realIPHeaderLocked = realIPHeaderSource === 'env';
      var realIPPresets = ['X-Forwarded-For', 'X-Real-IP', 'CF-Connecting-IP', 'EO-Connecting-IP'];
      var realIPMode = realIPPresets.indexOf(realIPHeaderVal) >= 0 ? realIPHeaderVal : 'custom';
      var curReqIP = String(sys.current_request_ip || '-');
      var directRemoteIP = String(sys.direct_remote_ip || '-');
      var directRemoteTrusted = Boolean(sys.direct_remote_trusted);

      var curThemeColor = HEX_COLOR_RE.test(String(cfg.theme_color || '').trim())
        ? String(cfg.theme_color).trim().toLowerCase()
        : DEFAULT_THEME_COLOR;
      var curLoadingAnim = String(cfg.loading_animation || 'concise').trim() || 'concise';
      var presetSwatchesHTML = PRESET_THEME_COLORS.map(function (item) {
        var activeCls = curThemeColor === item.hex ? ' active' : '';
        return '<button type="button" class="color-swatch-btn' + activeCls + '" data-preset-color="' + item.hex + '" title="' + esc(item.label) + ' ' + item.hex + '">' +
          '<span class="color-swatch-dot" style="background:' + item.hex + ';"></span>' +
          '<span>' + esc(item.label) + '</span>' +
        '</button>';
      }).join('');

      function sourceBadge(src) {
        if (src === 'env') return '<span class="badge badge-brand">来自环境变量（优先）</span>';
        if (src === 'db') return '<span class="badge badge-success">来自后台配置</span>';
        if (src === 'default') return '<span class="badge">系统默认</span>';
        return '<span class="badge">未配置</span>';
      }

      function trustedProxySourceBadge(src) {
        if (src === 'db') return '<span class="badge badge-success">来自后台配置</span>';
        if (src === 'env') return '<span class="badge badge-brand">来自环境变量</span>';
        return '<span class="badge">系统默认</span>';
      }

      function hasWildcardProxyText(raw) {
        var parts = String(raw || '').split(/[,;\r\n]+/).map(function (s) { return s.trim(); }).filter(Boolean);
        return parts.indexOf('0.0.0.0/0') >= 0 || parts.indexOf('::/0') >= 0;
      }

      function hasAnyIPv4Text(raw) {
        var parts = String(raw || '').split(/[,;\r\n]+/).map(function (s) { return s.trim(); }).filter(Boolean);
        return parts.indexOf('0.0.0.0/0') >= 0;
      }

      var commentProviderVal = String(cfg.comment_provider || 'builtin').trim() || 'builtin';
      var commentModerationVal = Boolean(cfg.comment_moderation);
      var userRegEnabledVal = cfg.user_registration_enabled !== false;
      var smtpConfigured = data.smtp_configured;

      ws.innerHTML =
        '<div class="tabs">' +
          '<button type="button" class="tab-btn' + (settingsTab === 'site' ? ' active' : '') + '" data-stab="site">站点基础</button>' +
          '<button type="button" class="tab-btn' + (settingsTab === 'author' ? ' active' : '') + '" data-stab="author">博主资料</button>' +
          '<button type="button" class="tab-btn' + (settingsTab === 'seo' ? ' active' : '') + '" data-stab="seo">阅读、SEO 与 AI</button>' +
          '<button type="button" class="tab-btn' + (settingsTab === 'comments' ? ' active' : '') + '" data-stab="comments">评论与交互</button>' +
          '<button type="button" class="tab-btn' + (settingsTab === 'system' ? ' active' : '') + '" data-stab="system">系统设置</button>' +
          '<button type="button" class="tab-btn' + (settingsTab === 'redirects' ? ' active' : '') + '" data-stab="redirects">重定向管理</button>' +
        '</div>' +

        '<form id="settings-form" novalidate>' +
          '<div class="card" data-spanel="site"' + (settingsTab !== 'site' ? ' hidden' : '') + '><div class="card-body">' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="s-title">站点名称</label><input id="s-title" name="site_title" class="input" value="' + esc(cfg.site_title) + '"></div>' +
              '<div class="form-group"><label class="form-label" for="s-sub">站点副标题</label><input id="s-sub" name="site_subtitle" class="input" value="' + esc(cfg.site_subtitle) + '"></div>' +
            '</div>' +
            '<div class="form-group"><label class="form-label" for="s-desc">站点描述（首页 meta description）</label><textarea id="s-desc" name="site_description" class="textarea" rows="3">' + esc(cfg.site_description) + '</textarea></div>' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="s-logo">站点 Logo 地址</label><input id="s-logo" name="site_logo" class="input" value="' + esc(cfg.site_logo) + '" placeholder="/uploads/..."></div>' +
              '<div class="form-group"><label class="form-label" for="s-fav">Favicon 地址</label><input id="s-fav" name="site_favicon" class="input" value="' + esc(cfg.site_favicon) + '" placeholder="/uploads/..."></div>' +
            '</div>' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="s-og">默认 OG 分享图（建议 1200×630）</label><input id="s-og" name="og_default_image" class="input" value="' + esc(cfg.og_default_image) + '" placeholder="/uploads/..."></div>' +
              '<div class="form-group"><label class="form-label" for="s-icp">ICP 备案号（可选）</label><input id="s-icp" name="icp_number" class="input" value="' + esc(cfg.icp_number) + '"></div>' +
            '</div>' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="s-copy">页脚版权声明</label><input id="s-copy" name="footer_copyright" class="input" value="' + esc(cfg.footer_copyright) + '" placeholder="留空自动生成 © 年份 站点名称"></div>' +
              '<div class="form-group"><label class="form-label" for="s-founded">建站日期（选填，页脚显示运行天数）</label><input id="s-founded" name="site_founded_at" class="input" value="' + esc(cfg.site_founded_at || '') + '" placeholder="YYYY-MM-DD，例如 2024-01-01"></div>' +
            '</div>' +
            '<hr style="border:none;border-top:1px solid var(--border-subtle);margin:18px 0;">' +
            '<div class="form-group">' +
              '<div class="switch-row" style="padding:2px 0;">' +
                '<label class="switch-label" for="s-show-hero" style="font-weight:500;">显示首页 Hero 横幅</label>' +
                '<label class="switch"><input id="s-show-hero" name="show_hero" type="checkbox"' + (cfg.show_hero !== false ? ' checked' : '') + '><span class="switch-slider"></span></label>' +
              '</div>' +
              '<div class="form-hint" style="margin-top:2px;">开启后在首页顶部展示全宽品牌 Hero 横幅（含站点标题、副标题与搜索入口）。</div>' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="s-hero-img">首页 Hero 背景图</label>' +
              '<div style="display:flex;gap:8px;align-items:center;">' +
                '<input id="s-hero-img" name="hero_image" class="input" value="' + esc(cfg.hero_image || '') + '" placeholder="/uploads/... 或 https://...">' +
                '<button type="button" class="btn" id="btn-pick-hero-img">' + ICONS.svg('image') + '<span>从媒体库选择</span></button>' +
              '</div>' +
              '<div class="form-hint">留空使用默认深色极光渐变背景，建议选择横向宽屏图片。</div>' +
            '</div>' +
            '<hr style="border:none;border-top:1px solid var(--border-subtle);margin:18px 0;">' +
            '<div class="form-grid-2">' +
              '<div class="form-group">' +
                '<label class="form-label" for="s-theme-color">站点主色调</label>' +
                '<div class="color-picker-row">' +
                  '<input id="s-theme-color-picker" name="theme_color_picker" type="color" class="color-input-swatch" value="' + esc(curThemeColor) + '" aria-label="选取站点主色调">' +
                  '<input id="s-theme-color" name="theme_color" type="text" class="input color-hex-input" maxlength="7" value="' + esc(curThemeColor) + '" placeholder="#409eff" autocomplete="off">' +
                  '<button type="button" class="btn btn-sm" id="btn-reset-theme-color">' + ICONS.svg('rotate-ccw') + '<span>恢复默认</span></button>' +
                '</div>' +
                '<div class="color-swatch-list" id="theme-color-swatches">' + presetSwatchesHTML + '</div>' +
                '<div id="s-theme-color-err" class="form-error" hidden></div>' +
                '<div class="form-hint">默认经典蓝 #409eff；保存后同步更新前后台亮/暗双色无障碍色板与网站图标主色。</div>' +
              '</div>' +
              '<div class="form-group">' +
                '<label class="form-label" for="s-loading-anim">页面加载动画</label>' +
                '<select id="s-loading-anim" name="loading_animation" class="select">' +
                  '<option value="concise"' + (curLoadingAnim === 'concise' ? ' selected' : '') + '>简洁圆圈（默认）</option>' +
                  '<option value="lollipop"' + (curLoadingAnim === 'lollipop' ? ' selected' : '') + '>七彩棒棒糖</option>' +
                  '<option value="taiji"' + (curLoadingAnim === 'taiji' ? ' selected' : '') + '>极简太极</option>' +
                  '<option value="device"' + (curLoadingAnim === 'device' ? ' selected' : '') + '>随机设备</option>' +
                  '<option value="none"' + (curLoadingAnim === 'none' ? ' selected' : '') + '>关闭动画</option>' +
                '</select>' +
                '<div class="form-hint">控制前台页面加载时的过渡动画样式；系统开启「减少动态效果」时自动静音。</div>' +
              '</div>' +
            '</div>' +
          '</div></div>' +

          '<div class="card" data-spanel="author"' + (settingsTab !== 'author' ? ' hidden' : '') + '><div class="card-body">' +
            '<div class="form-hint" style="margin:0 0 16px;">博主资料同时渲染于侧边栏资料卡、页脚联系方式与全站 JSON-LD #author 实体。</div>' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="a-name">博主昵称</label><input id="a-name" name="author_name" class="input" value="' + esc(cfg.author_name) + '" placeholder="例如 博主昵称"></div>' +
              '<div class="form-group"><label class="form-label" for="a-avatar">博主头像地址</label><input id="a-avatar" name="author_avatar" class="input" value="' + esc(cfg.author_avatar) + '" placeholder="/uploads/... 或 https://..."></div>' +
            '</div>' +
            '<div class="form-group"><label class="form-label" for="a-cover">资料卡顶部背景图</label><input id="a-cover" name="author_cover" class="input" value="' + esc(cfg.author_cover) + '" placeholder="/uploads/..."></div>' +
            '<div class="form-group"><label class="form-label" for="a-bio">个人简介</label><textarea id="a-bio" name="author_bio" class="textarea" rows="3">' + esc(cfg.author_bio) + '</textarea></div>' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="a-job-title">职业头衔</label><input id="a-job-title" name="author_job_title" class="input" maxlength="80" value="' + esc(cfg.author_job_title || '') + '" placeholder="例如 独立开发者 / Go 架构师"></div>' +
              '<div class="form-group"><label class="form-label" for="a-knows-about">擅长领域（逗号分隔）</label><input id="a-knows-about" name="author_knows_about" class="input" value="' + esc(Array.isArray(cfg.author_knows_about) ? cfg.author_knows_about.join(', ') : '') + '" placeholder="例如 Go, SQLite, 静态博客架构"></div>' +
            '</div>' +
            '<div class="form-group"><label class="form-label" for="a-github">GitHub 地址</label><input id="a-github" name="author_github" type="url" class="input" value="' + esc(cfg.author_github || '') + '" placeholder="https://github.com/yourname"></div>' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="a-qq">QQ 号</label><input id="a-qq" name="author_qq" class="input" value="' + esc(cfg.author_qq || '') + '" placeholder="5–15 位纯数字，例如 100000001"></div>' +
              '<div class="form-group"><label class="form-label" for="a-wechat">微信号</label><input id="a-wechat" name="author_wechat" class="input" value="' + esc(cfg.author_wechat || '') + '" placeholder="例如 your_wechat_id"></div>' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label">其他社交与主页链接（JSON-LD sameAs）<button type="button" class="btn btn-sm" id="btn-add-sameas">' + ICONS.svg('plus') + '<span>添加链接</span></button></label>' +
              '<div id="sameas-list" style="display:flex;flex-direction:column;gap:8px;"></div>' +
            '</div>' +
          '</div></div>' +

          '<div class="card" data-spanel="seo"' + (settingsTab !== 'seo' ? ' hidden' : '') + '><div class="card-body">' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="r-theme">前台默认主题</label>' +
                '<select id="r-theme" name="theme_default_mode" class="select">' +
                  '<option value="auto"' + (cfg.theme_default_mode === 'auto' ? ' selected' : '') + '>跟随系统 (auto)</option>' +
                  '<option value="light"' + (cfg.theme_default_mode === 'light' ? ' selected' : '') + '>浅色 (light)</option>' +
                  '<option value="dark"' + (cfg.theme_default_mode === 'dark' ? ' selected' : '') + '>深色 (dark)</option>' +
                '</select>' +
              '</div>' +
              '<div class="form-group"><label class="form-label" for="r-ppp">每页文章数量</label><input id="r-ppp" name="posts_per_page" type="number" min="1" max="100" class="input" value="' + (cfg.posts_per_page || 10) + '"></div>' +
            '</div>' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="r-overdue">文章时效提醒阈值（天，0 关闭）</label><input id="r-overdue" name="overdue_days" type="number" min="0" max="3650" class="input" value="' + (cfg.overdue_days != null ? cfg.overdue_days : 180) + '"></div>' +
              '<div class="form-group"><label class="form-label" for="r-tagmin">标签页允许收录最少文章数</label><input id="r-tagmin" name="tag_index_min_posts" type="number" min="1" max="100" class="input" value="' + (cfg.tag_index_min_posts || 3) + '"></div>' +
            '</div>' +
            '<div class="form-group"><div class="switch-row"><label class="switch-label" for="r-feedfull">RSS / Atom 输出全文 HTML</label><label class="switch"><input id="r-feedfull" name="feed_full_content" type="checkbox"' + (cfg.feed_full_content ? ' checked' : '') + '><span class="switch-slider"></span></label></div></div>' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="r-gsv">Google 站长验证 Token（仅首页输出）</label><input id="r-gsv" name="google_site_verification" class="input" value="' + esc(cfg.google_site_verification) + '" placeholder="仅填 content 纯 Token，禁填 HTML"></div>' +
              '<div class="form-group"><label class="form-label" for="r-bsv">Bing 站长验证 Token（仅首页输出）</label><input id="r-bsv" name="bing_site_verification" class="input" value="' + esc(cfg.bing_site_verification) + '" placeholder="仅填 content 纯 Token，禁填 HTML"></div>' +
            '</div>' +
            '<div class="form-group"><label class="form-label" for="r-head">自定义 &lt;head&gt; 代码（如轻量统计脚本）</label><textarea id="r-head" name="custom_head_html" class="textarea" rows="3" style="font-family:monospace;">' + esc(cfg.custom_head_html) + '</textarea></div>' +
            '<div class="form-group"><label class="form-label" for="r-robots">自定义 robots.txt（留空使用系统安全默认值）</label><textarea id="r-robots" name="robots_txt" class="textarea" rows="4" style="font-family:monospace;">' + esc(cfg.robots_txt) + '</textarea></div>' +

            '<hr style="border:none;border-top:1px solid var(--border-subtle);margin:22px 0;">' +
            '<h3 style="margin:0 0 6px;font-size:15px;color:var(--text-primary);display:flex;align-items:center;gap:8px;">' + ICONS.svg('sparkles') + '<span>可选 AI SEO 写作辅助（OpenAI 兼容接口）</span></h3>' +
            '<p class="form-hint" style="margin:0 0 14px;">仅用于编辑页手动点击生成 SEO 建议。API Key 使用本地主密钥 AES-256-GCM 加密存储，接口永不回显明文；环境变量优先级高于后台配置。</p>' +
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="ai-url"><span>Base URL</span>' + sourceBadge(ai.base_url_source) + '</label>' +
                '<input id="ai-url" name="ai_base_url" class="input" value="' + esc(ai.base_url || '') + '" placeholder="https://api.openai.com/v1"' + (ai.base_url_source === 'env' ? ' disabled' : '') + '>' +
              '</div>' +
              '<div class="form-group"><label class="form-label" for="ai-model"><span>模型名称</span>' + sourceBadge(ai.model_source) + '</label>' +
                '<input id="ai-model" name="ai_model" class="input" value="' + esc(ai.model || '') + '" placeholder="例如 gpt-4o-mini / deepseek-chat"' + (ai.model_source === 'env' ? ' disabled' : '') + '>' +
              '</div>' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="ai-key"><span>API Key（本地 Ollama 可留空）</span>' + sourceBadge(ai.api_key_source) + '</label>' +
              '<div style="display:flex;gap:8px;align-items:center;">' +
                '<input id="ai-key" name="ai_api_key" type="password" class="input" autocomplete="off" placeholder="' + (ai.api_key_configured ? ('已保存：' + esc(ai.api_key_mask || '****') + '（留空保持不变）') : '输入新 API Key，保存后加密存储') + '"' + (ai.api_key_source === 'env' ? ' disabled' : '') + '>' +
                (ai.api_key_source === 'db' ? '<button type="button" class="btn btn-danger btn-sm" id="btn-ai-clear-key">清除已存密钥</button>' : '') +
              '</div>' +
              '<input type="hidden" id="ai-key-clear" name="ai_api_key_clear" value="0">' +
            '</div>' +
          '</div></div>' +

          '<div class="card" data-spanel="comments"' + (settingsTab !== 'comments' ? ' hidden' : '') + '><div class="card-body">' +
            '<div class="form-group"><label class="form-label" for="c-provider">评论系统</label>' +
              '<select id="c-provider" name="comment_provider" class="select">' +
                '<option value="builtin"' + (commentProviderVal === 'builtin' ? ' selected' : '') + '>内置评论（默认）</option>' +
                '<option value="giscus"' + (commentProviderVal === 'giscus' ? ' selected' : '') + '>Giscus（基于 GitHub Discussions）</option>' +
                '<option value="twikoo"' + (commentProviderVal === 'twikoo' ? ' selected' : '') + '>Twikoo</option>' +
                '<option value="artalk"' + (commentProviderVal === 'artalk' ? ' selected' : '') + '>Artalk</option>' +
                '<option value="none"' + (commentProviderVal === 'none' ? ' selected' : '') + '>关闭评论 (none)</option>' +
              '</select>' +
            '</div>' +
            '<div id="comment-fields"></div>' +
            '<hr class="settings-divider">' +
            '<div class="form-group">' +
              '<div class="switch-row" style="padding:4px 0;">' +
                '<label class="switch-label" for="u-reg-enabled" style="font-weight:500;">开放新用户邮箱注册</label>' +
                '<label class="switch"><input id="u-reg-enabled" name="user_registration_enabled" type="checkbox"' + (userRegEnabledVal ? ' checked' : '') + '><span class="switch-slider"></span></label>' +
              '</div>' +
              '<div class="form-hint" style="margin-top:2px;">开启后允许访客在前台通过邮箱验证码注册账号并登录发表评论与点赞；发送注册验证码需先在「<a href="#notifications">通知管理</a>」配置并启用 SMTP 邮箱渠道。</div>' +
              (smtpConfigured === false
                ? '<div class="inline-notice inline-notice-warn reg-smtp-notice" id="u-reg-smtp-notice" role="status">' +
                    ICONS.svg('mail') +
                    '<span><strong>尚未配置并启用 SMTP 通知渠道：</strong>当前无法发送注册邮箱验证码，前台新用户注册将被阻止。请前往「<a href="#notifications">通知管理</a>」添加并启用至少一个 SMTP 渠道。</span>' +
                  '</div>'
                : '') +
            '</div>' +
          '</div></div>' +

          '<div class="card" data-spanel="system"' + (settingsTab !== 'system' ? ' hidden' : '') + '><div class="card-body">' +
            '<fieldset class="sys-radio-fieldset">' +
              '<legend class="form-label">信任反代</legend>' +
              '<div class="sys-radio-group">' +
                '<label class="sys-radio-option" for="sys-tp-mode-local">' +
                  '<input type="radio" id="sys-tp-mode-local" name="trusted_proxies_mode" value="' + esc(TRUSTED_PRESET_LOCAL) + '" class="sys-radio-input"' + (trustedProxiesMode === TRUSTED_PRESET_LOCAL ? ' checked' : '') + '>' +
                  '<span class="sys-radio-label">仅本机（127.0.0.1/32, ::1/128）</span>' +
                '</label>' +
                '<label class="sys-radio-option" for="sys-tp-mode-private">' +
                  '<input type="radio" id="sys-tp-mode-private" name="trusted_proxies_mode" value="' + esc(TRUSTED_PRESET_PRIVATE) + '" class="sys-radio-input"' + (trustedProxiesMode === TRUSTED_PRESET_PRIVATE ? ' checked' : '') + '>' +
                  '<span class="sys-radio-label">本机与内网/Docker</span>' +
                '</label>' +
                '<label class="sys-radio-option" for="sys-tp-mode-cdn">' +
                  '<input type="radio" id="sys-tp-mode-cdn" name="trusted_proxies_mode" value="' + esc(TRUSTED_PRESET_CDN_IPV4) + '" class="sys-radio-input"' + (trustedProxiesMode === TRUSTED_PRESET_CDN_IPV4 ? ' checked' : '') + '>' +
                  '<span class="sys-radio-label">含 0.0.0.0/0（适配 CDN）</span>' +
                '</label>' +
                '<label class="sys-radio-option" for="sys-tp-mode-all">' +
                  '<input type="radio" id="sys-tp-mode-all" name="trusted_proxies_mode" value="' + esc(TRUSTED_PRESET_ALL) + '" class="sys-radio-input"' + (trustedProxiesMode === TRUSTED_PRESET_ALL ? ' checked' : '') + '>' +
                  '<span class="sys-radio-label">信任全部 IPv4/IPv6（0.0.0.0/0, ::/0）</span>' +
                '</label>' +
                '<label class="sys-radio-option" for="sys-tp-mode-custom">' +
                  '<input type="radio" id="sys-tp-mode-custom" name="trusted_proxies_mode" value="custom" class="sys-radio-input"' + (trustedProxiesMode === 'custom' ? ' checked' : '') + '>' +
                  '<span class="sys-radio-label">手动输入</span>' +
                '</label>' +
              '</div>' +
            '</fieldset>' +
            '<div class="form-group" style="margin-top:12px;">' +
              '<label class="form-label sys-label-row" for="sys-trusted-proxies">' +
                '<span class="sys-label-title"><span>信任反代 IP / CIDR 列表</span>' + trustedProxySourceBadge(trustedProxiesSource) + '</span>' +
                '<span class="sys-label-actions">' +
                  '<button type="button" class="btn btn-sm" id="btn-add-any-ipv4"' + (hasAnyIPv4Text(trustedProxiesText) ? ' disabled' : '') + '>' + ICONS.svg('plus') + '<span>' + (hasAnyIPv4Text(trustedProxiesText) ? '已含 0.0.0.0/0' : '添加 0.0.0.0/0') + '</span></button>' +
                  '<button type="button" class="btn btn-sm" id="btn-reset-trusted-proxies"' + (trustedProxiesSource !== 'db' ? ' disabled' : '') + '>' + ICONS.svg('rotate-ccw') + '<span>恢复环境/默认</span></button>' +
                '</span>' +
              '</label>' +
              '<textarea id="sys-trusted-proxies" name="trusted_proxies" rows="2" class="textarea sys-cidr-textarea" placeholder="例如 127.0.0.1/32, ::1/128, 172.16.0.0/12, 192.168.0.0/16, 0.0.0.0/0" autocomplete="off" autocorrect="off" autocapitalize="none" spellcheck="false" aria-describedby="sys-trusted-proxies-err sys-trusted-proxies-hint">' + esc(trustedProxiesText) + '</textarea>' +
              '<div id="sys-trusted-proxies-err" class="form-error" aria-live="polite" hidden></div>' +
              '<div id="sys-trusted-proxies-hint" class="form-hint">保存后立即热生效。后台配置优先于环境变量 <code>ZBLOG_TRUSTED_PROXIES</code>；多个 IP 或 CIDR 请用逗号或换行分隔，留空则回退环境变量或默认白名单。</div>' +
              '<div class="inline-notice inline-notice-warn reg-smtp-notice" id="sys-trusted-proxies-warn" role="status"' + (hasWildcardProxyText(trustedProxiesText) ? '' : ' hidden') + '>' +
                ICONS.svg('alert-triangle') +
                '<span><strong>已放行全网段代理（0.0.0.0/0 或 ::/0）：</strong>任何直连 IP 传递的真实 IP 请求头都将被采信，请务必在宿主机防火墙或安全组仅放行 CDN 节点回源访问源站，防止访客绕过 CDN 伪造 IP。</span>' +
              '</div>' +
            '</div>' +

            '<hr class="settings-divider">' +

            '<fieldset class="sys-radio-fieldset">' +
              '<legend class="form-label">用户真实 IP 请求头</legend>' +
              '<div class="sys-radio-group">' +
                '<label class="sys-radio-option" for="sys-ip-mode-eo">' +
                  '<input type="radio" id="sys-ip-mode-eo" name="real_ip_header_mode" value="EO-Connecting-IP" class="sys-radio-input"' + (realIPMode === 'EO-Connecting-IP' ? ' checked' : '') + (realIPHeaderLocked ? ' disabled' : '') + '>' +
                  '<span class="sys-radio-label">腾讯云 EO（EO-Connecting-IP）</span>' +
                '</label>' +
                '<label class="sys-radio-option" for="sys-ip-mode-cf">' +
                  '<input type="radio" id="sys-ip-mode-cf" name="real_ip_header_mode" value="CF-Connecting-IP" class="sys-radio-input"' + (realIPMode === 'CF-Connecting-IP' ? ' checked' : '') + (realIPHeaderLocked ? ' disabled' : '') + '>' +
                  '<span class="sys-radio-label">Cloudflare（CF-Connecting-IP）</span>' +
                '</label>' +
                '<label class="sys-radio-option" for="sys-ip-mode-xri">' +
                  '<input type="radio" id="sys-ip-mode-xri" name="real_ip_header_mode" value="X-Real-IP" class="sys-radio-input"' + (realIPMode === 'X-Real-IP' ? ' checked' : '') + (realIPHeaderLocked ? ' disabled' : '') + '>' +
                  '<span class="sys-radio-label">通用反代（X-Real-IP）</span>' +
                '</label>' +
                '<label class="sys-radio-option" for="sys-ip-mode-xff">' +
                  '<input type="radio" id="sys-ip-mode-xff" name="real_ip_header_mode" value="X-Forwarded-For" class="sys-radio-input"' + (realIPMode === 'X-Forwarded-For' ? ' checked' : '') + (realIPHeaderLocked ? ' disabled' : '') + '>' +
                  '<span class="sys-radio-label">代理链（X-Forwarded-For，默认）</span>' +
                '</label>' +
                '<label class="sys-radio-option" for="sys-ip-mode-custom">' +
                  '<input type="radio" id="sys-ip-mode-custom" name="real_ip_header_mode" value="custom" class="sys-radio-input"' + (realIPMode === 'custom' ? ' checked' : '') + (realIPHeaderLocked ? ' disabled' : '') + '>' +
                  '<span class="sys-radio-label">手动输入</span>' +
                '</label>' +
              '</div>' +
            '</fieldset>' +
            '<div class="form-group" style="margin-top:12px;">' +
              '<label class="form-label" for="sys-real-ip-header"><span>优先提取的请求头名称</span>' + sourceBadge(realIPHeaderSource) + '</label>' +
              '<input id="sys-real-ip-header" name="real_ip_header" type="text" class="input" value="' + esc(realIPHeaderVal) + '" placeholder="例如 X-Forwarded-For 或 EO-Connecting-IP" autocomplete="off" autocorrect="off" autocapitalize="none" spellcheck="false" aria-describedby="sys-real-ip-err sys-real-ip-hint"' + (realIPHeaderLocked ? ' disabled' : '') + '>' +
              '<div id="sys-real-ip-err" class="form-error" aria-live="polite" hidden></div>' +
              '<div id="sys-real-ip-hint" class="form-hint">保存后立即热生效。仅当直连来源属于信任反代白名单时才采信该请求头；缺失或格式非法时仅回退至 X-Forwarded-For 与直连来源 IP（不隐式采信未配置请求头）。安全提醒：前置 CDN / 反向代理必须主动覆写或剥离客户端伪造的对应请求头；若未使用对应 CDN，请切换为 X-Forwarded-For 或 X-Real-IP。</div>' +
            '</div>' +

            '<div class="sys-diag-grid">' +
              '<div class="sys-diag-item"><div class="sys-diag-label">当前识别真实 IP</div><div class="sys-diag-val">' + esc(curReqIP) + '</div></div>' +
              '<div class="sys-diag-item"><div class="sys-diag-label">直连来源 IP</div><div class="sys-diag-val"><span>' + esc(directRemoteIP) + '</span> <span class="badge ' + (directRemoteTrusted ? 'badge-success' : '') + '">' + (directRemoteTrusted ? '信任反代' : '直连未信任') + '</span></div></div>' +
              '<div class="sys-diag-item"><div class="sys-diag-label">当前生效信任反代 CIDR</div><div class="sys-diag-val">' + esc(trustedProxiesList.join(', ') || '未配置') + '</div></div>' +
            '</div>' +
          '</div></div>' +

          '<div id="settings-save-bar" style="margin-top:18px;display:' + (settingsTab === 'redirects' ? 'none' : 'flex') + ';justify-content:flex-end;gap:10px;">' +
            '<button type="submit" class="btn btn-primary" id="btn-settings-save">' + ICONS.svg('check') + '<span>保存设置并重建静态站</span></button>' +
          '</div>' +
        '</form>' +
        '<div class="card" data-spanel="redirects"' + (settingsTab !== 'redirects' ? ' hidden' : '') + '><div class="card-body" id="redirects-panel-body">' +
          '<div class="boot-loading" style="min-height:140px;"><span class="spinner"></span><span>加载重定向列表...</span></div>' +
        '</div></div>';

      API.setContainerLoading(ws, false);
      API.animateEnter(ws);
      var saveBarEl = document.getElementById('settings-save-bar');
      var redirectsLoaded = false;

      async function loadRedirectsPanel() {
        var panelBody = document.getElementById('redirects-panel-body');
        if (!panelBody) return;
        API.setContainerLoading(panelBody, true, '加载重定向列表...');
        try {
          var rData = await API.get('/api/redirects');
          API.setContainerLoading(panelBody, false);
          redirectsLoaded = true;
          var rItems = (rData && rData.items) || [];
          if (rItems.length === 0) {
            panelBody.innerHTML =
              '<div class="empty-state" style="padding:36px 12px;">' +
                ICONS.svg('link-2', 'icon-xl') +
                '<div class="empty-state-title">暂无 301 重定向记录</div>' +
                '<div>修改已发布文章的 Slug 时系统会自动生成 301 重定向映射，避免搜索引擎产生死链。</div>' +
              '</div>';
            API.animateEnter(panelBody);
            return;
          }
          panelBody.innerHTML =
            '<div class="toolbar" style="margin-bottom:12px;">' +
              '<div class="form-hint" style="margin:0;">共 ' + rItems.length + ' 条 301 永久重定向规则；删除规则会同步刷新路由快照。</div>' +
              '<button type="button" class="btn btn-sm" id="btn-redirects-refresh">' + ICONS.svg('refresh-cw') + '<span>刷新</span></button>' +
            '</div>' +
            '<div class="table-wrap"><table class="table"><thead><tr><th>源路径 (From)</th><th>目标路径 (To)</th><th>状态码</th><th>创建时间</th><th style="text-align:right;">操作</th></tr></thead><tbody>' +
            rItems.map(function (it) {
              return '<tr>' +
                '<td class="post-slug-sub" style="font-size:13px;color:var(--text-primary);">' + esc(it.from_path) + '</td>' +
                '<td class="post-slug-sub" style="font-size:13px;">' + esc(it.to_path) + '</td>' +
                '<td><span class="badge">' + Number(it.status_code || 301) + '</span></td>' +
                '<td style="font-size:12px;color:var(--text-muted);white-space:nowrap;">' + API.formatDate(it.created_at) + '</td>' +
                '<td style="text-align:right;white-space:nowrap;">' +
                  '<button type="button" class="btn btn-danger btn-icon btn-sm" data-del-redirect="' + it.id + '" data-from="' + esc(it.from_path) + '" title="删除重定向">' + ICONS.svg('trash-2') + '</button>' +
                '</td>' +
              '</tr>';
            }).join('') +
            '</tbody></table></div>';
          API.animateEnter(panelBody);

          var refBtn = document.getElementById('btn-redirects-refresh');
          if (refBtn) refBtn.addEventListener('click', loadRedirectsPanel);
          panelBody.querySelectorAll('[data-del-redirect]').forEach(function (btn) {
            btn.addEventListener('click', async function () {
              var id = Number(btn.getAttribute('data-del-redirect'));
              var fromPath = btn.getAttribute('data-from') || '';
              var ok = await API.confirmDialog({
                title: '删除 301 重定向',
                message: '确认删除从「' + fromPath + '」出发的 301 重定向记录吗？',
                confirmText: '确认删除',
                danger: true
              });
              if (!ok) return;
              try {
                await API.del('/api/redirects/' + id);
                API.toast('重定向规则已删除', 'success');
                loadRedirectsPanel();
              } catch (err) {
                API.toast(err.message || '删除失败', 'error');
              }
            });
          });
        } catch (err) {
          API.setContainerLoading(panelBody, false);
          panelBody.innerHTML = '<div class="empty-state">' + ICONS.svg('alert-triangle', 'icon-xl') + '<div>加载重定向失败：' + esc(err.message) + '</div></div>';
        }
      }

      // Tab 切换
      ws.querySelectorAll('[data-stab]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          settingsTab = btn.getAttribute('data-stab');
          ws.querySelectorAll('[data-stab]').forEach(function (b) { b.classList.toggle('active', b === btn); });
          ws.querySelectorAll('[data-spanel]').forEach(function (p) {
            var active = p.getAttribute('data-spanel') === settingsTab;
            p.hidden = !active;
            if (active) API.animateEnter(p);
          });
          if (saveBarEl) saveBarEl.style.display = settingsTab === 'redirects' ? 'none' : 'flex';
          if (settingsTab === 'redirects' && !redirectsLoaded) {
            loadRedirectsPanel();
          }
        });
      });
      if (settingsTab === 'redirects') {
        loadRedirectsPanel();
      }

      // 从媒体库选择首页 Hero 背景图
      var pickHeroBtn = document.getElementById('btn-pick-hero-img');
      if (pickHeroBtn) {
        pickHeroBtn.addEventListener('click', function () {
          EDITOR.openMediaPickerModal(function (m) {
            var heroInput = document.getElementById('s-hero-img');
            if (heroInput) heroInput.value = m.url || '';
          });
        });
      }

      // 站点主色调双向同步、预设色板与恢复默认
      var colorPickerEl = document.getElementById('s-theme-color-picker');
      var colorInputEl = document.getElementById('s-theme-color');
      var colorErrEl = document.getElementById('s-theme-color-err');
      var resetColorBtn = document.getElementById('btn-reset-theme-color');
      var swatchWrap = document.getElementById('theme-color-swatches');

      function setColorError(msg) {
        if (!colorErrEl || !colorInputEl) return;
        if (msg) {
          colorErrEl.textContent = msg;
          colorErrEl.hidden = false;
          colorInputEl.classList.add('is-invalid');
        } else {
          colorErrEl.textContent = '';
          colorErrEl.hidden = true;
          colorInputEl.classList.remove('is-invalid');
        }
      }

      function syncThemeColorUI(hexVal, syncText) {
        var norm = String(hexVal || '').trim().toLowerCase();
        if (syncText && colorInputEl) colorInputEl.value = norm;
        if (HEX_COLOR_RE.test(norm) && colorPickerEl) {
          colorPickerEl.value = norm;
        }
        if (swatchWrap) {
          swatchWrap.querySelectorAll('[data-preset-color]').forEach(function (btn) {
            btn.classList.toggle('active', btn.getAttribute('data-preset-color') === norm);
          });
        }
      }

      if (colorPickerEl) {
        colorPickerEl.addEventListener('input', function () {
          setColorError('');
          syncThemeColorUI(colorPickerEl.value, true);
        });
      }
      if (colorInputEl) {
        colorInputEl.addEventListener('input', function () {
          var v = colorInputEl.value.trim();
          if (v === '' || HEX_COLOR_RE.test(v)) {
            setColorError('');
          }
          syncThemeColorUI(v, false);
        });
      }
      if (swatchWrap) {
        swatchWrap.querySelectorAll('[data-preset-color]').forEach(function (btn) {
          btn.addEventListener('click', function () {
            setColorError('');
            syncThemeColorUI(btn.getAttribute('data-preset-color') || DEFAULT_THEME_COLOR, true);
          });
        });
      }
      if (resetColorBtn) {
        resetColorBtn.addEventListener('click', function () {
          setColorError('');
          syncThemeColorUI(DEFAULT_THEME_COLOR, true);
        });
      }

      // sameAs 动态列表
      var sameAsList = document.getElementById('sameas-list');
      function renderSameAs() {
        if (sameAs.length === 0) {
          sameAsList.innerHTML = '<div class="form-hint">暂未添加社交链接</div>';
          return;
        }
        sameAsList.innerHTML = sameAs.map(function (u, i) {
          return '<div style="display:flex;gap:8px;">' +
            '<input id="author-sameas-' + i + '" name="author_same_as[]" type="url" class="input" data-sameas-idx="' + i + '" value="' + esc(u) + '" placeholder="https://github.com/yourname" aria-label="社交链接 ' + (i + 1) + '">' +
            '<button type="button" class="btn btn-danger btn-icon" data-rm-sameas="' + i + '" aria-label="移除">' + ICONS.svg('trash-2') + '</button>' +
          '</div>';
        }).join('');
        sameAsList.querySelectorAll('[data-sameas-idx]').forEach(function (inp) {
          inp.addEventListener('input', function () { sameAs[Number(inp.getAttribute('data-sameas-idx'))] = inp.value; });
        });
        sameAsList.querySelectorAll('[data-rm-sameas]').forEach(function (btn) {
          btn.addEventListener('click', function () { sameAs.splice(Number(btn.getAttribute('data-rm-sameas')), 1); renderSameAs(); });
        });
      }
      document.getElementById('btn-add-sameas').addEventListener('click', function () { sameAs.push(''); renderSameAs(); });
      renderSameAs();

      // 清除已存 AI Key
      var clearKeyBtn = document.getElementById('btn-ai-clear-key');
      if (clearKeyBtn) {
        clearKeyBtn.addEventListener('click', function () {
          document.getElementById('ai-key-clear').value = '1';
          document.getElementById('ai-key').value = '';
          document.getElementById('ai-key').placeholder = '已标记清除，点击保存后生效';
          clearKeyBtn.disabled = true;
          API.toast('已标记清除密钥，请点击保存设置生效', 'info');
        });
      }

      // 动态评论配置表单
      var providerSel = document.getElementById('c-provider');
      var commentFieldsEl = document.getElementById('comment-fields');
      function renderCommentFields() {
        var p = providerSel.value;
        if (p === 'builtin') {
          commentFieldsEl.innerHTML =
            '<div class="form-group" style="margin-top:8px;">' +
              '<div class="switch-row" style="padding:4px 0;">' +
                '<label class="switch-label" for="c-moderation" style="font-weight:500;">新评论需要审核（先审后发）</label>' +
                '<label class="switch"><input id="c-moderation" name="comment_moderation" type="checkbox"' + (commentModerationVal ? ' checked' : '') + '><span class="switch-slider"></span></label>' +
              '</div>' +
              '<div class="form-hint" style="margin-top:2px;">开启后，访客新提交的评论将先进入「<a href="#comments">评论管理</a>」待审核列表，审核通过后才在前台展示；博主回复自动通过。</div>' +
            '</div>';
          var modEl = document.getElementById('c-moderation');
          if (modEl) {
            modEl.addEventListener('change', function () {
              commentModerationVal = modEl.checked;
            });
          }
          return;
        }
        if (p === 'none') {
          commentFieldsEl.innerHTML = '<div class="form-hint">当前已关闭评论区，文章详情页与独立页将不渲染任何评论组件。</div>';
          return;
        }
        if (p === 'giscus') {
          commentFieldsEl.innerHTML =
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="cf-repo">GitHub 仓库 (owner/repo)</label><input id="cf-repo" name="comment_repo" class="input" data-cf="repo" value="' + esc(commentObj.repo || '') + '"></div>' +
              '<div class="form-group"><label class="form-label" for="cf-repo-id">Repository ID</label><input id="cf-repo-id" name="comment_repo_id" class="input" data-cf="repo_id" value="' + esc(commentObj.repo_id || '') + '"></div>' +
              '<div class="form-group"><label class="form-label" for="cf-category">Category 名称</label><input id="cf-category" name="comment_category" class="input" data-cf="category" value="' + esc(commentObj.category || '') + '"></div>' +
              '<div class="form-group"><label class="form-label" for="cf-category-id">Category ID</label><input id="cf-category-id" name="comment_category_id" class="input" data-cf="category_id" value="' + esc(commentObj.category_id || '') + '"></div>' +
              '<div class="form-group"><label class="form-label" for="cf-mapping">Mapping</label><input id="cf-mapping" name="comment_mapping" class="input" data-cf="mapping" value="' + esc(commentObj.mapping || 'pathname') + '"></div>' +
              '<div class="form-group"><label class="form-label" for="cf-lang">语言 (lang)</label><input id="cf-lang" name="comment_lang" class="input" data-cf="lang" value="' + esc(commentObj.lang || 'zh-CN') + '"></div>' +
            '</div>';
        } else if (p === 'twikoo') {
          commentFieldsEl.innerHTML =
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="cf-env-id">Env ID / 服务地址</label><input id="cf-env-id" name="comment_env_id" class="input" data-cf="env_id" value="' + esc(commentObj.env_id || '') + '" placeholder="https://twikoo.example.com"></div>' +
              '<div class="form-group"><label class="form-label" for="cf-region">Region（可选）</label><input id="cf-region" name="comment_region" class="input" data-cf="region" value="' + esc(commentObj.region || '') + '"></div>' +
              '<div class="form-group"><label class="form-label" for="cf-twikoo-js">脚本地址 js_url（可选，默认 unpkg）</label><input id="cf-twikoo-js" name="comment_js_url" class="input" data-cf="js_url" value="' + esc(commentObj.js_url || '') + '" placeholder="https://unpkg.com/twikoo@1.6.39/dist/twikoo.all.min.js"></div>' +
              '<div class="form-group"><label class="form-label" for="cf-twikoo-sri">SRI 完整性校验（可选，sha384-...）</label><input id="cf-twikoo-sri" name="comment_integrity" class="input" data-cf="integrity" value="' + esc(commentObj.integrity || '') + '" placeholder="sha384-..."></div>' +
            '</div>';
        } else if (p === 'artalk') {
          commentFieldsEl.innerHTML =
            '<div class="form-grid-2">' +
              '<div class="form-group"><label class="form-label" for="cf-server">Artalk 服务端地址</label><input id="cf-server" name="comment_server" class="input" data-cf="server" value="' + esc(commentObj.server || '') + '" placeholder="https://artalk.example.com"></div>' +
              '<div class="form-group"><label class="form-label" for="cf-site">站点名称 (site)</label><input id="cf-site" name="comment_site" class="input" data-cf="site" value="' + esc(commentObj.site || '') + '"></div>' +
            '</div>';
        }
      }
      providerSel.addEventListener('change', renderCommentFields);
      renderCommentFields();

      // 系统设置：信任反代 CIDR 与用户真实 IP 请求头双向联动与即时校验
      var trustedProxiesInput = document.getElementById('sys-trusted-proxies');
      var trustedProxiesErrEl = document.getElementById('sys-trusted-proxies-err');
      var trustedProxiesWarnEl = document.getElementById('sys-trusted-proxies-warn');
      var addAnyIPv4Btn = document.getElementById('btn-add-any-ipv4');
      var resetTrustedProxiesBtn = document.getElementById('btn-reset-trusted-proxies');
      var realIPInput = document.getElementById('sys-real-ip-header');
      var realIPErrEl = document.getElementById('sys-real-ip-err');
      var trustedProxiesDirty = false;
      var trustedProxiesTouched = false;
      var trustedProxiesReset = false;
      var realIPDirty = false;

      var IPV4_RE = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/;
      var REAL_IP_HDR_RE = /^[A-Za-z][A-Za-z0-9-]{0,63}$/;
      var FORBIDDEN_IP_HEADERS = {
        host: true, cookie: true, authorization: true,
        'content-type': true, 'content-length': true,
        'user-agent': true, referer: true, origin: true
      };

      function isValidIPv6Core(s) {
        if (!s || s.indexOf(':') < 0 || s.indexOf('%') >= 0 || s.indexOf('[') >= 0 || s.indexOf(']') >= 0) return false;
        try {
          new URL('http://[' + s + ']/');
          return true;
        } catch (_) {
          return false;
        }
      }

      function isValidIPAddress(raw) {
        var s = String(raw || '').trim();
        if (!s || s.indexOf('%') >= 0) return false;
        if (s.charAt(0) === '[' && s.charAt(s.length - 1) === ']' && s.length >= 2) {
          s = s.slice(1, -1);
        }
        if (IPV4_RE.test(s)) return true;
        return isValidIPv6Core(s);
      }

      function splitTrustedProxyTokens(raw) {
        return String(raw || '').split(/[,;\r\n]+/).map(function (s) { return s.trim(); }).filter(Boolean);
      }

      function isValidTrustedProxyEntry(entry) {
        var item = String(entry || '').trim();
        if (!item || item.indexOf('%') >= 0) return false;
        var slashIdx = item.indexOf('/');
        if (slashIdx < 0) {
          return isValidIPAddress(item);
        }
        if (item.indexOf('/', slashIdx + 1) >= 0) return false;
        var ipPart = item.slice(0, slashIdx);
        var maskPart = item.slice(slashIdx + 1);
        if (!/^\d{1,3}$/.test(maskPart)) return false;
        var maskNum = Number(maskPart);
        if (IPV4_RE.test(ipPart)) {
          return maskNum >= 0 && maskNum <= 32;
        }
        if (isValidIPv6Core(ipPart)) {
          return maskNum >= 0 && maskNum <= 128;
        }
        return false;
      }

      function validateTrustedProxiesInput(raw) {
        var s = String(raw || '');
        if (s.indexOf('\x00') >= 0) {
          return '信任反代 CIDR 禁止包含 NUL 空字节';
        }
        if (s.length > 4096) {
          return '信任反代 CIDR 配置体积不得超过 4096 字节';
        }
        var tokens = splitTrustedProxyTokens(s);
        if (tokens.length > 128) {
          return '信任反代 CIDR 条目数量不能超过 128 条';
        }
        for (var i = 0; i < tokens.length; i++) {
          if (!isValidTrustedProxyEntry(tokens[i])) {
            return '非法 IP 或 CIDR 条目：' + tokens[i];
          }
        }
        return '';
      }

      function validateRealIPHeaderInput(raw) {
        var s = String(raw || '').trim();
        if (!s) return '';
        if (!REAL_IP_HDR_RE.test(s)) {
          return '真实 IP 请求头名称须以字母开头，仅允许字母、数字与连字符（1–64 位）';
        }
        if (FORBIDDEN_IP_HEADERS[s.toLowerCase()]) {
          return '不允许使用通用协议或鉴权请求头作为真实 IP 来源';
        }
        return '';
      }

      function setFieldValidation(inputEl, errEl, msg) {
        if (!inputEl || !errEl) return;
        if (msg) {
          errEl.textContent = msg;
          errEl.hidden = false;
          inputEl.classList.add('is-invalid');
          inputEl.setAttribute('aria-invalid', 'true');
        } else {
          errEl.textContent = '';
          errEl.hidden = true;
          inputEl.classList.remove('is-invalid');
          inputEl.removeAttribute('aria-invalid');
        }
      }

      function syncRadioGroup(groupName, val, presets) {
        var mode = presets.indexOf(val) >= 0 ? val : 'custom';
        ws.querySelectorAll('input[name="' + groupName + '"]').forEach(function (radio) {
          radio.checked = radio.value === mode;
        });
      }

      function syncTrustedProxiesUI() {
        if (!trustedProxiesInput) return;
        var tokens = splitTrustedProxyTokens(trustedProxiesInput.value);
        var normText = tokens.join(', ');
        syncRadioGroup('trusted_proxies_mode', normText, trustedProxyPresets);
        if (trustedProxiesWarnEl) {
          trustedProxiesWarnEl.hidden = tokens.indexOf('0.0.0.0/0') < 0 && tokens.indexOf('::/0') < 0;
        }
        if (addAnyIPv4Btn) {
          var hasAnyV4 = tokens.indexOf('0.0.0.0/0') >= 0;
          addAnyIPv4Btn.disabled = hasAnyV4;
          var labelSpan = addAnyIPv4Btn.querySelector('span');
          if (labelSpan) {
            labelSpan.textContent = hasAnyV4 ? '已含 0.0.0.0/0' : '添加 0.0.0.0/0';
          }
        }
        if (resetTrustedProxiesBtn) {
          var canReset = (!trustedProxiesReset && trustedProxiesSource === 'db') || (normText !== envTrustedBaselineText && !trustedProxiesReset);
          resetTrustedProxiesBtn.disabled = !canReset;
        }
      }

      ws.querySelectorAll('input[name="trusted_proxies_mode"]').forEach(function (radio) {
        radio.addEventListener('change', function () {
          if (!radio.checked || !trustedProxiesInput) return;
          if (radio.value !== 'custom') {
            trustedProxiesTouched = true;
            trustedProxiesReset = false;
            trustedProxiesInput.value = radio.value;
            setFieldValidation(trustedProxiesInput, trustedProxiesErrEl, '');
            syncTrustedProxiesUI();
          } else {
            trustedProxiesInput.focus();
          }
        });
      });

      if (trustedProxiesInput) {
        trustedProxiesInput.addEventListener('input', function () {
          trustedProxiesDirty = true;
          trustedProxiesTouched = true;
          trustedProxiesReset = false;
          setFieldValidation(trustedProxiesInput, trustedProxiesErrEl, '');
          syncTrustedProxiesUI();
        });
        trustedProxiesInput.addEventListener('blur', function () {
          if (!trustedProxiesDirty) return;
          setFieldValidation(trustedProxiesInput, trustedProxiesErrEl, validateTrustedProxiesInput(trustedProxiesInput.value));
        });
      }

      if (addAnyIPv4Btn && trustedProxiesInput) {
        addAnyIPv4Btn.addEventListener('click', function () {
          var tokens = splitTrustedProxyTokens(trustedProxiesInput.value);
          if (tokens.indexOf('0.0.0.0/0') < 0) {
            tokens.push('0.0.0.0/0');
            trustedProxiesInput.value = tokens.join(', ');
          }
          trustedProxiesTouched = true;
          trustedProxiesReset = false;
          setFieldValidation(trustedProxiesInput, trustedProxiesErrEl, validateTrustedProxiesInput(trustedProxiesInput.value));
          syncTrustedProxiesUI();
        });
      }

      if (resetTrustedProxiesBtn && trustedProxiesInput) {
        resetTrustedProxiesBtn.addEventListener('click', function () {
          trustedProxiesTouched = true;
          trustedProxiesReset = true;
          trustedProxiesInput.value = envTrustedBaselineText;
          setFieldValidation(trustedProxiesInput, trustedProxiesErrEl, '');
          syncTrustedProxiesUI();
          API.toast('已填入环境/默认白名单，点击保存后清除后台覆盖', 'info');
        });
      }

      ws.querySelectorAll('input[name="real_ip_header_mode"]').forEach(function (radio) {
        radio.addEventListener('change', function () {
          if (!radio.checked || !realIPInput || realIPInput.disabled) return;
          if (radio.value !== 'custom') {
            realIPInput.value = radio.value;
            setFieldValidation(realIPInput, realIPErrEl, '');
          } else {
            realIPInput.focus();
          }
        });
      });

      if (realIPInput) {
        realIPInput.addEventListener('input', function () {
          realIPDirty = true;
          setFieldValidation(realIPInput, realIPErrEl, '');
          syncRadioGroup('real_ip_header_mode', realIPInput.value.trim(), realIPPresets);
        });
        realIPInput.addEventListener('blur', function () {
          if (!realIPDirty || realIPInput.disabled) return;
          setFieldValidation(realIPInput, realIPErrEl, validateRealIPHeaderInput(realIPInput.value));
        });
      }

      function focusSystemTabError(inputEl) {
        settingsTab = 'system';
        ws.querySelectorAll('[data-stab]').forEach(function (b) { b.classList.toggle('active', b.getAttribute('data-stab') === 'system'); });
        ws.querySelectorAll('[data-spanel]').forEach(function (p) { p.hidden = p.getAttribute('data-spanel') !== 'system'; });
        if (saveBarEl) saveBarEl.style.display = 'flex';
        if (inputEl) inputEl.focus();
      }

      // 保存设置
      var form = document.getElementById('settings-form');
      var saveBtn = document.getElementById('btn-settings-save');
      form.addEventListener('submit', async function (e) {
        e.preventDefault();

        var rawThemeColor = colorInputEl ? colorInputEl.value.trim() : DEFAULT_THEME_COLOR;
        if (rawThemeColor !== '' && !HEX_COLOR_RE.test(rawThemeColor)) {
          setColorError('请输入合法的 6 位十六进制颜色，例如 #409eff');
          settingsTab = 'site';
          ws.querySelectorAll('[data-stab]').forEach(function (b) { b.classList.toggle('active', b.getAttribute('data-stab') === 'site'); });
          ws.querySelectorAll('[data-spanel]').forEach(function (p) { p.hidden = p.getAttribute('data-spanel') !== 'site'; });
          if (saveBarEl) saveBarEl.style.display = 'flex';
          colorInputEl.focus();
          API.toast('站点主色调格式无效，请使用 #RRGGBB 格式', 'warning');
          return;
        }
        setColorError('');

        var trustedProxiesErr = (!trustedProxiesReset && trustedProxiesInput) ? validateTrustedProxiesInput(trustedProxiesInput.value) : '';
        if (trustedProxiesErr) {
          setFieldValidation(trustedProxiesInput, trustedProxiesErrEl, trustedProxiesErr);
          focusSystemTabError(trustedProxiesInput);
          API.toast(trustedProxiesErr, 'warning');
          return;
        }
        var realIPHeaderErr = (realIPInput && !realIPInput.disabled) ? validateRealIPHeaderInput(realIPInput.value) : '';
        if (realIPHeaderErr) {
          setFieldValidation(realIPInput, realIPErrEl, realIPHeaderErr);
          focusSystemTabError(realIPInput);
          API.toast(realIPHeaderErr, 'warning');
          return;
        }

        var provider = providerSel.value;
        var nextCommentCfg = {};
        if (provider !== 'none' && provider !== 'builtin') {
          commentFieldsEl.querySelectorAll('[data-cf]').forEach(function (inp) {
            var v = inp.value.trim();
            if (v !== '') nextCommentCfg[inp.getAttribute('data-cf')] = v;
          });
        }

        var payload = {
          site_title: document.getElementById('s-title').value.trim(),
          site_subtitle: document.getElementById('s-sub').value.trim(),
          site_description: document.getElementById('s-desc').value.trim(),
          site_logo: document.getElementById('s-logo').value.trim(),
          site_favicon: document.getElementById('s-fav').value.trim(),
          og_default_image: document.getElementById('s-og').value.trim(),
          icp_number: document.getElementById('s-icp').value.trim(),
          footer_copyright: document.getElementById('s-copy').value.trim(),
          show_hero: document.getElementById('s-show-hero').checked,
          hero_image: document.getElementById('s-hero-img').value.trim(),
          site_founded_at: document.getElementById('s-founded').value.trim(),
          theme_color: rawThemeColor ? rawThemeColor.toLowerCase() : DEFAULT_THEME_COLOR,
          loading_animation: document.getElementById('s-loading-anim').value,
          author_name: document.getElementById('a-name').value.trim(),
          author_avatar: document.getElementById('a-avatar').value.trim(),
          author_cover: document.getElementById('a-cover').value.trim(),
          author_bio: document.getElementById('a-bio').value.trim(),
          author_job_title: document.getElementById('a-job-title').value.trim(),
          author_knows_about: document.getElementById('a-knows-about').value.split(/[,，]/).map(function (s) { return s.trim(); }).filter(Boolean),
          author_github: document.getElementById('a-github').value.trim(),
          author_qq: document.getElementById('a-qq').value.trim(),
          author_wechat: document.getElementById('a-wechat').value.trim(),
          author_same_as: sameAs.map(function (x) { return String(x || '').trim(); }).filter(Boolean),
          theme_default_mode: document.getElementById('r-theme').value,
          posts_per_page: Number(document.getElementById('r-ppp').value || 10),
          overdue_days: Number(document.getElementById('r-overdue').value || 0),
          tag_index_min_posts: Number(document.getElementById('r-tagmin').value || 3),
          feed_full_content: document.getElementById('r-feedfull').checked,
          google_site_verification: document.getElementById('r-gsv').value.trim(),
          bing_site_verification: document.getElementById('r-bsv').value.trim(),
          custom_head_html: document.getElementById('r-head').value,
          robots_txt: document.getElementById('r-robots').value,
          comment_provider: provider,
          comment_config_json: JSON.stringify(nextCommentCfg),
          comment_moderation: commentModerationVal,
          user_registration_enabled: Boolean(document.getElementById('u-reg-enabled') && document.getElementById('u-reg-enabled').checked),
          trusted_proxies: (!trustedProxiesInput || (!trustedProxiesTouched && trustedProxiesSource !== 'db')) ? undefined : (trustedProxiesReset ? '' : trustedProxiesInput.value.trim()),
          real_ip_header: (!realIPInput || realIPInput.disabled) ? undefined : (realIPInput.value.trim() || 'X-Forwarded-For'),
          ai_base_url: document.getElementById('ai-url').disabled ? undefined : document.getElementById('ai-url').value.trim(),
          ai_model: document.getElementById('ai-model').disabled ? undefined : document.getElementById('ai-model').value.trim(),
          ai_api_key: document.getElementById('ai-key').disabled ? '' : document.getElementById('ai-key').value.trim(),
          ai_api_key_clear: document.getElementById('ai-key-clear').value === '1'
        };

        API.setButtonLoading(saveBtn, true, '保存并重建中...');
        try {
          var res = await API.put('/api/settings', payload);
          appState.aiConfigured = Boolean(res.ai && res.ai.enabled);
          if (res.theme_palette) {
            applyAdminThemePalette(res.theme_palette);
          }
          API.toast((res.build && res.build.message) || '站点设置已保存并重建静态站', 'success');
          renderSettings(ws);
        } catch (err) {
          API.toast(err.message || '保存设置失败', 'error');
        } finally {
          API.setButtonLoading(saveBtn, false);
        }
      });
    } catch (err) {
      if (seq !== settingsLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      API.setContainerLoading(ws, false);
      ws.innerHTML = '<div class="card"><div class="empty-state">加载设置失败：' + esc(err.message) + '</div></div>';
    }
  }

  /* ==================== 路由分发 ==================== */

  function renderCurrentRoute() {
    if (!appState.authenticated) return;
    var ws = document.getElementById('workspace');
    var wsScroll = document.getElementById('workspace-scroll');
    var titleEl = document.getElementById('topbar-title');
    if (!ws) return;
    ws.dataset.routeSeq = String(++routeRenderSeq);
    API.setContainerLoading(ws, false);
    if (wsScroll) wsScroll.scrollTop = 0;

    if (EDITOR && typeof EDITOR.unmount === 'function') EDITOR.unmount();

    var hash = window.location.hash || '#dashboard';
    currentRouteHash = hash;
    var clean = hash.replace(/^#/, '');
    var parts = clean.split('/').filter(Boolean);
    var section = parts[0] || 'dashboard';

    var isEditorRoute =
      (section === 'posts' && (parts[1] === 'new' || (parts[1] && /^\d+$/.test(parts[1])))) ||
      (section === 'pages' && (parts[1] === 'new' || (parts[1] && /^\d+$/.test(parts[1]))));
    ws.classList.toggle('workspace-editor', Boolean(isEditorRoute));

    var activeNav = section;
    if (section === 'posts') activeNav = 'posts';
    if (section === 'pages') activeNav = 'pages';
    if (section === 'categories' || section === 'tags' || section === 'taxonomies') activeNav = 'taxonomies';
    document.querySelectorAll('.nav-item').forEach(function (el) {
      el.classList.toggle('active', el.getAttribute('data-nav') === activeNav);
    });

    if (section === 'posts' && parts[1] === 'new') {
      titleEl.textContent = '写文章';
      EDITOR.renderPostEditor(ws, 0, appState, navigate);
      return;
    }
    if (section === 'posts' && parts[1] && /^\d+$/.test(parts[1])) {
      titleEl.textContent = '编辑文章';
      EDITOR.renderPostEditor(ws, Number(parts[1]), appState, navigate);
      return;
    }
    if (section === 'pages' && parts[1] === 'new') {
      titleEl.textContent = '新建独立页';
      EDITOR.renderPageEditor(ws, 0, appState, navigate);
      return;
    }
    if (section === 'pages' && parts[1] && /^\d+$/.test(parts[1])) {
      titleEl.textContent = '编辑独立页';
      EDITOR.renderPageEditor(ws, Number(parts[1]), appState, navigate);
      return;
    }

    switch (section) {
      case 'analytics':
        titleEl.textContent = '流量分析';
        window.ZBlogAnalytics.renderAnalyticsView(ws, appState);
        break;
      case 'posts':
        titleEl.textContent = '文章管理';
        renderPostsList(ws);
        break;
      case 'pages':
        titleEl.textContent = '页面管理';
        renderPagesView(ws);
        break;
      case 'taxonomies':
        titleEl.textContent = '分类标签';
        renderTaxonomiesView(ws, parts[1] === 'tags' ? 'tags' : (parts[1] === 'categories' ? 'categories' : null));
        break;
      case 'categories':
        titleEl.textContent = '分类标签';
        renderTaxonomiesView(ws, 'categories');
        break;
      case 'tags':
        titleEl.textContent = '分类标签';
        renderTaxonomiesView(ws, 'tags');
        break;
      case 'comments':
        titleEl.textContent = '评论管理';
        window.ZBlogComments.renderCommentsView(ws, appState);
        break;
      case 'users':
        titleEl.textContent = '用户管理';
        window.ZBlogUsers.renderUsersView(ws, appState);
        break;
      case 'media':
        titleEl.textContent = '媒体资源';
        renderMediaLibrary(ws);
        break;
      case 'nav':
        titleEl.textContent = '顶部导航';
        window.ZBlogNav.renderNavManager(ws);
        break;
      case 'notifications':
        titleEl.textContent = '通知管理';
        window.ZBlogNotifications.renderNotificationsView(ws);
        break;
      case 'links':
        titleEl.textContent = '友情链接';
        renderLinksView(ws);
        break;
      case 'settings':
        titleEl.textContent = '站点设置';
        renderSettings(ws);
        break;
      default:
        titleEl.textContent = '数据概览';
        renderDashboard(ws);
        break;
    }
  }

  async function boot() {
    API.setOnUnauthorized(function () {
      if (EDITOR && typeof EDITOR.unmount === 'function') EDITOR.unmount();
      appState.authenticated = false;
      renderLoginPage();
    });

    window.addEventListener('zblog:route-synced', function (ev) {
      if (ev && ev.detail && ev.detail.hash) {
        currentRouteHash = ev.detail.hash;
      }
    });

    window.addEventListener('hashchange', async function (e) {
      if (!appState.authenticated) return;
      if (ignoringHashRevert) {
        ignoringHashRevert = false;
        return;
      }
      var nextHash = window.location.hash || '#dashboard';
      var prevHash = currentRouteHash;
      if (e && e.oldURL) {
        var idx = e.oldURL.indexOf('#');
        prevHash = idx >= 0 ? e.oldURL.slice(idx) : '#dashboard';
      }
      if (nextHash !== prevHash && EDITOR && typeof EDITOR.isDirty === 'function' && EDITOR.isDirty()) {
        var ok = typeof EDITOR.confirmLeaveIfDirty === 'function'
          ? await EDITOR.confirmLeaveIfDirty()
          : true;
        if (!ok) {
          ignoringHashRevert = true;
          window.location.hash = prevHash;
          return;
        }
      }
      renderCurrentRoute();
    });

    try {
      await refreshStatus();
      if (appState.setupRequired) {
        renderSetupPage();
      } else if (!appState.authenticated) {
        renderLoginPage();
      } else {
        renderShell();
      }
    } catch (err) {
      var root = document.getElementById('app');
      root.innerHTML = '<div class="auth-main"><div class="auth-card"><h1 class="auth-title">无法连接后台服务</h1><p class="auth-sub">' + esc(err.message) + '</p><button type="button" class="btn btn-primary" id="btn-boot-retry">重试</button></div></div>';
      var retryBtn = document.getElementById('btn-boot-retry');
      if (retryBtn) retryBtn.addEventListener('click', function () { window.location.reload(); });
    }
  }

  document.addEventListener('DOMContentLoaded', boot);
})();
