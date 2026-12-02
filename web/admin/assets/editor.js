/* zBlog 创作台与编辑器集成模块：共享 Typecho 三标签创作台、本地草稿恢复、脏状态守卫、文章与独立页编辑器 */
(function () {
  'use strict';

  var API = window.ZBlogAPI;
  var ICONS = window.ZBlogIcons;
  var esc = API.escapeHTML;

  var SIDEBAR_COLLAPSE_KEY = 'zblog-editor-sidebar-collapsed';
  var DRAFT_KEY_PREFIX = 'zblog-editor-draft:';
  var SLUG_RE = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

  var RESERVED_PAGE_SLUGS = {
    posts: true,
    categories: true,
    tags: true,
    page: true,
    archives: true,
    search: true,
    account: true,
    assets: true,
    uploads: true,
    api: true,
    healthz: true,
    'robots.txt': true,
    'sitemap.xml': true,
    'rss.xml': true,
    'atom.xml': true,
    '404.html': true,
    'index.html': true,
    'favicon.ico': true
  };

  var activeSession = null;

  function isDirty() {
    return Boolean(activeSession && activeSession.dirty);
  }

  function confirmLeaveIfDirty() {
    if (!isDirty()) return Promise.resolve(true);
    return API.confirmDialog({
      title: '确认离开编辑页面',
      message: '当前有尚未保存到服务端的修改，离开后未提交的内容可能会丢失。确定离开吗？',
      confirmText: '离开页面',
      cancelText: '继续编辑',
      danger: true
    });
  }

  function unmount() {
    if (!activeSession) return;
    if (activeSession.draftTimer) {
      clearTimeout(activeSession.draftTimer);
      activeSession.draftTimer = null;
    }
    if (activeSession.onBeforeUnload) {
      window.removeEventListener('beforeunload', activeSession.onBeforeUnload);
      activeSession.onBeforeUnload = null;
    }
    if (activeSession.onUnmount && typeof activeSession.onUnmount === 'function') {
      try {
        activeSession.onUnmount();
      } catch (_) {}
    }
    if (activeSession.mdEditor && typeof activeSession.mdEditor.destroy === 'function') {
      try {
        activeSession.mdEditor.destroy();
      } catch (_) {}
      activeSession.mdEditor = null;
    }
    activeSession = null;
  }

  function readSidebarCollapsed() {
    try {
      return localStorage.getItem(SIDEBAR_COLLAPSE_KEY) === '1';
    } catch (_) {
      return false;
    }
  }

  function writeSidebarCollapsed(collapsed) {
    try {
      localStorage.setItem(SIDEBAR_COLLAPSE_KEY, collapsed ? '1' : '0');
    } catch (_) {}
  }

  function buildDraftKey(kind, id) {
    return DRAFT_KEY_PREFIX + kind + ':' + (id ? String(id) : 'new');
  }

  function readLocalDraft(key) {
    try {
      var raw = localStorage.getItem(key);
      if (!raw) return null;
      var parsed = JSON.parse(raw);
      return parsed && typeof parsed === 'object' ? parsed : null;
    } catch (_) {
      return null;
    }
  }

  function writeLocalDraft(key, data) {
    try {
      localStorage.setItem(key, JSON.stringify(data));
    } catch (_) {}
  }

  function removeLocalDraft(key) {
    try {
      localStorage.removeItem(key);
    } catch (_) {}
  }

  function pad2(n) {
    return n < 10 ? '0' + n : String(n);
  }

  function toDatetimeLocalValue(iso) {
    if (!iso) return '';
    var d = new Date(iso);
    if (isNaN(d.getTime())) return '';
    return d.getFullYear() + '-' + pad2(d.getMonth() + 1) + '-' + pad2(d.getDate()) +
      'T' + pad2(d.getHours()) + ':' + pad2(d.getMinutes());
  }

  function currentDatetimeLocalValue() {
    return toDatetimeLocalValue(new Date().toISOString());
  }

  function datetimeLocalToRFC3339(localStr) {
    var val = String(localStr || '').trim();
    if (!val) return '';
    var d = new Date(val);
    if (isNaN(d.getTime())) return '';
    return d.toISOString();
  }

  function getReservedAdminSegment(appState) {
    var base = String((appState && appState.adminPath) || API.adminBase || '/admin').trim();
    base = base.replace(/^\/+/, '').toLowerCase();
    var idx = base.indexOf('/');
    return idx >= 0 ? base.slice(0, idx) : base;
  }

  function isReservedPageSlug(slug, appState) {
    var s = String(slug || '').trim().toLowerCase();
    if (!s) return false;
    if (RESERVED_PAGE_SLUGS[s]) return true;
    var adminSeg = getReservedAdminSegment(appState);
    return Boolean(adminSeg && s === adminSeg);
  }

  /* ==================== 媒体库选择弹窗（供设置页与编辑器共用） ==================== */

  function openMediaPickerModal(onPick) {
    var page = 1;
    var overlay = API.openModal({
      title: '从媒体库选择图片',
      large: true,
      body:
        '<div style="display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:14px;flex-wrap:wrap;">' +
          '<span class="form-hint" style="margin:0;">点击任意图片即可选用，也可直接上传新图片</span>' +
          '<label class="btn btn-sm">' + ICONS.svg('upload') + '<span>上传新图片</span>' +
            '<input id="picker-upload-input" name="picker_upload" type="file" accept="image/jpeg,image/png,image/webp,image/gif" hidden data-picker-upload>' +
          '</label>' +
        '</div>' +
        '<div data-picker-grid class="media-grid"><div class="boot-loading" style="min-height:140px;grid-column:1/-1;"><span class="spinner"></span><span>加载中...</span></div></div>' +
        '<div data-picker-pager style="display:flex;justify-content:flex-end;gap:8px;margin-top:14px;"></div>'
    });
    if (!overlay) return;

    var gridEl = overlay.querySelector('[data-picker-grid]');
    var pagerEl = overlay.querySelector('[data-picker-pager]');
    var uploadInput = overlay.querySelector('[data-picker-upload]');

    async function load() {
      gridEl.innerHTML = '<div class="boot-loading" style="min-height:140px;grid-column:1/-1;"><span class="spinner"></span><span>加载媒体库...</span></div>';
      try {
        var res = await API.get('/api/media?type=image&page=' + page + '&page_size=12');
        var items = res.items || [];
        if (items.length === 0) {
          gridEl.innerHTML = '<div class="empty-state" style="grid-column:1/-1;">' + ICONS.svg('image', 'icon-xl') + '<div class="empty-state-title">暂无图片资源</div><div>点击右上角上传第一张图片</div></div>';
          pagerEl.innerHTML = '';
          return;
        }
        gridEl.innerHTML = items.map(function (m) {
          return '<div class="media-card" style="cursor:pointer;" data-pick-id="' + m.id + '">' +
            API.renderMediaThumbHTML(m, 'card') +
            '<div class="media-body">' +
              '<div class="media-name" title="' + esc(m.filename) + '">' + esc(m.filename) + '</div>' +
              '<div class="media-meta">' + esc(API.formatMediaMeta(m)) + '</div>' +
            '</div>' +
          '</div>';
        }).join('');

        gridEl.querySelectorAll('[data-pick-id]').forEach(function (card) {
          card.addEventListener('click', function () {
            var id = Number(card.getAttribute('data-pick-id'));
            var found = items.find(function (x) { return x.id === id; });
            if (found) {
              API.closeModal();
              onPick(found);
            }
          });
        });

        pagerEl.innerHTML =
          '<button type="button" class="btn btn-sm" data-p-prev ' + (page <= 1 ? 'disabled' : '') + '>上一页</button>' +
          '<span style="align-self:center;font-size:12px;color:var(--text-muted);">第 ' + page + ' / ' + Math.max(1, res.total_pages || 1) + ' 页</span>' +
          '<button type="button" class="btn btn-sm" data-p-next ' + (page >= (res.total_pages || 1) ? 'disabled' : '') + '>下一页</button>';

        var prevBtn = pagerEl.querySelector('[data-p-prev]');
        var nextBtn = pagerEl.querySelector('[data-p-next]');
        if (prevBtn) prevBtn.addEventListener('click', function () { page--; load(); });
        if (nextBtn) nextBtn.addEventListener('click', function () { page++; load(); });
      } catch (err) {
        gridEl.innerHTML = '<div class="empty-state" style="grid-column:1/-1;">加载失败：' + esc(err.message) + '</div>';
      }
    }

    uploadInput.addEventListener('change', async function () {
      var file = uploadInput.files && uploadInput.files[0];
      if (!file) return;
      try {
        API.toast('正在上传并优化图片...', 'info');
        var media = await API.uploadMediaFile(file);
        API.toast('上传成功', 'success');
        API.closeModal();
        onPick(media);
      } catch (err) {
        API.toast(err.message || '上传失败', 'error');
      } finally {
        uploadInput.value = '';
      }
    });

    load();
  }

  /* ==================== 共享 Typecho 风格创作台骨架 ==================== */

  function mountStudio(container, cfg) {
    unmount();

    var sidebarCollapsed = readSidebarCollapsed();
    var initialDraftKey = buildDraftKey(cfg.kind, cfg.entityId);
    var currentStatus = cfg.status || 'draft';
    var currentEntityId = cfg.entityId || 0;
    var publishText = currentStatus === 'published' ? '更新并静态化' : '发布并静态化';

    container.innerHTML =
      '<div class="te-topbar">' +
        '<div class="te-topbar-left">' +
          '<button type="button" class="btn btn-ghost" id="btn-editor-back">' + ICONS.svg('arrow-left') + '<span>返回列表</span></button>' +
          '<span class="badge ' + (currentStatus === 'published' ? 'badge-success' : '') + '" id="editor-status-badge">' + (currentStatus === 'published' ? '已发布' : '草稿') + '</span>' +
          '<span class="te-sync-indicator ' + (currentStatus === 'published' ? 'is-saved' : 'is-draft') + '" id="te-sync-indicator">' +
            (currentStatus === 'published' ? '已与服务端同步' : '草稿未修改') +
          '</span>' +
        '</div>' +
        '<div class="te-topbar-right">' +
          '<button type="button" class="btn btn-ghost btn-icon" id="btn-te-sidebar-toggle" aria-expanded="' + (!sidebarCollapsed ? 'true' : 'false') + '" aria-label="' + (sidebarCollapsed ? '展开创作侧栏' : '收起创作侧栏') + '" title="' + (sidebarCollapsed ? '展开创作侧栏' : '收起创作侧栏') + '">' +
            ICONS.svg(sidebarCollapsed ? 'panel-right-open' : 'panel-right-close') +
          '</button>' +
          '<button type="button" class="btn" id="btn-save-draft">保存草稿</button>' +
          '<button type="button" class="btn" id="btn-preview-post">' + ICONS.svg('eye') + '<span>草稿预览</span></button>' +
          '<button type="button" class="btn btn-primary" id="btn-publish-post">' + ICONS.svg('check') + '<span>' + publishText + '</span></button>' +
        '</div>' +
      '</div>' +

      '<div id="te-recovery-slot"></div>' +

      '<div class="te-studio' + (sidebarCollapsed ? ' is-sidebar-collapsed' : '') + '" id="te-studio">' +
        '<div class="te-main">' +
          '<div class="te-header-box">' +
            '<input type="text" id="' + cfg.ids.title + '" class="te-title-input" placeholder="' + esc(cfg.titlePlaceholder) + '" value="' + esc(cfg.title) + '">' +
            '<div id="' + cfg.ids.titleErr + '" class="form-error" hidden></div>' +
            '<div class="te-permalink">' +
              '<span class="te-permalink-prefix">' + esc(cfg.permalinkPrefix) + '</span>' +
              '<input type="text" id="' + cfg.ids.slug + '" class="te-permalink-input" placeholder="' + esc(cfg.slugPlaceholder) + '" value="' + esc(cfg.slug) + '">' +
              '<span>' + esc(cfg.permalinkSuffix || '/') + '</span>' +
              '<div class="te-permalink-actions">' +
                '<button type="button" class="btn btn-sm btn-ghost" id="btn-gen-slug">由标题生成</button>' +
                '<button type="button" class="btn btn-sm btn-ghost" id="btn-copy-permalink"' + (currentStatus === 'published' && cfg.slug ? '' : ' hidden') + '>' + ICONS.svg('copy') + '<span>复制链接</span></button>' +
              '</div>' +
            '</div>' +
            '<div id="' + cfg.ids.slugErr + '" class="form-error" hidden></div>' +
            (cfg.headerExtraHTML || '') +
          '</div>' +
          '<div id="te-md-mount"></div>' +
        '</div>' +

        '<aside class="te-sidebar" aria-label="创作辅助侧栏">' +
          '<div class="te-side-tabs" role="tablist" aria-label="侧栏面板">' +
            '<button type="button" class="te-side-tab" role="tab" id="te-tab-btn-options" aria-selected="true" aria-controls="te-tab-panel-options" data-te-tab="options">' +
              ICONS.svg('sliders') + '<span>选项</span>' +
            '</button>' +
            '<button type="button" class="te-side-tab" role="tab" id="te-tab-btn-attach" aria-selected="false" aria-controls="te-tab-panel-attach" tabindex="-1" data-te-tab="attach">' +
              ICONS.svg('paperclip') + '<span>附件</span><span class="te-side-badge" id="te-attach-badge">0</span>' +
            '</button>' +
            '<button type="button" class="te-side-tab" role="tab" id="te-tab-btn-toc" aria-selected="false" aria-controls="te-tab-panel-toc" tabindex="-1" data-te-tab="toc">' +
              ICONS.svg('list-tree') + '<span>大纲</span><span class="te-side-badge" id="te-toc-badge">0</span>' +
            '</button>' +
          '</div>' +

          '<div class="te-side-panel" role="tabpanel" id="te-tab-panel-options" aria-labelledby="te-tab-btn-options">' +
            cfg.optionsHTML +
          '</div>' +

          '<div class="te-side-panel" role="tabpanel" id="te-tab-panel-attach" aria-labelledby="te-tab-btn-attach" hidden>' +
            '<div class="te-attach-dropzone" id="te-attach-dropzone" tabindex="0" role="button" aria-label="点击或拖拽文件批量上传附件">' +
              ICONS.svg('upload') +
              '<div style="font-weight:500;color:var(--text-primary);margin-top:4px;">点击或拖拽文件批量上传</div>' +
              '<div class="form-hint" style="margin-top:2px;">支持压缩包 / 软件包 / 音视频 / 图片 / 文档等，上限 ' + API.getMaxUploadMB() + ' MB</div>' +
              '<input type="file" id="te-attach-upload" multiple hidden>' +
            '</div>' +
            '<div class="te-attach-progress" id="te-attach-progress" hidden>' +
              '<div class="te-attach-progress-head">' +
                '<span class="te-attach-progress-name" id="te-attach-progress-name" role="status" aria-live="polite">准备上传...</span>' +
                '<span class="te-attach-progress-pct" id="te-attach-progress-pct">0%</span>' +
              '</div>' +
              '<progress class="z-progress" id="te-attach-progress-bar" max="100" value="0" aria-label="附件上传进度"></progress>' +
            '</div>' +
            '<div class="te-attach-filter">' +
              '<input type="search" id="te-attach-filter" class="input" placeholder="按文件名筛选当前页附件...">' +
            '</div>' +
            '<div class="te-attach-list" id="te-attach-list">' +
              '<div class="boot-loading" style="min-height:120px;"><span class="spinner"></span><span>加载附件中...</span></div>' +
            '</div>' +
            '<div class="te-attach-pager" id="te-attach-pager"></div>' +
          '</div>' +

          '<div class="te-side-panel" role="tabpanel" id="te-tab-panel-toc" aria-labelledby="te-tab-btn-toc" hidden>' +
            '<div class="te-toc-list" id="te-toc-list">' +
              '<div class="te-toc-empty">暂无目录大纲（正文中使用 ## ~ #### 标题即可自动生成）</div>' +
            '</div>' +
          '</div>' +
        '</aside>' +
      '</div>';

    var studioEl = document.getElementById('te-studio');
    var titleEl = document.getElementById(cfg.ids.title);
    var slugEl = document.getElementById(cfg.ids.slug);
    var titleErrEl = document.getElementById(cfg.ids.titleErr);
    var slugErrEl = document.getElementById(cfg.ids.slugErr);
    var statusBadgeEl = document.getElementById('editor-status-badge');
    var syncIndEl = document.getElementById('te-sync-indicator');
    var recoverySlotEl = document.getElementById('te-recovery-slot');
    var sidebarToggleBtn = document.getElementById('btn-te-sidebar-toggle');
    var draftBtn = document.getElementById('btn-save-draft');
    var previewBtn = document.getElementById('btn-preview-post');
    var publishBtn = document.getElementById('btn-publish-post');
    var copyPermalinkBtn = document.getElementById('btn-copy-permalink');
    var attachBadgeEl = document.getElementById('te-attach-badge');
    var attachListEl = document.getElementById('te-attach-list');
    var attachPagerEl = document.getElementById('te-attach-pager');
    var attachFilterEl = document.getElementById('te-attach-filter');
    var attachDropzoneEl = document.getElementById('te-attach-dropzone');
    var attachUploadInput = document.getElementById('te-attach-upload');
    var attachProgressEl = document.getElementById('te-attach-progress');
    var attachProgressNameEl = document.getElementById('te-attach-progress-name');
    var attachProgressPctEl = document.getElementById('te-attach-progress-pct');
    var attachProgressBarEl = document.getElementById('te-attach-progress-bar');
    var tocBadgeEl = document.getElementById('te-toc-badge');
    var tocListEl = document.getElementById('te-toc-list');
    var mdMountEl = document.getElementById('te-md-mount');

    var session = {
      dirty: false,
      mdEditor: null,
      onBeforeUnload: null,
      onUnmount: cfg.onUnmount || null,
      draftTimer: null
    };
    activeSession = session;

    function getCurrentDraftKey() {
      return buildDraftKey(cfg.kind, currentEntityId);
    }

    function updateSyncIndicator(stateName, text) {
      if (!syncIndEl) return;
      syncIndEl.className = 'te-sync-indicator ' + stateName;
      syncIndEl.textContent = text;
    }

    function updatePermalinkActions() {
      if (!copyPermalinkBtn) return;
      var slugVal = slugEl.value.trim();
      copyPermalinkBtn.hidden = !(currentStatus === 'published' && slugVal);
    }

    // 侧栏折叠开关（持久化 zblog-editor-sidebar-collapsed）
    sidebarToggleBtn.addEventListener('click', function () {
      var collapsed = !studioEl.classList.contains('is-sidebar-collapsed');
      studioEl.classList.toggle('is-sidebar-collapsed', collapsed);
      writeSidebarCollapsed(collapsed);
      sidebarToggleBtn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
      var label = collapsed ? '展开创作侧栏' : '收起创作侧栏';
      sidebarToggleBtn.setAttribute('aria-label', label);
      sidebarToggleBtn.setAttribute('title', label);
      sidebarToggleBtn.innerHTML = ICONS.svg(collapsed ? 'panel-right-open' : 'panel-right-close');
    });

    // 三标签切换与键盘方向键支持
    var tabBtns = Array.prototype.slice.call(studioEl.querySelectorAll('.te-side-tab'));
    var tabPanels = {
      options: document.getElementById('te-tab-panel-options'),
      attach: document.getElementById('te-tab-panel-attach'),
      toc: document.getElementById('te-tab-panel-toc')
    };

    function activateSideTab(tabName) {
      tabBtns.forEach(function (btn) {
        var active = btn.getAttribute('data-te-tab') === tabName;
        btn.setAttribute('aria-selected', active ? 'true' : 'false');
        btn.setAttribute('tabindex', active ? '0' : '-1');
      });
      Object.keys(tabPanels).forEach(function (key) {
        if (tabPanels[key]) {
          tabPanels[key].hidden = key !== tabName;
        }
      });
    }

    tabBtns.forEach(function (btn, idx) {
      btn.addEventListener('click', function () {
        activateSideTab(btn.getAttribute('data-te-tab'));
      });
      btn.addEventListener('keydown', function (e) {
        var nextIdx = -1;
        if (e.key === 'ArrowRight') nextIdx = (idx + 1) % tabBtns.length;
        else if (e.key === 'ArrowLeft') nextIdx = (idx - 1 + tabBtns.length) % tabBtns.length;
        else if (e.key === 'Home') nextIdx = 0;
        else if (e.key === 'End') nextIdx = tabBtns.length - 1;
        if (nextIdx >= 0) {
          e.preventDefault();
          var target = tabBtns[nextIdx];
          activateSideTab(target.getAttribute('data-te-tab'));
          target.focus();
        }
      });
    });

    // 大纲实时渲染（接收 /api/markdown/preview 返回的 res.toc）
    function normalizeHeadingKey(raw) {
      return String(raw || '').replace(/\s+/g, ' ').trim().toLowerCase();
    }

    function renderToc(tocItems) {
      var list = Array.isArray(tocItems) ? tocItems : [];
      tocBadgeEl.textContent = String(list.length);
      if (list.length === 0) {
        tocListEl.innerHTML = '<div class="te-toc-empty">暂无目录大纲（正文中使用 ## ~ #### 标题即可自动生成）</div>';
        return;
      }
      var occMap = {};
      tocListEl.innerHTML = list.map(function (item) {
        var level = Math.min(4, Math.max(2, Number(item.level || 2)));
        var rawText = String(item.text || '');
        var normKey = normalizeHeadingKey(rawText);
        var occ = Object.prototype.hasOwnProperty.call(occMap, normKey) ? occMap[normKey] : 0;
        occMap[normKey] = occ + 1;
        return '<button type="button" class="te-toc-item te-toc-l' + level + '" data-toc-occ="' + occ + '" data-toc-id="' + esc(item.id || '') + '" data-toc-text="' + esc(rawText) + '" title="' + esc(rawText) + '">' +
          esc(rawText) +
        '</button>';
      }).join('');

      var tocBtns = tocListEl.querySelectorAll('.te-toc-item');
      tocBtns.forEach(function (btn) {
        btn.addEventListener('click', function () {
          tocBtns.forEach(function (b) { b.classList.toggle('is-active', b === btn); });
          if (!session.mdEditor || typeof session.mdEditor.jumpToHeading !== 'function') return;
          var text = btn.getAttribute('data-toc-text') || '';
          var id = btn.getAttribute('data-toc-id') || '';
          var occ = Number(btn.getAttribute('data-toc-occ') || 0);
          session.mdEditor.jumpToHeading(text, id, occ);
        });
      });
    }

    // 附件抽屉：分页加载、过滤、批量上传、插入/封面/复制/删除
    var attachState = {
      page: 1,
      pageSize: 20,
      total: 0,
      totalPages: 1,
      items: [],
      filter: '',
      uploading: false
    };

    function renderAttachments() {
      attachBadgeEl.textContent = String(attachState.total || 0);
      var keyword = attachState.filter.trim().toLowerCase();
      var visible = attachState.items.filter(function (m) {
        if (!keyword) return true;
        var name = String(m.filename || '').toLowerCase();
        var alt = String(m.alt_text || '').toLowerCase();
        return name.indexOf(keyword) !== -1 || alt.indexOf(keyword) !== -1;
      });

      if (attachState.items.length === 0) {
        attachListEl.innerHTML = '<div class="te-toc-empty">媒体库暂无附件，可直接拖入上方区域上传</div>';
      } else if (visible.length === 0) {
        attachListEl.innerHTML = '<div class="te-toc-empty">当前页没有匹配「' + esc(attachState.filter) + '」的附件</div>';
      } else {
        attachListEl.innerHTML = visible.map(function (m) {
          var isImg = API.isImageMedia(m);
          var isAV = API.isPlayableVideoMedia(m) || API.isPlayableAudioMedia(m);
          var coverBtnHTML = '';
          if (cfg.supportsCover && isImg) {
            var isCover = typeof cfg.hasCoverMedia === 'function' && cfg.hasCoverMedia(m);
            coverBtnHTML = isCover
              ? '<button type="button" class="btn btn-sm" disabled>' + ICONS.svg('check') + '<span>已设封面</span></button>'
              : '<button type="button" class="btn btn-sm" data-attach-cover="' + m.id + '">封面</button>';
          }
          var linkBtnHTML = isAV
            ? '<button type="button" class="btn btn-sm btn-ghost" data-attach-link="' + m.id + '" title="仅插入下载链接">链接</button>'
            : '';
          return '<div class="te-attach-item">' +
            API.renderMediaThumbHTML(m, 'attach') +
            '<div class="te-attach-info">' +
              '<div class="te-attach-name" title="' + esc(m.filename) + '">' + esc(m.filename) + '</div>' +
              '<div class="te-attach-meta">' + esc(API.formatMediaMeta(m)) + '</div>' +
              '<div class="te-attach-ops">' +
                '<button type="button" class="btn btn-sm" data-attach-insert="' + m.id + '">插入</button>' +
                coverBtnHTML +
                linkBtnHTML +
                '<button type="button" class="btn btn-sm btn-ghost" data-attach-copy="' + m.id + '">复制</button>' +
                '<button type="button" class="btn btn-sm btn-danger" data-attach-del="' + m.id + '">删除</button>' +
              '</div>' +
            '</div>' +
          '</div>';
        }).join('');

        attachListEl.querySelectorAll('[data-attach-insert]').forEach(function (btn) {
          btn.addEventListener('click', function () {
            var id = Number(btn.getAttribute('data-attach-insert'));
            var m = attachState.items.find(function (x) { return x.id === id; });
            if (m && session.mdEditor) {
              session.mdEditor.insertMedia(m);
              API.toast(API.isImageMedia(m) ? '已插入图片到正文' : '已插入附件到正文', 'success');
            }
          });
        });

        attachListEl.querySelectorAll('[data-attach-link]').forEach(function (btn) {
          btn.addEventListener('click', function () {
            var id = Number(btn.getAttribute('data-attach-link'));
            var m = attachState.items.find(function (x) { return x.id === id; });
            if (m && session.mdEditor) {
              session.mdEditor.insertMedia(m, { asLink: true });
              API.toast('已插入附件下载链接到正文', 'success');
            }
          });
        });

        attachListEl.querySelectorAll('[data-attach-cover]').forEach(function (btn) {
          btn.addEventListener('click', function () {
            var id = Number(btn.getAttribute('data-attach-cover'));
            var m = attachState.items.find(function (x) { return x.id === id; });
            if (m && typeof cfg.onPickAttachmentAsCover === 'function') {
              cfg.onPickAttachmentAsCover(m);
              renderAttachments();
            }
          });
        });

        attachListEl.querySelectorAll('[data-attach-copy]').forEach(function (btn) {
          btn.addEventListener('click', function () {
            var id = Number(btn.getAttribute('data-attach-copy'));
            var m = attachState.items.find(function (x) { return x.id === id; });
            if (m) API.copyText(m.url, '已复制附件路径');
          });
        });

        attachListEl.querySelectorAll('[data-attach-del]').forEach(function (btn) {
          btn.addEventListener('click', async function () {
            var id = Number(btn.getAttribute('data-attach-del'));
            var m = attachState.items.find(function (x) { return x.id === id; });
            if (!m) return;
            var ok = await API.confirmDialog({
              title: '删除附件',
              message: '确认永久删除附件「' + m.filename + '」吗？若正被文章或独立页引用将被阻止。',
              confirmText: '确认删除',
              danger: true
            });
            if (!ok) return;
            try {
              await API.del('/api/media/' + id);
              API.toast('附件已删除', 'success');
              var nextPage = attachState.items.length === 1 && attachState.page > 1
                ? attachState.page - 1
                : attachState.page;
              loadAttachments(nextPage);
            } catch (err) {
              API.toast(err.message || '删除失败', 'error');
            }
          });
        });
      }

      if (attachState.totalPages > 1) {
        attachPagerEl.style.display = '';
        attachPagerEl.innerHTML =
          '<button type="button" class="btn btn-sm" data-att-prev ' + (attachState.page <= 1 ? 'disabled' : '') + '>上一页</button>' +
          '<span style="font-size:12px;color:var(--text-muted);">第 ' + attachState.page + ' / ' + attachState.totalPages + ' 页</span>' +
          '<button type="button" class="btn btn-sm" data-att-next ' + (attachState.page >= attachState.totalPages ? 'disabled' : '') + '>下一页</button>';
        var prevBtn = attachPagerEl.querySelector('[data-att-prev]');
        var nextBtn = attachPagerEl.querySelector('[data-att-next]');
        if (prevBtn) prevBtn.addEventListener('click', function () { loadAttachments(attachState.page - 1); });
        if (nextBtn) nextBtn.addEventListener('click', function () { loadAttachments(attachState.page + 1); });
      } else {
        attachPagerEl.style.display = 'none';
        attachPagerEl.innerHTML = '';
      }
    }

    var attachLoadSeq = 0;

    async function loadAttachments(pageNum) {
      var seq = ++attachLoadSeq;
      attachState.page = Math.max(1, pageNum || 1);
      API.setContainerLoading(attachListEl, true, '加载附件库...');
      try {
        var res = await API.get('/api/media?page=' + attachState.page + '&page_size=' + attachState.pageSize);
        if (seq !== attachLoadSeq || !activeSession || activeSession !== session) return;
        API.setContainerLoading(attachListEl, false);
        attachState.items = Array.isArray(res.items) ? res.items : [];
        attachState.total = Number(res.total || 0);
        attachState.totalPages = Math.max(1, Number(res.total_pages || 1));
        renderAttachments();
        API.animateEnter(attachListEl);
      } catch (err) {
        if (seq !== attachLoadSeq || !activeSession || activeSession !== session) return;
        API.setContainerLoading(attachListEl, false);
        attachListEl.innerHTML = '<div class="te-toc-empty">加载附件失败：' + esc(err.message || '未知错误') + '</div>';
      }
    }

    function prependUploadedMedia(media) {
      if (!media || !media.id) return;
      var exists = attachState.items.some(function (x) { return x.id === media.id; });
      attachState.items = [media].concat(attachState.items.filter(function (x) { return x.id !== media.id; }));
      if (!exists) {
        attachState.total = (attachState.total || 0) + 1;
      }
      renderAttachments();
    }

    async function uploadAttachmentFiles(fileList) {
      var files = Array.prototype.slice.call(fileList || []);
      if (files.length === 0 || attachState.uploading) return;
      attachState.uploading = true;
      var okCount = 0;
      attachProgressEl.hidden = false;

      for (var i = 0; i < files.length; i++) {
        if (!activeSession || activeSession !== session) break;
        var f = files[i];
        attachProgressNameEl.textContent = '(' + (i + 1) + '/' + files.length + ') ' + f.name;
        attachProgressPctEl.textContent = '0%';
        attachProgressBarEl.max = 100;
        attachProgressBarEl.value = 0;
        try {
          var uploaded = await API.uploadMediaFile(f, '', function (p) {
            if (!activeSession || activeSession !== session) return;
            if (p.processing) {
              attachProgressBarEl.removeAttribute('value');
              attachProgressPctEl.textContent = '校验存储中...';
            } else if (p.determinate) {
              attachProgressBarEl.max = 100;
              attachProgressBarEl.value = p.percent;
              attachProgressPctEl.textContent = p.percent + '%';
            } else {
              attachProgressBarEl.removeAttribute('value');
              attachProgressPctEl.textContent = API.formatBytes(p.loaded);
            }
          });
          prependUploadedMedia(uploaded);
          okCount++;
        } catch (err) {
          API.toast(f.name + '：' + (err.message || '上传失败'), 'error');
        }
      }

      attachState.uploading = false;
      if (activeSession && activeSession === session) {
        attachProgressEl.hidden = true;
      }
      if (okCount > 0) {
        API.toast('成功上传 ' + okCount + ' 个附件', 'success');
      }
    }

    attachDropzoneEl.addEventListener('click', function () {
      attachUploadInput.click();
    });
    attachDropzoneEl.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        attachUploadInput.click();
      }
    });
    attachUploadInput.addEventListener('change', function () {
      uploadAttachmentFiles(attachUploadInput.files);
      attachUploadInput.value = '';
    });
    attachDropzoneEl.addEventListener('dragover', function (e) {
      e.preventDefault();
      attachDropzoneEl.classList.add('drag-over');
    });
    attachDropzoneEl.addEventListener('dragleave', function () {
      attachDropzoneEl.classList.remove('drag-over');
    });
    attachDropzoneEl.addEventListener('drop', function (e) {
      e.preventDefault();
      attachDropzoneEl.classList.remove('drag-over');
      uploadAttachmentFiles(e.dataTransfer && e.dataTransfer.files);
    });
    attachFilterEl.addEventListener('input', function () {
      attachState.filter = attachFilterEl.value || '';
      renderAttachments();
    });

    // 初始化 Markdown 编辑器组件（window.ZBlogMdEditor）
    var mdEditor = window.ZBlogMdEditor.create(mdMountEl, {
      textareaId: cfg.ids.content,
      initialValue: cfg.contentMD || '',
      placeholder: cfg.contentPlaceholder,
      publishLabel: publishText,
      getDownloadTitle: function () {
        return titleEl.value.trim() || slugEl.value.trim() || cfg.defaultDownloadTitle;
      },
      onChange: function () {
        evaluateDirtyAndAutosave();
      },
      onPreviewRendered: function (res) {
        renderToc(res && res.toc);
      },
      onMediaUploaded: function (media) {
        prependUploadedMedia(media);
      },
      onRequestSaveDraft: function () {
        triggerSave('draft', draftBtn, '保存中...');
      },
      onRequestPublish: function () {
        triggerSave('published', publishBtn, '静态化中...');
      },
      onOpenMediaPicker: openMediaPickerModal
    });
    session.mdEditor = mdEditor;

    // 脏状态比较、本地草稿防抖自动暂存与恢复栏
    var cleanSnapshot = '';
    var serverBaseline = null;

    function scheduleAutosave() {
      if (session.draftTimer) {
        clearTimeout(session.draftTimer);
      }
      session.draftTimer = setTimeout(function () {
        session.draftTimer = null;
        if (!activeSession || activeSession !== session) return;
        var draftData = cfg.getDraftSnapshot(mdEditor, studioHelpers);
        if (cfg.hasDraftDifference(draftData, serverBaseline)) {
          draftData.updated_at = Date.now();
          writeLocalDraft(getCurrentDraftKey(), draftData);
          if (session.dirty) {
            updateSyncIndicator('is-dirty', '有未保存修改 · 已自动暂存本地草稿');
          }
        }
      }, 2000);
    }

    function evaluateDirtyAndAutosave() {
      var nextSnap = cfg.computeDirtySnapshot(mdEditor, studioHelpers);
      var changed = nextSnap !== cleanSnapshot;
      session.dirty = changed;
      if (changed) {
        updateSyncIndicator('is-dirty', '有未保存修改');
        scheduleAutosave();
      } else {
        if (session.draftTimer) {
          clearTimeout(session.draftTimer);
          session.draftTimer = null;
        }
        updateSyncIndicator(
          currentStatus === 'published' ? 'is-saved' : 'is-draft',
          currentStatus === 'published' ? '已与服务端同步' : '草稿未修改'
        );
      }
    }

    function markClean(savedId, savedStatus) {
      if (savedId) currentEntityId = savedId;
      if (savedStatus) currentStatus = savedStatus;
      if (session.draftTimer) {
        clearTimeout(session.draftTimer);
        session.draftTimer = null;
      }
      removeLocalDraft(initialDraftKey);
      removeLocalDraft(getCurrentDraftKey());
      recoverySlotEl.innerHTML = '';

      serverBaseline = cfg.getDraftSnapshot(mdEditor, studioHelpers);
      cleanSnapshot = cfg.computeDirtySnapshot(mdEditor, studioHelpers);
      session.dirty = false;

      statusBadgeEl.textContent = currentStatus === 'published' ? '已发布' : '草稿';
      statusBadgeEl.className = 'badge ' + (currentStatus === 'published' ? 'badge-success' : '');

      var nextPubLabel = currentStatus === 'published' ? '更新并静态化' : '发布并静态化';
      var pubHTML = ICONS.svg('check') + '<span>' + nextPubLabel + '</span>';
      if (publishBtn.dataset.origHtml) {
        publishBtn.dataset.origHtml = pubHTML;
      } else {
        publishBtn.innerHTML = pubHTML;
      }
      if (session.mdEditor && typeof session.mdEditor.setPublishLabel === 'function') {
        session.mdEditor.setPublishLabel(nextPubLabel);
      }

      updateSyncIndicator(
        currentStatus === 'published' ? 'is-saved' : 'is-draft',
        currentStatus === 'published' ? '已发布并同步' : '草稿已保存'
      );
      updatePermalinkActions();
    }

    function resetValidationErrors() {
      titleErrEl.hidden = true;
      slugErrEl.hidden = true;
      titleEl.classList.remove('is-invalid');
      slugEl.classList.remove('is-invalid');
    }

    function showFieldError(field, msg) {
      if (field === 'title') {
        titleErrEl.textContent = msg;
        titleErrEl.hidden = false;
        titleEl.classList.add('is-invalid');
      } else if (field === 'slug') {
        slugErrEl.textContent = msg;
        slugErrEl.hidden = false;
        slugEl.classList.add('is-invalid');
      }
    }

    var studioHelpers = {
      mdEditor: mdEditor,
      titleEl: titleEl,
      slugEl: slugEl,
      markDirty: evaluateDirtyAndAutosave,
      markClean: markClean,
      refreshAttachments: renderAttachments,
      resetValidationErrors: resetValidationErrors,
      showFieldError: showFieldError,
      updatePermalinkActions: updatePermalinkActions
    };

    // 绑定头部控件事件
    document.getElementById('btn-editor-back').addEventListener('click', async function () {
      var ok = await confirmLeaveIfDirty();
      if (!ok) return;
      unmount();
      cfg.navigate(cfg.listHash);
    });

    document.getElementById('btn-gen-slug').addEventListener('click', function () {
      var s = API.slugifyASCII(titleEl.value);
      if (!s) {
        API.toast('标题未包含英文字母，请手动输入英文 Slug', 'warning');
        return;
      }
      slugEl.value = s;
      if (typeof cfg.onSlugInput === 'function') cfg.onSlugInput(s);
      updatePermalinkActions();
      evaluateDirtyAndAutosave();
    });

    if (copyPermalinkBtn) {
      copyPermalinkBtn.addEventListener('click', function () {
        var s = slugEl.value.trim();
        if (!s) return;
        var origin = cfg.siteURL ? String(cfg.siteURL).replace(/\/+$/, '') : window.location.origin;
        API.copyText(origin + cfg.getPermalinkPath(s), '已复制永久链接');
      });
    }

    titleEl.addEventListener('input', evaluateDirtyAndAutosave);
    slugEl.addEventListener('input', function () {
      if (typeof cfg.onSlugInput === 'function') cfg.onSlugInput(slugEl.value.trim());
      updatePermalinkActions();
      evaluateDirtyAndAutosave();
    });

    // 保存/预览按钮
    var saving = false;
    async function triggerSave(targetStatus, triggerBtn, loadingText) {
      if (saving) return null;
      saving = true;
      API.setButtonLoading(triggerBtn, true, loadingText);
      draftBtn.disabled = true;
      publishBtn.disabled = true;
      previewBtn.disabled = true;
      if (session.mdEditor && typeof session.mdEditor.setSavingState === 'function') {
        session.mdEditor.setSavingState(true);
      }
      try {
        return await cfg.onSave(targetStatus, studioHelpers);
      } finally {
        saving = false;
        API.setButtonLoading(triggerBtn, false);
        draftBtn.disabled = false;
        publishBtn.disabled = false;
        previewBtn.disabled = false;
        if (session.mdEditor && typeof session.mdEditor.setSavingState === 'function') {
          session.mdEditor.setSavingState(false);
        }
      }
    }

    draftBtn.addEventListener('click', function () {
      triggerSave('draft', draftBtn, '保存中...');
    });
    publishBtn.addEventListener('click', function () {
      triggerSave('published', publishBtn, '静态化中...');
    });
    previewBtn.addEventListener('click', async function () {
      var saved = await triggerSave(currentStatus || 'draft', previewBtn, '准备预览...');
      if (saved && saved.id) {
        window.open(API.apiURL(cfg.previewBasePath + saved.id), '_blank', 'noopener');
      }
    });

    // 关闭浏览器标签页拦截
    session.onBeforeUnload = function (e) {
      if (session.dirty) {
        e.preventDefault();
        e.returnValue = '';
      }
    };
    window.addEventListener('beforeunload', session.onBeforeUnload);

    // 绑定子类专属选项区事件
    if (typeof cfg.bindOptions === 'function') {
      cfg.bindOptions(studioHelpers);
    }

    // 锁定干净基线，并检测是否存在可恢复的本地草稿
    serverBaseline = cfg.getDraftSnapshot(mdEditor, studioHelpers);
    cleanSnapshot = cfg.computeDirtySnapshot(mdEditor, studioHelpers);

    var existingDraft = readLocalDraft(initialDraftKey);
    if (existingDraft && cfg.hasDraftDifference(existingDraft, serverBaseline)) {
      var timeLabel = existingDraft.updated_at
        ? API.formatDate(new Date(existingDraft.updated_at).toISOString())
        : '未知时间';
      recoverySlotEl.innerHTML =
        '<div class="te-recovery-bar" role="status">' +
          '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">' +
            ICONS.svg('clock') +
            '<strong>检测到尚未提交的本地草稿</strong>' +
            '<span style="font-size:12px;color:var(--text-muted);">暂存时间：' + esc(timeLabel) + '</span>' +
          '</div>' +
          '<div class="te-recovery-actions">' +
            '<button type="button" class="btn btn-sm btn-primary" id="btn-te-recover-draft">恢复本地草稿</button>' +
            '<button type="button" class="btn btn-sm btn-ghost" id="btn-te-discard-draft">忽略</button>' +
          '</div>' +
        '</div>';

      document.getElementById('btn-te-recover-draft').addEventListener('click', function () {
        cfg.applyLocalDraft(existingDraft, studioHelpers);
        recoverySlotEl.innerHTML = '';
        evaluateDirtyAndAutosave();
        if (session.mdEditor && typeof session.mdEditor.triggerPreviewNow === 'function') {
          session.mdEditor.triggerPreviewNow();
        }
        API.toast('已恢复本地草稿内容', 'info');
      });

      document.getElementById('btn-te-discard-draft').addEventListener('click', function () {
        removeLocalDraft(initialDraftKey);
        recoverySlotEl.innerHTML = '';
        API.toast('已忽略本地草稿', 'info');
      });
    }

    // 异步拉取第一页附件列表以更新角标总数，并触发工作区平滑入场过渡
    API.animateEnter(container);
    loadAttachments(1);

    return studioHelpers;
  }

  /* ==================== 文章编辑器 ==================== */

  async function renderPostEditor(container, postId, appState, navigate) {
    unmount();
    var entryHash = window.location.hash || '#dashboard';
    container.innerHTML = '<div class="boot-loading" style="min-height:320px;"><span class="spinner"></span><span>正在准备编辑器...</span></div>';

    var categories = [];
    var allTags = [];
    var post = {
      id: 0,
      title: '',
      slug: '',
      content_md: '',
      summary: '',
      card_mode: 'default',
      cover_images: [],
      category_id: null,
      tags: [],
      status: 'draft',
      is_pinned: false,
      is_carousel: false,
      is_featured: false,
      seo_title: '',
      seo_description: '',
      published_at: '',
      word_count: 0,
      reading_time: 1
    };
    var originalStatus = 'draft';
    var originalSlug = '';

    try {
      var tasks = [API.get('/api/categories'), API.get('/api/tags')];
      if (postId) tasks.push(API.get('/api/posts/' + postId));
      var results = await Promise.all(tasks);
      categories = results[0].items || [];
      allTags = results[1].items || [];
      if (postId && results[2]) {
        post = results[2];
        post.cover_images = Array.isArray(post.cover_images) ? post.cover_images : [];
        post.tags = Array.isArray(post.tags) ? post.tags : [];
        originalStatus = post.status || 'draft';
        originalSlug = post.slug || '';
      }
      if ((window.location.hash || '#dashboard') !== entryHash) return;
    } catch (err) {
      if ((window.location.hash || '#dashboard') !== entryHash) return;
      container.innerHTML = '<div class="card"><div class="empty-state">' + ICONS.svg('alert-triangle', 'icon-xl') +
        '<div class="empty-state-title">无法加载文章数据</div><div>' + esc(err.message) + '</div>' +
        '<button type="button" class="btn" id="btn-back-posts">返回文章列表</button></div></div>';
      var backBtn = document.getElementById('btn-back-posts');
      if (backBtn) backBtn.addEventListener('click', function () { navigate('#posts'); });
      return;
    }

    var state = {
      id: post.id || 0,
      tags: (post.tags || []).map(function (t) { return t.name; }),
      covers: (post.cover_images || []).slice(0, 3).map(function (c) {
        return { media_id: c.media_id || null, url: c.url || '', width: c.width || 0, height: c.height || 0, alt: c.alt || '' };
      }),
      rawPublishedAt: post.published_at || '',
      publishedAtModified: false,
      aiAbort: null
    };

    function buildEditorCategoryOptions(list, selectedID) {
      return '<option value="">未分类</option>' + (list || []).map(function (c) {
        var isChild = Boolean(c.parent_id && Number(c.parent_id) > 0);
        var prefix = isChild ? '\u00A0\u00A0\u2514 ' : '';
        var sel = selectedID && Number(selectedID) === Number(c.id) ? ' selected' : '';
        return '<option value="' + c.id + '"' + sel + '>' + esc(prefix + c.name) + '</option>';
      }).join('');
    }

    function buildQuickParentOptions(list) {
      return '<option value="">一级分类</option>' + (list || []).filter(function (c) {
        return !c.parent_id;
      }).map(function (c) {
        return '<option value="' + c.id + '">' + esc(c.name) + '</option>';
      }).join('');
    }

    var catOptions = buildEditorCategoryOptions(categories, post.category_id);
    var quickParentOptions = buildQuickParentOptions(categories);

    var aiBtnHTML = appState.aiConfigured
      ? '<div style="display:flex;align-items:center;gap:6px;margin-bottom:12px;">' +
          '<button type="button" class="btn btn-sm" id="btn-ai-seo">' + ICONS.svg('sparkles') + '<span>AI 一键生成 SEO / GEO</span></button>' +
          '<button type="button" class="btn btn-sm btn-danger" id="btn-ai-cancel" hidden>' + ICONS.svg('x') + '<span>取消</span></button>' +
        '</div>'
      : '';

    var optionsHTML =
      '<details class="te-accordion" open>' +
        '<summary class="te-accordion-summary"><span>发布与分类标签</span>' + ICONS.svg('chevron-down') + '</summary>' +
        '<div class="te-accordion-body">' +
          '<div class="form-group">' +
            '<label class="form-label" for="ed-published-at"><span>发布日期</span></label>' +
            '<div class="te-date-row">' +
              '<input type="datetime-local" id="ed-published-at" class="input" value="' + esc(toDatetimeLocalValue(state.rawPublishedAt)) + '">' +
              '<button type="button" class="btn btn-sm" id="btn-ed-set-now" title="将发布时间设为当前">设为当前</button>' +
            '</div>' +
            '<div class="form-hint">仅手动修改日期时更新；未改动将完整保留服务端原始发布时间</div>' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="ed-category">' +
              '<span>文章分类</span>' +
              '<button type="button" class="btn btn-sm btn-ghost" id="btn-toggle-quick-cat">' + ICONS.svg('folder-plus') + '<span>+ 新建</span></button>' +
            '</label>' +
            '<select id="ed-category" class="select">' + catOptions + '</select>' +
            '<div class="te-quick-cat" id="ed-quick-cat-row" hidden>' +
              '<select id="ed-quick-cat-parent" class="select" aria-label="父分类">' + quickParentOptions + '</select>' +
              '<input type="text" id="ed-quick-cat-name" class="input" placeholder="输入新分类名称后回车">' +
              '<button type="button" class="btn btn-sm btn-primary" id="btn-quick-cat-save">添加</button>' +
              '<button type="button" class="btn btn-sm btn-ghost" id="btn-quick-cat-cancel" aria-label="取消新建分类">' + ICONS.svg('x') + '</button>' +
            '</div>' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="ed-tag-input"><span>标签</span></label>' +
            '<div class="chips-wrap" id="ed-tag-chips"></div>' +
            '<div style="display:flex;gap:6px;">' +
              '<input type="text" id="ed-tag-input" class="input" placeholder="输入标签按回车添加">' +
              '<button type="button" class="btn btn-sm" id="btn-add-tag">添加</button>' +
            '</div>' +
            '<div class="tag-suggestions" id="ed-tag-suggestions"></div>' +
          '</div>' +
          '<div class="switch-row"><span class="switch-label">文章置顶</span><label class="switch"><input type="checkbox" id="ed-pinned"' + (post.is_pinned ? ' checked' : '') + '><span class="switch-slider"></span></label></div>' +
          '<div class="switch-row"><span class="switch-label">首页轮播</span><label class="switch"><input type="checkbox" id="ed-carousel"' + (post.is_carousel ? ' checked' : '') + '><span class="switch-slider"></span></label></div>' +
          '<div class="switch-row"><span class="switch-label">首页推荐</span><label class="switch"><input type="checkbox" id="ed-featured"' + (post.is_featured ? ' checked' : '') + '><span class="switch-slider"></span></label></div>' +
        '</div>' +
      '</details>' +

      '<details class="te-accordion" open>' +
        '<summary class="te-accordion-summary"><span>卡片模式与封面</span>' + ICONS.svg('chevron-down') + '</summary>' +
        '<div class="te-accordion-body">' +
          '<div class="form-group">' +
            '<label class="form-label" for="ed-card-mode">列表卡片展示模式</label>' +
            '<select id="ed-card-mode" class="select">' +
              '<option value="default"' + (post.card_mode === 'default' ? ' selected' : '') + '>默认（左图右文）</option>' +
              '<option value="single"' + (post.card_mode === 'single' ? ' selected' : '') + '>单图（通栏大图）</option>' +
              '<option value="multiple"' + (post.card_mode === 'multiple' ? ' selected' : '') + '>三图横排（需 3 张）</option>' +
              '<option value="none"' + (post.card_mode === 'none' ? ' selected' : '') + '>无图极简纯文字</option>' +
            '</select>' +
          '</div>' +
          '<div class="te-cover-actions">' +
            '<button type="button" class="btn btn-sm" id="btn-cover-pick">' + ICONS.svg('image') + '<span>从媒体库选</span></button>' +
            '<label class="btn btn-sm" style="cursor:pointer;">' + ICONS.svg('upload') + '<span>上传封面</span>' +
              '<input type="file" accept="image/jpeg,image/png,image/webp,image/gif" hidden id="ed-cover-upload">' +
            '</label>' +
            '<button type="button" class="btn btn-sm btn-ghost" id="btn-cover-url">填外链</button>' +
          '</div>' +
          '<div class="cover-list" id="ed-cover-list"></div>' +
          '<div id="ed-card-notice"></div>' +
        '</div>' +
      '</details>' +

      '<details class="te-accordion" open>' +
        '<summary class="te-accordion-summary"><span>摘要与 SEO / GEO</span>' + ICONS.svg('chevron-down') + '</summary>' +
        '<div class="te-accordion-body">' +
          aiBtnHTML +
          '<div class="form-group">' +
            '<label class="form-label" for="ed-summary"><span>文章摘要</span><span class="te-char-counter" id="ed-summary-counter">0 / 140</span></label>' +
            '<textarea id="ed-summary" class="textarea" rows="3" placeholder="留空时由正文首段自动提取 140 字">' + esc(post.summary) + '</textarea>' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="ed-seo-title"><span>SEO 标题</span></label>' +
            '<input type="text" id="ed-seo-title" class="input" placeholder="留空默认使用文章标题" value="' + esc(post.seo_title) + '">' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="ed-seo-desc"><span>SEO 描述</span><span class="te-char-counter" id="ed-seo-desc-counter">0 / 160</span></label>' +
            '<textarea id="ed-seo-desc" class="textarea" rows="3" placeholder="中文建议 70–110 字，英文 120–160 字符，留空回退摘要">' + esc(post.seo_description) + '</textarea>' +
          '</div>' +
          '<div id="ed-ai-faq-panel" hidden></div>' +
        '</div>' +
      '</details>';

    var publishedAtEl, setNowBtn, catEl, cardModeEl, pinnedEl, carouselEl, featuredEl;
    var summaryEl, seoTitleEl, seoDescEl, summaryCounterEl, seoDescCounterEl, slugRedirectHint;
    var renderTagsFn, renderCoversFn, pushCoverFn, studioRef;

    var savedNonFlagSnapshot = '';

    function computeNonFlagSnapshot(mdEd, helpers) {
      var h = helpers || studioRef;
      return JSON.stringify({
        title: h ? h.titleEl.value : '',
        slug: h ? h.slugEl.value : '',
        content_md: mdEd ? mdEd.getValue() : '',
        published_at: state.publishedAtModified ? ('mod:' + (publishedAtEl ? publishedAtEl.value : '')) : ('raw:' + state.rawPublishedAt),
        category_id: catEl ? catEl.value : '',
        tags: state.tags.slice(),
        card_mode: cardModeEl ? cardModeEl.value : 'default',
        covers: state.covers,
        summary: summaryEl ? summaryEl.value : '',
        seo_title: seoTitleEl ? seoTitleEl.value : '',
        seo_description: seoDescEl ? seoDescEl.value : ''
      });
    }

    function updateRedirectHint(slugVal) {
      if (!slugRedirectHint) return;
      var changed = originalStatus === 'published' && originalSlug && slugVal && slugVal !== originalSlug;
      slugRedirectHint.hidden = !changed;
    }

    function applyCounterStyle(el, len, warnAt, maxAt) {
      if (!el) return;
      el.textContent = len + ' / ' + maxAt;
      el.classList.toggle('is-over', len > maxAt);
      el.classList.toggle('is-warn', len >= warnAt && len <= maxAt);
    }

    function updateCharCounters() {
      if (summaryEl) {
        applyCounterStyle(summaryCounterEl, summaryEl.value.trim().length, 120, 140);
      }
      if (seoDescEl) {
        applyCounterStyle(seoDescCounterEl, seoDescEl.value.trim().length, 140, 160);
      }
    }

    studioRef = mountStudio(container, {
      kind: 'post',
      entityId: state.id,
      listHash: '#posts',
      status: post.status || 'draft',
      title: post.title || '',
      slug: post.slug || '',
      contentMD: post.content_md || '',
      ids: {
        title: 'ed-title',
        titleErr: 'ed-title-err',
        slug: 'ed-slug',
        slugErr: 'ed-slug-err',
        content: 'ed-content'
      },
      titlePlaceholder: '输入文章标题...',
      slugPlaceholder: 'english-slug-path',
      permalinkPrefix: '/posts/',
      permalinkSuffix: '.html',
      contentPlaceholder: '使用标准 GFM Markdown 写作，支持粘贴截图或拖拽图片直接上传...',
      defaultDownloadTitle: 'post',
      headerExtraHTML:
        '<div id="ed-slug-redirect-hint" class="inline-notice inline-notice-info" hidden>' +
          ICONS.svg('info') +
          '<span>修改已发布文章的 Slug 将自动写入 301 重定向，避免搜索引擎产生死链。</span>' +
        '</div>',
      optionsHTML: optionsHTML,
      supportsCover: true,
      previewBasePath: '/preview/posts/',
      siteURL: appState.siteURL,
      navigate: navigate,
      onUnmount: function () {
        if (state.aiAbort) {
          state.aiAbort.abort();
          state.aiAbort = null;
        }
      },
      getPermalinkPath: function (slug) {
        return '/posts/' + slug + '.html';
      },
      hasCoverMedia: function (m) {
        return state.covers.some(function (c) {
          return (c.media_id && Number(c.media_id) === Number(m.id)) || (c.url && c.url === m.url);
        });
      },
      onPickAttachmentAsCover: function (m) {
        if (typeof pushCoverFn === 'function') {
          pushCoverFn({ media_id: m.id, url: m.url, width: m.width, height: m.height, alt: m.alt_text || '' });
        }
      },
      onSlugInput: function (slugVal) {
        updateRedirectHint(slugVal);
      },
      getDraftSnapshot: function (mdEd, helpers) {
        var h = helpers || studioRef;
        return {
          title: h ? h.titleEl.value : post.title,
          slug: h ? h.slugEl.value : post.slug,
          content_md: mdEd ? mdEd.getValue() : post.content_md,
          summary: summaryEl ? summaryEl.value : post.summary,
          seo_title: seoTitleEl ? seoTitleEl.value : post.seo_title,
          seo_description: seoDescEl ? seoDescEl.value : post.seo_description
        };
      },
      hasDraftDifference: function (draft, baseline) {
        if (!draft || !baseline) return false;
        var hasContent = Boolean(
          String(draft.title || '').trim() ||
          String(draft.slug || '').trim() ||
          String(draft.content_md || '').trim() ||
          String(draft.summary || '').trim() ||
          String(draft.seo_title || '').trim() ||
          String(draft.seo_description || '').trim()
        );
        if (!hasContent) return false;
        return String(draft.title || '') !== String(baseline.title || '') ||
          String(draft.slug || '') !== String(baseline.slug || '') ||
          String(draft.content_md || '') !== String(baseline.content_md || '') ||
          String(draft.summary || '') !== String(baseline.summary || '') ||
          String(draft.seo_title || '') !== String(baseline.seo_title || '') ||
          String(draft.seo_description || '') !== String(baseline.seo_description || '');
      },
      applyLocalDraft: function (draft, helpers) {
        if (typeof draft.title === 'string') helpers.titleEl.value = draft.title;
        if (typeof draft.slug === 'string') helpers.slugEl.value = draft.slug;
        if (typeof draft.content_md === 'string') helpers.mdEditor.setValue(draft.content_md, { silent: true });
        if (typeof draft.summary === 'string' && summaryEl) summaryEl.value = draft.summary;
        if (typeof draft.seo_title === 'string' && seoTitleEl) seoTitleEl.value = draft.seo_title;
        if (typeof draft.seo_description === 'string' && seoDescEl) seoDescEl.value = draft.seo_description;
        updateCharCounters();
        updateRedirectHint(helpers.slugEl.value.trim());
        helpers.updatePermalinkActions();
      },
      computeDirtySnapshot: function (mdEd, helpers) {
        var h = helpers || studioRef;
        return JSON.stringify({
          title: h ? h.titleEl.value : '',
          slug: h ? h.slugEl.value : '',
          content_md: mdEd ? mdEd.getValue() : '',
          published_at: state.publishedAtModified ? ('mod:' + (publishedAtEl ? publishedAtEl.value : '')) : ('raw:' + state.rawPublishedAt),
          category_id: catEl ? catEl.value : '',
          tags: state.tags.slice(),
          card_mode: cardModeEl ? cardModeEl.value : 'default',
          covers: state.covers,
          pinned: pinnedEl ? pinnedEl.checked : false,
          carousel: carouselEl ? carouselEl.checked : false,
          featured: featuredEl ? featuredEl.checked : false,
          summary: summaryEl ? summaryEl.value : '',
          seo_title: seoTitleEl ? seoTitleEl.value : '',
          seo_description: seoDescEl ? seoDescEl.value : ''
        });
      },
      bindOptions: function (helpers) {
        publishedAtEl = document.getElementById('ed-published-at');
        setNowBtn = document.getElementById('btn-ed-set-now');
        catEl = document.getElementById('ed-category');
        cardModeEl = document.getElementById('ed-card-mode');
        pinnedEl = document.getElementById('ed-pinned');
        carouselEl = document.getElementById('ed-carousel');
        featuredEl = document.getElementById('ed-featured');
        summaryEl = document.getElementById('ed-summary');
        seoTitleEl = document.getElementById('ed-seo-title');
        seoDescEl = document.getElementById('ed-seo-desc');
        summaryCounterEl = document.getElementById('ed-summary-counter');
        seoDescCounterEl = document.getElementById('ed-seo-desc-counter');
        slugRedirectHint = document.getElementById('ed-slug-redirect-hint');
        savedNonFlagSnapshot = computeNonFlagSnapshot(helpers.mdEditor, helpers);

        // 发布日期控件（仅手动修改或点设为当前才标记已改动）
        publishedAtEl.addEventListener('input', function () {
          state.publishedAtModified = true;
          helpers.markDirty();
        });
        publishedAtEl.addEventListener('change', function () {
          state.publishedAtModified = true;
          helpers.markDirty();
        });
        setNowBtn.addEventListener('click', function () {
          publishedAtEl.value = currentDatetimeLocalValue();
          state.publishedAtModified = true;
          helpers.markDirty();
          API.toast('已填入当前时间，保存后生效', 'info');
        });

        // 分类下拉与内联快速新建分类
        catEl.addEventListener('change', helpers.markDirty);
        var quickCatRow = document.getElementById('ed-quick-cat-row');
        var quickCatParent = document.getElementById('ed-quick-cat-parent');
        var quickCatInput = document.getElementById('ed-quick-cat-name');
        var quickCatSaveBtn = document.getElementById('btn-quick-cat-save');
        var quickCatCancelBtn = document.getElementById('btn-quick-cat-cancel');
        var toggleQuickCatBtn = document.getElementById('btn-toggle-quick-cat');
        var creatingCat = false;

        async function submitQuickCategory() {
          if (creatingCat) return;
          var name = quickCatInput.value.trim();
          if (!name) {
            API.toast('请输入新分类名称', 'warning');
            quickCatInput.focus();
            return;
          }
          var parentVal = quickCatParent ? String(quickCatParent.value || '').trim() : '';
          creatingCat = true;
          API.setButtonLoading(quickCatSaveBtn, true, '添加中...');
          try {
            var res = await API.post('/api/categories', {
              name: name,
              parent_id: parentVal ? Number(parentVal) : null
            });
            var cat = res.category;
            if (cat && cat.id) {
              try {
                var latestCats = await API.get('/api/categories');
                if (latestCats && Array.isArray(latestCats.items)) {
                  categories = latestCats.items;
                } else {
                  categories.push(cat);
                }
              } catch (_) {
                categories.push(cat);
              }
              catEl.innerHTML = buildEditorCategoryOptions(categories, cat.id);
              catEl.value = String(cat.id);
              if (quickCatParent) {
                quickCatParent.innerHTML = buildQuickParentOptions(categories);
                quickCatParent.value = '';
              }
              quickCatInput.value = '';
              quickCatRow.hidden = true;
              helpers.markDirty();
              API.toast('已新建并选中分类「' + cat.name + '」', 'success');
            }
          } catch (err) {
            API.toast(err.message || '创建分类失败', 'error');
          } finally {
            creatingCat = false;
            API.setButtonLoading(quickCatSaveBtn, false);
          }
        }

        toggleQuickCatBtn.addEventListener('click', function () {
          quickCatRow.hidden = !quickCatRow.hidden;
          if (!quickCatRow.hidden) quickCatInput.focus();
        });
        quickCatCancelBtn.addEventListener('click', function () {
          quickCatInput.value = '';
          quickCatRow.hidden = true;
        });
        quickCatSaveBtn.addEventListener('click', submitQuickCategory);
        quickCatInput.addEventListener('keydown', function (e) {
          if (e.isComposing || e.keyCode === 229) return;
          if (e.key === 'Enter') {
            e.preventDefault();
            submitQuickCategory();
          } else if (e.key === 'Escape') {
            quickCatRow.hidden = true;
          }
        });

        // 推荐位开关与摘要/SEO 字符计数
        pinnedEl.addEventListener('change', helpers.markDirty);
        carouselEl.addEventListener('change', function () {
          renderCardNotice();
          helpers.markDirty();
        });
        featuredEl.addEventListener('change', helpers.markDirty);
        cardModeEl.addEventListener('change', function () {
          renderCardNotice();
          helpers.markDirty();
        });

        summaryEl.addEventListener('input', function () {
          updateCharCounters();
          helpers.markDirty();
        });
        seoTitleEl.addEventListener('input', helpers.markDirty);
        seoDescEl.addEventListener('input', function () {
          updateCharCounters();
          helpers.markDirty();
        });
        updateCharCounters();

        // 标签芯片与联想推荐
        var tagChipsEl = document.getElementById('ed-tag-chips');
        var tagInputEl = document.getElementById('ed-tag-input');
        var tagSugEl = document.getElementById('ed-tag-suggestions');

        function renderTags() {
          tagChipsEl.innerHTML = state.tags.map(function (name, idx) {
            return '<span class="chip"><span>' + esc(name) + '</span>' +
              '<button type="button" data-rm-tag="' + idx + '" aria-label="移除标签">' + ICONS.svg('x') + '</button></span>';
          }).join('');
          tagChipsEl.querySelectorAll('[data-rm-tag]').forEach(function (btn) {
            btn.addEventListener('click', function () {
              state.tags.splice(Number(btn.getAttribute('data-rm-tag')), 1);
              renderTags();
              helpers.markDirty();
            });
          });

          var lowerSelected = state.tags.map(function (t) { return t.toLowerCase(); });
          var available = allTags.filter(function (t) { return lowerSelected.indexOf(t.name.toLowerCase()) === -1; }).slice(0, 12);
          tagSugEl.innerHTML = available.map(function (t) {
            return '<button type="button" class="tag-suggest-btn" data-pick-tag="' + esc(t.name) + '">+ ' + esc(t.name) + '</button>';
          }).join('');
          tagSugEl.querySelectorAll('[data-pick-tag]').forEach(function (btn) {
            btn.addEventListener('click', function () {
              addTagName(btn.getAttribute('data-pick-tag'));
            });
          });
        }
        renderTagsFn = renderTags;

        function addTagName(raw, silentDirty) {
          var name = String(raw || '').trim();
          if (!name) return;
          var exists = state.tags.some(function (t) { return t.toLowerCase() === name.toLowerCase(); });
          if (!exists) {
            state.tags.push(name);
            renderTags();
            if (!silentDirty) helpers.markDirty();
          }
        }

        document.getElementById('btn-add-tag').addEventListener('click', function () {
          addTagName(tagInputEl.value);
          tagInputEl.value = '';
        });
        tagInputEl.addEventListener('keydown', function (e) {
          if (e.isComposing || e.keyCode === 229) return;
          if (e.key === 'Enter' || e.key === ',') {
            e.preventDefault();
            addTagName(tagInputEl.value);
            tagInputEl.value = '';
          }
        });
        renderTags();

        // 封面图管理（含上下移动排序与自动降级提示）
        var coverListEl = document.getElementById('ed-cover-list');
        var cardNoticeEl = document.getElementById('ed-card-notice');

        function renderCardNotice() {
          var mode = cardModeEl.value;
          var validCount = state.covers.filter(function (c) { return String(c.url || '').trim() !== ''; }).length;
          var notices = [];
          if (mode === 'multiple' && validCount < 3) {
            notices.push('当前选为「三图横排」，有效封面仅 ' + validCount + ' 张，前台将自动降级为' + (validCount === 0 ? '无图纯文字' : '左图右文') + '模式。');
          } else if ((mode === 'default' || mode === 'single') && validCount === 0) {
            notices.push('当前未设置封面图，前台列表将自动降级为无图极简模式（不填充随机风景图）。');
          }
          if (carouselEl.checked && validCount === 0) {
            notices.push('已开启「首页轮播」，需至少设置 1 张有效封面图才会出现在首页轮播中。');
          }
          cardNoticeEl.innerHTML = notices.map(function (msg) {
            return '<div class="inline-notice inline-notice-warn">' + ICONS.svg('alert-triangle') + '<span>' + esc(msg) + '</span></div>';
          }).join('');
        }

        function renderCovers() {
          if (state.covers.length === 0) {
            coverListEl.innerHTML = '<div class="form-hint">未设置封面图（最多 3 张，第 1 张同时作为 OG 与结构化数据封面）</div>';
          } else {
            coverListEl.innerHTML = state.covers.map(function (c, idx) {
              var safeCoverSrc = API.safeURL(c.url, true);
              return '<div class="cover-item">' +
                '<img class="cover-thumb" src="' + esc(safeCoverSrc) + '" alt="' + esc(c.alt) + '">' +
                '<div class="cover-info">' +
                  '<input id="ed-cover-url-' + idx + '" name="cover_url[]" type="text" class="input" data-cover-url="' + idx + '" value="' + esc(c.url) + '" placeholder="图片地址" aria-label="封面图 ' + (idx + 1) + ' 地址">' +
                  '<input id="ed-cover-alt-' + idx + '" name="cover_alt[]" type="text" class="input" data-cover-alt="' + idx + '" value="' + esc(c.alt) + '" placeholder="图片说明 (alt)" aria-label="封面图 ' + (idx + 1) + ' 说明">' +
                '</div>' +
                '<div class="cover-move-group">' +
                  '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-move-cover-up="' + idx + '" ' + (idx === 0 ? 'disabled' : '') + ' title="上移" aria-label="上移封面">' + ICONS.svg('arrow-up') + '</button>' +
                  '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-move-cover-down="' + idx + '" ' + (idx === state.covers.length - 1 ? 'disabled' : '') + ' title="下移" aria-label="下移封面">' + ICONS.svg('arrow-down') + '</button>' +
                  '<button type="button" class="btn btn-danger btn-icon btn-sm" data-rm-cover="' + idx + '" title="移除" aria-label="移除封面">' + ICONS.svg('trash-2') + '</button>' +
                '</div>' +
              '</div>';
            }).join('');

            coverListEl.querySelectorAll('[data-cover-url]').forEach(function (inp) {
              inp.addEventListener('input', function () {
                var idx = Number(inp.getAttribute('data-cover-url'));
                state.covers[idx].url = inp.value.trim();
                state.covers[idx].media_id = null;
                renderCardNotice();
                helpers.refreshAttachments();
                helpers.markDirty();
              });
            });
            coverListEl.querySelectorAll('[data-cover-alt]').forEach(function (inp) {
              inp.addEventListener('input', function () {
                var idx = Number(inp.getAttribute('data-cover-alt'));
                state.covers[idx].alt = inp.value;
                helpers.markDirty();
              });
            });
            coverListEl.querySelectorAll('[data-move-cover-up]').forEach(function (btn) {
              btn.addEventListener('click', function () {
                var idx = Number(btn.getAttribute('data-move-cover-up'));
                if (idx > 0) {
                  var tmp = state.covers[idx - 1];
                  state.covers[idx - 1] = state.covers[idx];
                  state.covers[idx] = tmp;
                  renderCovers();
                  helpers.markDirty();
                }
              });
            });
            coverListEl.querySelectorAll('[data-move-cover-down]').forEach(function (btn) {
              btn.addEventListener('click', function () {
                var idx = Number(btn.getAttribute('data-move-cover-down'));
                if (idx < state.covers.length - 1) {
                  var tmp = state.covers[idx + 1];
                  state.covers[idx + 1] = state.covers[idx];
                  state.covers[idx] = tmp;
                  renderCovers();
                  helpers.markDirty();
                }
              });
            });
            coverListEl.querySelectorAll('[data-rm-cover]').forEach(function (btn) {
              btn.addEventListener('click', function () {
                state.covers.splice(Number(btn.getAttribute('data-rm-cover')), 1);
                renderCovers();
                helpers.refreshAttachments();
                helpers.markDirty();
              });
            });
          }
          renderCardNotice();
        }
        renderCoversFn = renderCovers;

        function pushCover(cover) {
          if (state.covers.length >= 3) {
            API.toast('最多支持设置 3 张封面图', 'warning');
            return;
          }
          state.covers.push(cover);
          renderCovers();
          helpers.refreshAttachments();
          helpers.markDirty();
        }
        pushCoverFn = pushCover;

        document.getElementById('btn-cover-pick').addEventListener('click', function () {
          if (state.covers.length >= 3) {
            API.toast('最多支持设置 3 张封面图', 'warning');
            return;
          }
          openMediaPickerModal(function (m) {
            pushCover({ media_id: m.id, url: m.url, width: m.width, height: m.height, alt: m.alt_text || '' });
          });
        });

        document.getElementById('ed-cover-upload').addEventListener('change', async function (e) {
          var file = e.target.files && e.target.files[0];
          if (!file) return;
          try {
            API.toast('正在上传封面图...', 'info');
            var m = await API.uploadMediaFile(file);
            pushCover({ media_id: m.id, url: m.url, width: m.width, height: m.height, alt: m.alt_text || '' });
            API.toast('封面已添加', 'success');
          } catch (err) {
            API.toast(err.message || '封面上传失败', 'error');
          } finally {
            e.target.value = '';
          }
        });

        document.getElementById('btn-cover-url').addEventListener('click', function () {
          if (state.covers.length >= 3) {
            API.toast('最多支持设置 3 张封面图', 'warning');
            return;
          }
          var ov = API.openModal({
            title: '添加外链封面图',
            body:
              '<div class="form-group"><label class="form-label" for="ext-cover-url">图片地址</label><input type="url" id="ext-cover-url" class="input" placeholder="https://example.com/cover.webp 或 /uploads/..."></div>' +
              '<div class="form-group"><label class="form-label" for="ext-cover-alt">替代文本 (alt)</label><input type="text" id="ext-cover-alt" class="input" placeholder="简述图片内容，便于无障碍与 SEO"></div>',
            footer:
              '<button type="button" class="btn" data-modal-close>取消</button>' +
              '<button type="button" class="btn btn-primary" id="btn-ext-cover-ok">添加</button>'
          });
          if (!ov) return;
          ov.querySelector('#btn-ext-cover-ok').addEventListener('click', function () {
            var u = ov.querySelector('#ext-cover-url').value.trim();
            var a = ov.querySelector('#ext-cover-alt').value.trim();
            if (!u) {
              API.toast('请输入图片地址', 'warning');
              return;
            }
            API.closeModal();
            pushCover({ media_id: null, url: u, width: 0, height: 0, alt: a });
          });
        });

        renderCovers();

        // AI 一键生成 SEO / GEO（空白优先填充、非空冲突确认、已发布锁定 Slug、GEO FAQ 建议预览）
        var aiBtn = document.getElementById('btn-ai-seo');
        var aiCancelBtn = document.getElementById('btn-ai-cancel');
        var faqPanelEl = document.getElementById('ed-ai-faq-panel');

        function renderAIFAQPanel(faqs) {
          if (!faqPanelEl) return;
          var validFaqs = Array.isArray(faqs) ? faqs.map(function (item) {
            return {
              question: String((item && item.question) || '').trim(),
              answer: String((item && item.answer) || '').trim()
            };
          }).filter(function (item) {
            return item.question && item.answer;
          }) : [];

          if (validFaqs.length === 0) {
            faqPanelEl.innerHTML = '';
            faqPanelEl.hidden = true;
            return;
          }

          faqPanelEl.innerHTML =
            '<div style="margin-top:4px;padding:10px;border:1px solid var(--border-subtle);border-radius:6px;background:var(--bg-subtle);display:flex;flex-direction:column;gap:8px;">' +
              '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;">' +
                '<span style="display:inline-flex;align-items:center;gap:6px;font-size:12.5px;font-weight:600;color:var(--text-primary);">' +
                  ICONS.svg('list') +
                  '<span>GEO 问答建议（' + validFaqs.length + ' 条）</span>' +
                '</span>' +
                '<button type="button" class="btn btn-sm btn-ghost" id="btn-ai-faq-collapse">收起</button>' +
              '</div>' +
              '<div style="display:flex;flex-direction:column;gap:6px;">' +
                validFaqs.map(function (item) {
                  return '<div style="padding:7px 9px;border-radius:4px;background:var(--bg-surface);border:1px solid var(--border-subtle);font-size:12px;line-height:1.5;">' +
                    '<div style="font-weight:600;color:var(--text-primary);">Q：' + esc(item.question) + '</div>' +
                    '<div style="color:var(--text-secondary);margin-top:3px;">A：' + esc(item.answer) + '</div>' +
                  '</div>';
                }).join('') +
              '</div>' +
              '<div style="display:flex;justify-content:flex-end;">' +
                '<button type="button" class="btn btn-sm btn-primary" id="btn-ai-faq-insert">' + ICONS.svg('plus') + '<span>插入 FAQ 章节到文末</span></button>' +
              '</div>' +
            '</div>';
          faqPanelEl.hidden = false;

          var collapseBtn = document.getElementById('btn-ai-faq-collapse');
          if (collapseBtn) {
            collapseBtn.addEventListener('click', function () {
              faqPanelEl.hidden = true;
            });
          }

          var insertBtn = document.getElementById('btn-ai-faq-insert');
          if (insertBtn) {
            insertBtn.addEventListener('click', async function () {
              var currentMD = helpers.mdEditor.getValue();
              if (/^[ \t]*##[ \t]+(?:常见问题|faq)/im.test(currentMD)) {
                var appendOK = await API.confirmDialog({
                  title: '正文已包含常见问题章节',
                  message: '检测到当前正文已存在「## 常见问题」或「## FAQ」章节，是否仍在文末追加本次生成的 FAQ 内容？',
                  confirmText: '继续追加',
                  cancelText: '取消'
                });
                if (!appendOK) return;
              }
              var faqSection = '\n\n## 常见问题\n\n' + validFaqs.map(function (item) {
                return '### ' + item.question + '\n\n' + item.answer;
              }).join('\n\n') + '\n';
              var trimmedBase = currentMD.replace(/\s+$/, '');
              var nextMD = trimmedBase ? (trimmedBase + faqSection) : faqSection.replace(/^\n+/, '');
              helpers.mdEditor.setValue(nextMD);
              helpers.markDirty();
              API.toast('已将 FAQ 章节插入到正文末尾', 'success');
            });
          }
        }

        if (aiBtn && aiCancelBtn) {
          aiCancelBtn.addEventListener('click', function () {
            if (state.aiAbort) {
              state.aiAbort.abort();
              state.aiAbort = null;
            }
          });

          aiBtn.addEventListener('click', async function () {
            var title = helpers.titleEl.value.trim();
            var md = helpers.mdEditor.getValue().trim();
            if (!title && !md) {
              API.toast('请先填写文章标题或部分正文后再生成 SEO / GEO 建议', 'warning');
              return;
            }
            state.aiAbort = new AbortController();
            API.setButtonLoading(aiBtn, true, '生成中...');
            aiCancelBtn.hidden = false;

            try {
              var sug = await API.post('/api/ai/seo-suggest', { title: title, content_md: md }, { signal: state.aiAbort.signal });
              var isPublishedLocked = originalStatus === 'published' && helpers.slugEl.value.trim() !== '';

              var filled = [];
              var conflicts = [];

              if (sug.slug) {
                if (!helpers.slugEl.value.trim()) {
                  helpers.slugEl.value = sug.slug;
                  filled.push('Slug');
                } else if (helpers.slugEl.value.trim() !== sug.slug && !isPublishedLocked) {
                  conflicts.push({ key: 'slug', label: 'Slug', current: helpers.slugEl.value.trim(), next: sug.slug });
                }
              }
              if (sug.summary) {
                if (!summaryEl.value.trim()) {
                  summaryEl.value = sug.summary;
                  filled.push('文章摘要');
                } else if (summaryEl.value.trim() !== sug.summary) {
                  conflicts.push({ key: 'summary', label: '文章摘要', current: summaryEl.value.trim(), next: sug.summary });
                }
              }
              if (sug.seo_title) {
                if (!seoTitleEl.value.trim()) {
                  seoTitleEl.value = sug.seo_title;
                  filled.push('SEO 标题');
                } else if (seoTitleEl.value.trim() !== sug.seo_title) {
                  conflicts.push({ key: 'seo_title', label: 'SEO 标题', current: seoTitleEl.value.trim(), next: sug.seo_title });
                }
              }
              if (sug.seo_description) {
                if (!seoDescEl.value.trim()) {
                  seoDescEl.value = sug.seo_description;
                  filled.push('SEO 描述');
                } else if (seoDescEl.value.trim() !== sug.seo_description) {
                  conflicts.push({ key: 'seo_description', label: 'SEO 描述', current: seoDescEl.value.trim(), next: sug.seo_description });
                }
              }
              if (Array.isArray(sug.tags) && sug.tags.length > 0) {
                if (state.tags.length === 0) {
                  sug.tags.forEach(function (t) { addTagName(t, true); });
                  filled.push('标签');
                } else {
                  conflicts.push({ key: 'tags', label: '标签', current: state.tags.join('、'), next: sug.tags.join('、'), rawTags: sug.tags });
                }
              }

              renderAIFAQPanel(sug.faqs);

              if (conflicts.length > 0) {
                var listHTML = conflicts.map(function (c) {
                  return '<div style="margin-top:10px;padding:8px 10px;border-radius:6px;background:var(--bg-subtle);font-size:12px;">' +
                    '<div style="font-weight:600;color:var(--text-primary);margin-bottom:4px;">' + esc(c.label) + '</div>' +
                    '<div style="color:var(--text-muted);">当前：' + esc(c.current) + '</div>' +
                    '<div style="color:var(--color-brand);margin-top:2px;">建议：' + esc(c.next) + '</div>' +
                  '</div>';
                }).join('');
                if (isPublishedLocked && sug.slug && sug.slug !== helpers.slugEl.value.trim()) {
                  listHTML += '<div class="inline-notice inline-notice-info">' + ICONS.svg('info') + '<span>本文为已发布状态，已自动锁定现有 Slug 不予覆盖（避免误改固定链接）。</span></div>';
                }
                var ok = await API.confirmDialog({
                  title: '是否覆盖已有 SEO / GEO 字段？',
                  message: (filled.length ? '已自动填充空白字段（' + filled.join('、') + '）。以下字段已有内容，是否用 AI 建议替换？' : '以下字段已有内容，是否用 AI 建议替换？'),
                  extraHTML: listHTML,
                  confirmText: '覆盖以上字段',
                  cancelText: '保留现有内容'
                });
                if (ok) {
                  conflicts.forEach(function (c) {
                    if (c.key === 'slug') helpers.slugEl.value = c.next;
                    if (c.key === 'summary') summaryEl.value = c.next;
                    if (c.key === 'seo_title') seoTitleEl.value = c.next;
                    if (c.key === 'seo_description') seoDescEl.value = c.next;
                    if (c.key === 'tags') {
                      state.tags = [];
                      c.rawTags.forEach(function (t) { addTagName(t, true); });
                      renderTagsFn();
                    }
                  });
                  updateRedirectHint(helpers.slugEl.value.trim());
                  API.toast('已应用 AI SEO / GEO 建议', 'success');
                } else if (filled.length) {
                  API.toast('已填充空白字段：' + filled.join('、'), 'success');
                }
              } else {
                var msg = filled.length ? '已自动填充：' + filled.join('、') : 'AI 建议与当前内容一致';
                if (isPublishedLocked && sug.slug && sug.slug !== helpers.slugEl.value.trim()) {
                  msg += '（已发布文章已锁定原 Slug）';
                }
                API.toast(msg, 'success');
              }
              updateCharCounters();
              helpers.updatePermalinkActions();
              helpers.markDirty();
            } catch (err) {
              if (!activeSession) return;
              if (err.name === 'AbortError') {
                API.toast('已取消 AI 生成', 'info');
              } else {
                API.toast(err.message || 'AI 生成失败', 'error');
              }
            } finally {
              state.aiAbort = null;
              if (activeSession) {
                API.setButtonLoading(aiBtn, false);
                aiCancelBtn.hidden = true;
              }
            }
          });
        }
      },
      onSave: async function (targetStatus, helpers) {
        helpers.resetValidationErrors();
        var ok = true;
        var title = helpers.titleEl.value.trim();
        var slug = helpers.slugEl.value.trim();

        if (!title) {
          helpers.showFieldError('title', '请输入文章标题');
          ok = false;
        }
        if (!slug) {
          helpers.showFieldError('slug', '请输入文章 Slug（仅小写字母、数字和连字符）');
          ok = false;
        } else if (!SLUG_RE.test(slug) || slug.length > 120) {
          helpers.showFieldError('slug', 'Slug 仅允许小写字母、数字与单个连字符，长度不超过 120');
          ok = false;
        }
        if (!ok) {
          API.toast('请先修正标红的表单项', 'warning');
          return null;
        }

        var catVal = catEl.value ? Number(catEl.value) : null;
        var payload = {
          title: title,
          slug: slug,
          content_md: helpers.mdEditor.getValue(),
          summary: summaryEl.value.trim(),
          card_mode: cardModeEl.value,
          cover_images: state.covers.filter(function (c) { return String(c.url || '').trim() !== ''; }),
          category_id: catVal,
          tags: state.tags.slice(),
          status: targetStatus,
          is_pinned: pinnedEl.checked,
          is_carousel: carouselEl.checked,
          is_featured: featuredEl.checked,
          seo_title: seoTitleEl.value.trim(),
          seo_description: seoDescEl.value.trim()
        };

        // 仅用户手动修改日期或点「设为当前」时发送转换后的 RFC3339；否则原样保留服务端时间（避免精度丢失触发 L2 重建）
        if (state.publishedAtModified) {
          var customRFC = datetimeLocalToRFC3339(publishedAtEl.value);
          if (customRFC) {
            payload.published_at = customRFC;
          }
        } else if (state.rawPublishedAt) {
          payload.published_at = state.rawPublishedAt;
        }

        try {
          // 仅修改了置顶/首页轮播/首页推荐且未改动正文/标题/分类/标签/封面/发布时间/发布状态时，走轻量推荐位接口避免大正文触发上游 WAF
          var isFlagsOnlyUpdate = state.id > 0 &&
            targetStatus === originalStatus &&
            computeNonFlagSnapshot(helpers.mdEditor, helpers) === savedNonFlagSnapshot;
          var res = isFlagsOnlyUpdate
            ? await API.put('/api/posts/' + state.id + '/flags', {
              is_pinned: payload.is_pinned,
              is_carousel: payload.is_carousel,
              is_featured: payload.is_featured
            })
            : (state.id > 0
              ? await API.put('/api/posts/' + state.id, payload)
              : await API.post('/api/posts', payload));
          var saved = res.post;
          state.id = saved.id;
          originalStatus = saved.status;
          originalSlug = saved.slug;
          state.rawPublishedAt = saved.published_at || '';
          state.publishedAtModified = false;
          publishedAtEl.value = toDatetimeLocalValue(state.rawPublishedAt);
          savedNonFlagSnapshot = computeNonFlagSnapshot(helpers.mdEditor, helpers);

          updateRedirectHint(saved.slug);
          helpers.markClean(saved.id, saved.status);

          if (!postId) {
            postId = saved.id;
            history.replaceState(null, '', '#posts/' + saved.id);
            var postTitleEl = document.getElementById('topbar-title');
            if (postTitleEl) postTitleEl.textContent = '编辑文章';
            window.dispatchEvent(new CustomEvent('zblog:route-synced', { detail: { hash: '#posts/' + saved.id } }));
          }

          var msg = saved.status === 'published' ? '已保存并触发静态化' : '草稿已保存';
          if (res.build && res.build.message) {
            msg = res.build.message;
          }
          if (res.redirect_created) {
            msg += '（已自动创建 301 重定向）';
          }
          API.toast(msg, 'success');
          return saved;
        } catch (err) {
          if (err.field === 'slug') {
            helpers.showFieldError('slug', err.message);
          } else if (err.field === 'title') {
            helpers.showFieldError('title', err.message);
          }
          API.toast(err.message || '保存失败', 'error');
          return null;
        }
      }
    });
  }

  /* ==================== 独立页编辑器 ==================== */

  async function renderPageEditor(container, pageId, appState, navigate) {
    unmount();
    var entryHash = window.location.hash || '#dashboard';
    container.innerHTML = '<div class="boot-loading" style="min-height:320px;"><span class="spinner"></span><span>正在准备独立页编辑器...</span></div>';

    var page = {
      id: 0,
      title: '',
      slug: '',
      content_md: '',
      template: 'page',
      status: 'draft',
      sort_order: 0,
      show_in_nav: true,
      seo_title: '',
      seo_description: ''
    };

    if (pageId) {
      try {
        page = await API.get('/api/pages/' + pageId);
        if ((window.location.hash || '#dashboard') !== entryHash) return;
      } catch (err) {
        if ((window.location.hash || '#dashboard') !== entryHash) return;
        container.innerHTML = '<div class="card"><div class="empty-state">' + ICONS.svg('alert-triangle', 'icon-xl') +
          '<div class="empty-state-title">无法加载独立页数据</div><div>' + esc(err.message) + '</div>' +
          '<button type="button" class="btn" id="btn-back-pages">返回页面列表</button></div></div>';
        var backBtn = document.getElementById('btn-back-pages');
        if (backBtn) backBtn.addEventListener('click', function () { navigate('#pages'); });
        return;
      }
    }

    var state = {
      id: page.id || 0
    };

    var optionsHTML =
      '<details class="te-accordion" open>' +
        '<summary class="te-accordion-summary"><span>页面属性与导航</span>' + ICONS.svg('chevron-down') + '</summary>' +
        '<div class="te-accordion-body">' +
          '<div class="form-group">' +
            '<label class="form-label" for="pg-tmpl">页面模板</label>' +
            '<select id="pg-tmpl" class="select">' +
              '<option value="page"' + (page.template === 'page' ? ' selected' : '') + '>普通阅读页 (page)</option>' +
              '<option value="links"' + (page.template === 'links' ? ' selected' : '') + '>友情链接页 (links)</option>' +
            '</select>' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="pg-sort">导航排序（越小越靠前）</label>' +
            '<input id="pg-sort" type="number" class="input" value="' + (page.sort_order || 0) + '">' +
          '</div>' +
          '<div class="switch-row">' +
            '<label class="switch-label" for="pg-nav">在默认顶部导航栏显示</label>' +
            '<label class="switch"><input id="pg-nav" type="checkbox"' + (page.show_in_nav ? ' checked' : '') + '><span class="switch-slider"></span></label>' +
          '</div>' +
        '</div>' +
      '</details>' +

      '<details class="te-accordion" open>' +
        '<summary class="te-accordion-summary"><span>SEO 元信息</span>' + ICONS.svg('chevron-down') + '</summary>' +
        '<div class="te-accordion-body">' +
          '<div class="form-group">' +
            '<label class="form-label" for="pg-seo-t"><span>SEO 标题</span></label>' +
            '<input type="text" id="pg-seo-t" class="input" placeholder="留空默认使用页面标题" value="' + esc(page.seo_title) + '">' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="pg-seo-d"><span>SEO 描述</span><span class="te-char-counter" id="pg-seo-desc-counter">0 / 160</span></label>' +
            '<textarea id="pg-seo-d" class="textarea" rows="3" placeholder="中文建议 70–110 字，英文 120–160 字符，留空自动提取正文摘要">' + esc(page.seo_description) + '</textarea>' +
          '</div>' +
        '</div>' +
      '</details>';

    var tmplEl, sortEl, navEl, seoTitleEl, seoDescEl, seoDescCounterEl, reservedNoticeEl, studioRef;

    function updateReservedHint(slugVal) {
      if (!reservedNoticeEl) return;
      reservedNoticeEl.hidden = !isReservedPageSlug(slugVal, appState);
    }

    function updateCharCounters() {
      if (seoDescCounterEl && seoDescEl) {
        var len = seoDescEl.value.trim().length;
        seoDescCounterEl.textContent = len + ' / 160';
        seoDescCounterEl.classList.toggle('is-over', len > 160);
        seoDescCounterEl.classList.toggle('is-warn', len >= 140 && len <= 160);
      }
    }

    studioRef = mountStudio(container, {
      kind: 'page',
      entityId: state.id,
      listHash: '#pages',
      status: page.status || 'draft',
      title: page.title || '',
      slug: page.slug || '',
      contentMD: page.content_md || '',
      ids: {
        title: 'pg-title',
        titleErr: 'pg-title-err',
        slug: 'pg-slug',
        slugErr: 'pg-slug-err',
        content: 'pg-content'
      },
      titlePlaceholder: '输入独立页标题（如：关于本站）...',
      slugPlaceholder: 'about 或 links',
      permalinkPrefix: '/',
      contentPlaceholder: '使用标准 GFM Markdown 编写独立页正文内容...',
      defaultDownloadTitle: 'page',
      headerExtraHTML:
        '<div class="form-hint">独立页挂载于根路径 /{slug}/，系统自动拦截 posts、categories、tags、archives、search、api 等保留路径。</div>' +
        '<div id="pg-reserved-hint" class="inline-notice inline-notice-warn" hidden>' +
          ICONS.svg('alert-triangle') +
          '<span>当前 Slug 命中系统保留路径或后台入口前缀，请更换其他路径名称。</span>' +
        '</div>',
      optionsHTML: optionsHTML,
      supportsCover: false,
      previewBasePath: '/preview/pages/',
      siteURL: appState.siteURL,
      navigate: navigate,
      getPermalinkPath: function (slug) {
        return '/' + slug + '/';
      },
      onSlugInput: function (slugVal) {
        updateReservedHint(slugVal);
      },
      getDraftSnapshot: function (mdEd, helpers) {
        var h = helpers || studioRef;
        return {
          title: h ? h.titleEl.value : page.title,
          slug: h ? h.slugEl.value : page.slug,
          content_md: mdEd ? mdEd.getValue() : page.content_md,
          seo_title: seoTitleEl ? seoTitleEl.value : page.seo_title,
          seo_description: seoDescEl ? seoDescEl.value : page.seo_description
        };
      },
      hasDraftDifference: function (draft, baseline) {
        if (!draft || !baseline) return false;
        var hasContent = Boolean(
          String(draft.title || '').trim() ||
          String(draft.slug || '').trim() ||
          String(draft.content_md || '').trim() ||
          String(draft.seo_title || '').trim() ||
          String(draft.seo_description || '').trim()
        );
        if (!hasContent) return false;
        return String(draft.title || '') !== String(baseline.title || '') ||
          String(draft.slug || '') !== String(baseline.slug || '') ||
          String(draft.content_md || '') !== String(baseline.content_md || '') ||
          String(draft.seo_title || '') !== String(baseline.seo_title || '') ||
          String(draft.seo_description || '') !== String(baseline.seo_description || '');
      },
      applyLocalDraft: function (draft, helpers) {
        if (typeof draft.title === 'string') helpers.titleEl.value = draft.title;
        if (typeof draft.slug === 'string') helpers.slugEl.value = draft.slug;
        if (typeof draft.content_md === 'string') helpers.mdEditor.setValue(draft.content_md, { silent: true });
        if (typeof draft.seo_title === 'string' && seoTitleEl) seoTitleEl.value = draft.seo_title;
        if (typeof draft.seo_description === 'string' && seoDescEl) seoDescEl.value = draft.seo_description;
        updateCharCounters();
        updateReservedHint(helpers.slugEl.value.trim());
        helpers.updatePermalinkActions();
      },
      computeDirtySnapshot: function (mdEd, helpers) {
        var h = helpers || studioRef;
        return JSON.stringify({
          title: h ? h.titleEl.value : '',
          slug: h ? h.slugEl.value : '',
          content_md: mdEd ? mdEd.getValue() : '',
          template: tmplEl ? tmplEl.value : 'page',
          sort_order: sortEl ? sortEl.value : '0',
          show_in_nav: navEl ? navEl.checked : false,
          seo_title: seoTitleEl ? seoTitleEl.value : '',
          seo_description: seoDescEl ? seoDescEl.value : ''
        });
      },
      bindOptions: function (helpers) {
        tmplEl = document.getElementById('pg-tmpl');
        sortEl = document.getElementById('pg-sort');
        navEl = document.getElementById('pg-nav');
        seoTitleEl = document.getElementById('pg-seo-t');
        seoDescEl = document.getElementById('pg-seo-d');
        seoDescCounterEl = document.getElementById('pg-seo-desc-counter');
        reservedNoticeEl = document.getElementById('pg-reserved-hint');

        tmplEl.addEventListener('change', helpers.markDirty);
        sortEl.addEventListener('input', helpers.markDirty);
        navEl.addEventListener('change', helpers.markDirty);
        seoTitleEl.addEventListener('input', helpers.markDirty);
        seoDescEl.addEventListener('input', function () {
          updateCharCounters();
          helpers.markDirty();
        });
        updateCharCounters();
        updateReservedHint(helpers.slugEl.value.trim());
      },
      onSave: async function (targetStatus, helpers) {
        helpers.resetValidationErrors();
        var ok = true;
        var title = helpers.titleEl.value.trim();
        var slug = helpers.slugEl.value.trim();

        if (!title) {
          helpers.showFieldError('title', '请输入独立页标题');
          ok = false;
        }
        if (!slug) {
          helpers.showFieldError('slug', '请输入独立页 Slug（如 about 或 links）');
          ok = false;
        } else if (!SLUG_RE.test(slug) || slug.length > 120) {
          helpers.showFieldError('slug', 'Slug 仅允许小写字母、数字与单个连字符，长度不超过 120');
          ok = false;
        } else if (isReservedPageSlug(slug, appState)) {
          helpers.showFieldError('slug', '该 Slug 为系统保留路径或后台入口前缀，请更换其他名称');
          ok = false;
        }
        if (!ok) {
          API.toast('请先修正标红的表单项', 'warning');
          return null;
        }

        var payload = {
          title: title,
          slug: slug,
          content_md: helpers.mdEditor.getValue(),
          template: tmplEl.value,
          status: targetStatus,
          sort_order: Number(sortEl.value || 0),
          show_in_nav: navEl.checked,
          seo_title: seoTitleEl.value.trim(),
          seo_description: seoDescEl.value.trim()
        };

        try {
          var res = state.id > 0
            ? await API.put('/api/pages/' + state.id, payload)
            : await API.post('/api/pages', payload);
          var saved = res.page;
          state.id = saved.id;
          helpers.markClean(saved.id, saved.status);

          if (!pageId) {
            pageId = saved.id;
            history.replaceState(null, '', '#pages/' + saved.id);
            var pageTitleEl = document.getElementById('topbar-title');
            if (pageTitleEl) pageTitleEl.textContent = '编辑独立页';
            window.dispatchEvent(new CustomEvent('zblog:route-synced', { detail: { hash: '#pages/' + saved.id } }));
          }

          var msg = saved.status === 'published' ? '独立页已发布并触发静态化' : '独立页草稿已保存';
          if (res.build && res.build.message) {
            msg = res.build.message;
          }
          API.toast(msg, 'success');
          return saved;
        } catch (err) {
          if (err.field === 'slug') {
            helpers.showFieldError('slug', err.message);
          } else if (err.field === 'title') {
            helpers.showFieldError('title', err.message);
          }
          API.toast(err.message || '保存独立页失败', 'error');
          return null;
        }
      }
    });
  }

  window.ZBlogEditor = {
    renderPostEditor: renderPostEditor,
    renderPageEditor: renderPageEditor,
    openMediaPickerModal: openMediaPickerModal,
    isDirty: isDirty,
    confirmLeaveIfDirty: confirmLeaveIfDirty,
    unmount: unmount
  };
})();
