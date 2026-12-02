/* zBlog 顶部导航可视化管理模块（支持二级下拉、60 枚彩色 SVG 图标选择与快捷添加） */
(function () {
  'use strict';

  var API = window.ZBlogAPI;
  var ICONS = window.ZBlogIcons;
  var esc = API.escapeHTML;
  var navLoadSeq = 0;

  function renderColorIcon(iconId, extraCls) {
    var id = String(iconId || '').trim();
    if (!id) {
      return '<span style="font-size:11px;color:var(--text-muted);">无</span>';
    }
    var cls = extraCls ? 'icon-color ' + extraCls : 'icon-color';
    return '<svg class="' + cls + '" aria-hidden="true"><use href="' + esc(API.apiURL('/assets/theme-sprite.svg#' + id)) + '"></use></svg>';
  }

  function cloneNavItems(list) {
    return (list || []).map(function (item) {
      return {
        id: item.id || '',
        label: item.label || '',
        url: item.url || '/',
        icon: item.icon || '',
        open_new: Boolean(item.open_new),
        children: (item.children || []).map(function (ch) {
          return {
            id: ch.id || '',
            label: ch.label || '',
            url: ch.url || '/',
            icon: ch.icon || '',
            open_new: Boolean(ch.open_new)
          };
        })
      };
    });
  }

  function openColorIconPickerModal(colorIcons, currentIcon, onSelect) {
    var list = colorIcons || [];
    var tilesHTML = list.map(function (ic) {
      var activeCls = currentIcon === ic.id ? ' active' : '';
      return '<button type="button" class="color-icon-tile' + activeCls + '" data-pick-icon="' + esc(ic.id) + '" data-icon-kw="' + esc((ic.label + ' ' + ic.id).toLowerCase()) + '" title="' + esc(ic.id) + '">' +
        renderColorIcon(ic.id, 'icon-color-lg') +
        '<span>' + esc(ic.label) + '</span>' +
      '</button>';
    }).join('');

    var ov = API.openModal({
      title: '选择导航彩色图标',
      large: true,
      body:
        '<div class="color-icon-toolbar">' +
          '<div class="search-box">' +
            ICONS.svg('search') +
            '<input type="search" class="input" id="color-icon-search" placeholder="搜索图标名称或 ID...">' +
          '</div>' +
          '<div class="color-icon-toolbar__right">' +
            '<span class="color-icon-count" id="color-icon-count">共 ' + list.length + ' 枚</span>' +
            '<button type="button" class="btn btn-sm' + (!currentIcon ? ' btn-primary' : '') + '" data-pick-icon="">' +
              ICONS.svg('slash') + '<span>不使用图标</span>' +
            '</button>' +
          '</div>' +
        '</div>' +
        '<div class="color-icon-grid" id="color-icon-grid">' + tilesHTML + '</div>' +
        '<div class="empty-state" id="color-icon-empty" style="display:none;padding:24px;">未找到匹配的彩色图标</div>'
    });
    if (!ov) return;

    var searchInp = ov.querySelector('#color-icon-search');
    var countEl = ov.querySelector('#color-icon-count');
    var gridEl = ov.querySelector('#color-icon-grid');
    var emptyEl = ov.querySelector('#color-icon-empty');
    if (searchInp && gridEl && emptyEl) {
      searchInp.addEventListener('input', function () {
        var kw = searchInp.value.trim().toLowerCase();
        var visible = 0;
        gridEl.querySelectorAll('.color-icon-tile').forEach(function (tile) {
          var hit = !kw || (tile.getAttribute('data-icon-kw') || '').indexOf(kw) >= 0;
          tile.style.display = hit ? '' : 'none';
          if (hit) visible++;
        });
        if (countEl) {
          countEl.textContent = kw ? ('匹配 ' + visible + ' / ' + list.length) : ('共 ' + list.length + ' 枚');
        }
        gridEl.style.display = visible > 0 ? '' : 'none';
        emptyEl.style.display = visible > 0 ? 'none' : '';
      });
    }

    ov.querySelectorAll('[data-pick-icon]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var picked = btn.getAttribute('data-pick-icon') || '';
        API.closeModal();
        onSelect(picked);
      });
    });
  }

  function openQuickAddCategoryModal(categories, onAdd) {
    var listHTML = categories.length === 0
      ? '<div class="empty-state" style="padding:24px;">暂无分类，请先在「分类」模块创建</div>'
      : '<div style="display:flex;flex-direction:column;gap:8px;">' +
          '<button type="button" class="btn" id="btn-qcat-group" style="justify-content:flex-start;">' +
            renderColorIcon('color-archive') +
            '<span>一键添加「分类」下拉分组（含全部 ' + categories.length + ' 个子分类）</span>' +
          '</button>' +
          '<div class="form-hint" style="margin:6px 0 2px;">或点击单个分类作为独立一级导航添加（含子分类的一级分类将自动附带二级下拉）：</div>' +
          categories.map(function (c) {
            var isChild = Boolean(c.parent_id && Number(c.parent_id) > 0);
            var subCount = (c.children && c.children.length) ? c.children.length : 0;
            return '<button type="button" class="btn btn-ghost" data-qcat-id="' + c.id + '" style="justify-content:space-between;border:1px solid var(--border-subtle);' + (isChild ? 'padding-left:26px;' : '') + '">' +
              '<span style="display:inline-flex;align-items:center;gap:8px;">' +
                (isChild ? ICONS.svg('corner-down-right') : renderColorIcon('color-tag')) +
                '<span>' + esc(c.name) + '</span>' +
                (subCount > 0 ? '<span class="badge">含 ' + subCount + ' 个子分类</span>' : '') +
              '</span>' +
              '<span class="post-slug-sub">/categories/' + esc(c.slug) + '/</span>' +
            '</button>';
          }).join('') +
        '</div>';

    var ov = API.openModal({ title: '从分类快捷添加导航', body: listHTML });
    if (!ov) return;

    var grpBtn = ov.querySelector('#btn-qcat-group');
    if (grpBtn) {
      grpBtn.addEventListener('click', function () {
        API.closeModal();
        var mapped = categories.map(function (c) {
          return { id: 'cat-' + c.id, label: c.name, url: '/categories/' + c.slug + '/', icon: 'color-tag', open_new: false };
        });
        if (mapped.length > 20) {
          API.toast('单个下拉菜单最多 20 项，已自动截取前 20 个分类', 'warning');
          mapped = mapped.slice(0, 20);
        }
        onAdd({
          id: 'categories-' + Date.now(),
          label: '分类',
          url: '#',
          icon: 'color-archive',
          open_new: false,
          children: mapped
        });
      });
    }
    ov.querySelectorAll('[data-qcat-id]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var cid = Number(btn.getAttribute('data-qcat-id'));
        var found = categories.find(function (x) { return x.id === cid; });
        if (found) {
          API.closeModal();
          var childItems = (!found.parent_id && Array.isArray(found.children) && found.children.length > 0)
            ? found.children.map(function (ch) {
                return { id: 'cat-' + ch.id, label: ch.name, url: '/categories/' + ch.slug + '/', icon: 'color-tag', open_new: false };
              })
            : [];
          if (childItems.length > 20) {
            API.toast('单个下拉菜单最多 20 项，已自动截取前 20 个分类', 'warning');
            childItems = childItems.slice(0, 20);
          }
          onAdd({
            id: 'cat-' + found.id + '-' + Date.now(),
            label: found.name,
            url: '/categories/' + found.slug + '/',
            icon: childItems.length > 0 ? 'color-archive' : 'color-tag',
            open_new: false,
            children: childItems
          });
        }
      });
    });
  }

  function openQuickAddPageModal(pages, onAdd) {
    var listHTML = pages.length === 0
      ? '<div class="empty-state" style="padding:24px;">暂无独立页，请先在「独立页」模块创建</div>'
      : '<div style="display:flex;flex-direction:column;gap:8px;">' +
          pages.map(function (p) {
            var icon = p.slug === 'about' ? 'color-user' : ((p.slug === 'links' || p.template === 'links') ? 'color-link' : 'color-folder');
            return '<button type="button" class="btn btn-ghost" data-qpage-id="' + p.id + '" style="justify-content:space-between;border:1px solid var(--border-subtle);">' +
              '<span style="display:inline-flex;align-items:center;gap:8px;">' + renderColorIcon(icon) + '<span>' + esc(p.title) + '</span>' +
                (p.status !== 'published' ? '<span class="badge">草稿</span>' : '') +
              '</span>' +
              '<span class="post-slug-sub">/' + esc(p.slug) + '/</span>' +
            '</button>';
          }).join('') +
        '</div>';

    var ov = API.openModal({ title: '从独立页快捷添加导航', body: listHTML });
    if (!ov) return;

    ov.querySelectorAll('[data-qpage-id]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var pid = Number(btn.getAttribute('data-qpage-id'));
        var found = pages.find(function (x) { return x.id === pid; });
        if (found) {
          var icon = found.slug === 'about' ? 'color-user' : ((found.slug === 'links' || found.template === 'links') ? 'color-link' : 'color-folder');
          API.closeModal();
          onAdd({
            id: 'page-' + found.id + '-' + Date.now(),
            label: found.title,
            url: '/' + found.slug + '/',
            icon: icon,
            open_new: false,
            children: []
          });
        }
      });
    });
  }

  async function renderNavManager(ws) {
    var routeSeq = ws.dataset.routeSeq || '';
    var seq = ++navLoadSeq;
    ws.innerHTML = '<div class="boot-loading" style="min-height:240px;"><span class="spinner"></span><span>加载顶部导航配置...</span></div>';

    var data, categories, pages;
    try {
      var resAll = await Promise.all([
        API.get('/api/nav'),
        API.get('/api/categories'),
        API.get('/api/pages')
      ]);
      if (seq !== navLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      data = resAll[0] || {};
      categories = (resAll[1] && resAll[1].items) || [];
      pages = (resAll[2] && resAll[2].items) || [];
    } catch (err) {
      if (seq !== navLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      API.setContainerLoading(ws, false);
      ws.innerHTML = '<div class="card"><div class="empty-state">' + ICONS.svg('alert-triangle', 'icon-xl') + '<div>加载顶部导航失败：' + esc(err.message) + '</div></div></div>';
      return;
    }

    var initialMaxVisible = Number(data.max_visible);
    if (!Number.isInteger(initialMaxVisible) || initialMaxVisible < 2 || initialMaxVisible > 12) {
      initialMaxVisible = 4;
    }

    var state = {
      items: cloneNavItems(data.items || []),
      defaultItems: cloneNavItems(data.default_items || []),
      colorIcons: data.color_icons || [],
      isCustom: Boolean(data.is_custom),
      maxVisible: initialMaxVisible,
      maxVisibleRaw: String(initialMaxVisible)
    };

    function renderUI() {
      var statusBadge = state.isCustom
        ? '<span class="badge badge-brand">已启用自定义导航（' + state.items.length + ' 项）</span>'
        : '<span class="badge">当前使用自动默认导航</span>';

      var listHTML = '';
      if (state.items.length === 0) {
        var defPreview = state.defaultItems.map(function (it) {
          return '<span class="badge" style="gap:5px;">' + renderColorIcon(it.icon) + '<span>' + esc(it.label) + '</span></span>';
        }).join('');
        listHTML =
          '<div class="card"><div class="empty-state">' +
            ICONS.svg('compass', 'icon-xl') +
            '<div class="empty-state-title">尚未配置自定义导航</div>' +
            '<div>前台当前按「首页 + 分类下拉 + 归档 + 导航独立页」自动生成顶部导航：</div>' +
            '<div style="display:flex;flex-wrap:wrap;gap:6px;justify-content:center;margin:6px 0 10px;">' + defPreview + '</div>' +
            '<div class="toolbar-group">' +
              '<button type="button" class="btn btn-primary btn-sm" id="btn-empty-load-def">载入默认导航并微调</button>' +
              '<button type="button" class="btn btn-sm" id="btn-empty-add-nav">新增空白导航项</button>' +
            '</div>' +
          '</div></div>';
      } else {
        listHTML = '<div class="nav-builder-list">' + state.items.map(function (item, idx) {
          var children = item.children || [];
          var childHTML = children.length === 0 ? '' :
            '<div class="nav-children">' + children.map(function (ch, cidx) {
              return '<div class="nav-child-row">' +
                '<span style="color:var(--text-muted);display:inline-flex;justify-content:center;">' + ICONS.svg('corner-down-right') + '</span>' +
                '<button type="button" class="nav-icon-btn" data-child-icon="' + idx + ':' + cidx + '" title="选择子菜单彩色图标">' + renderColorIcon(ch.icon) + '</button>' +
                '<input id="nav-child-label-' + idx + '-' + cidx + '" name="nav_child_label[]" class="input" data-child-field="' + idx + ':' + cidx + ':label" value="' + esc(ch.label) + '" placeholder="子菜单名称" aria-label="子菜单名称">' +
                '<input id="nav-child-url-' + idx + '-' + cidx + '" name="nav_child_url[]" class="input" data-child-field="' + idx + ':' + cidx + ':url" value="' + esc(ch.url) + '" placeholder="/path/ 或 https://..." aria-label="子菜单链接">' +
                '<label class="nav-open-new" for="nav-child-new-' + idx + '-' + cidx + '"><input id="nav-child-new-' + idx + '-' + cidx + '" name="nav_child_open_new[]" type="checkbox" data-child-new="' + idx + ':' + cidx + '"' + (ch.open_new ? ' checked' : '') + '><span>新窗口</span></label>' +
                '<div class="nav-row-actions">' +
                  '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-child-up="' + idx + ':' + cidx + '" ' + (cidx === 0 ? 'disabled' : '') + ' title="上移">' + ICONS.svg('arrow-up') + '</button>' +
                  '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-child-down="' + idx + ':' + cidx + '" ' + (cidx === children.length - 1 ? 'disabled' : '') + ' title="下移">' + ICONS.svg('arrow-down') + '</button>' +
                  '<button type="button" class="btn btn-danger btn-icon btn-sm" data-child-del="' + idx + ':' + cidx + '" title="删除子菜单">' + ICONS.svg('trash-2') + '</button>' +
                '</div>' +
              '</div>';
            }).join('') + '</div>';

          return '<div class="nav-item-card">' +
            '<div class="nav-item-row">' +
              '<button type="button" class="nav-icon-btn" data-item-icon="' + idx + '" title="选择彩色图标">' + renderColorIcon(item.icon) + '</button>' +
              '<input id="nav-item-label-' + idx + '" name="nav_label[]" class="input" data-item-field="' + idx + ':label" value="' + esc(item.label) + '" placeholder="导航名称（如：首页）" aria-label="导航名称">' +
              '<input id="nav-item-url-' + idx + '" name="nav_url[]" class="input" data-item-field="' + idx + ':url" value="' + esc(item.url) + '" placeholder="/ 或 https://... 或 # 分组" aria-label="链接地址">' +
              '<label class="nav-open-new" for="nav-item-new-' + idx + '"><input id="nav-item-new-' + idx + '" name="nav_open_new[]" type="checkbox" data-item-new="' + idx + '"' + (item.open_new ? ' checked' : '') + '><span>新窗口</span></label>' +
              '<div class="nav-row-actions">' +
                '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-item-up="' + idx + '" ' + (idx === 0 ? 'disabled' : '') + ' title="上移">' + ICONS.svg('arrow-up') + '</button>' +
                '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-item-down="' + idx + '" ' + (idx === state.items.length - 1 ? 'disabled' : '') + ' title="下移">' + ICONS.svg('arrow-down') + '</button>' +
                '<button type="button" class="btn btn-sm" data-item-add-child="' + idx + '">' + ICONS.svg('plus') + '<span>子菜单</span></button>' +
                '<button type="button" class="btn btn-danger btn-icon btn-sm" data-item-del="' + idx + '" title="删除">' + ICONS.svg('trash-2') + '</button>' +
              '</div>' +
            '</div>' +
            childHTML +
          '</div>';
        }).join('') + '</div>';
      }

      ws.innerHTML =
        '<div class="toolbar">' +
          '<div class="toolbar-group">' +
            statusBadge +
            '<button type="button" class="btn btn-sm" id="btn-nav-add">' + ICONS.svg('plus') + '<span>新增一级导航</span></button>' +
            '<button type="button" class="btn btn-sm" id="btn-nav-from-cat">' + ICONS.svg('folder') + '<span>从分类快捷添加</span></button>' +
            '<button type="button" class="btn btn-sm" id="btn-nav-from-page">' + ICONS.svg('layers') + '<span>从独立页快捷添加</span></button>' +
          '</div>' +
          '<div class="toolbar-group">' +
            '<button type="button" class="btn btn-sm btn-ghost" id="btn-nav-load-default">载入默认导航</button>' +
            '<button type="button" class="btn btn-sm btn-danger" id="btn-nav-reset">' + ICONS.svg('rotate-ccw') + '<span>恢复自动默认</span></button>' +
            '<button type="button" class="btn btn-sm btn-primary" id="btn-nav-save">' + ICONS.svg('check') + '<span>保存并静态化</span></button>' +
          '</div>' +
        '</div>' +
        '<div class="nav-max-card">' +
          '<div class="nav-max-info">' +
            '<label class="nav-max-title" for="nav-max-visible">桌面端最大显示数</label>' +
            '<div class="form-hint" style="margin-top:2px;">包含「更多」在内，超出时从第 N 项起自动折叠进「更多」下拉菜单</div>' +
          '</div>' +
          '<div class="nav-max-control">' +
            '<input id="nav-max-visible" name="nav_max_visible" type="number" min="2" max="12" step="1" class="input" value="' + esc(state.maxVisibleRaw) + '">' +
            '<span class="nav-max-unit">项（2–12）</span>' +
          '</div>' +
        '</div>' +
        listHTML +
        '<div class="inline-notice inline-notice-info" style="margin-top:16px;">' +
          ICONS.svg('info') +
          '<span>当桌面端导航项超过「桌面端最大显示数」或顶栏可用宽度时，超出项会自动折叠进「更多」下拉菜单，不影响移动端抽屉。</span>' +
        '</div>';

      var maxVisibleEl = document.getElementById('nav-max-visible');
      if (maxVisibleEl) {
        maxVisibleEl.addEventListener('input', function () {
          state.maxVisibleRaw = maxVisibleEl.value.trim();
        });
      }

      function addBlankTopItem() {
        if (state.items.length >= 20) {
          API.toast('一级导航最多支持配置 20 项', 'warning');
          return;
        }
        state.items.push({ id: 'nav-' + Date.now(), label: '', url: '/', icon: 'color-compass', open_new: false, children: [] });
        renderUI();
      }

      document.getElementById('btn-nav-add').addEventListener('click', addBlankTopItem);
      var emptyAddBtn = document.getElementById('btn-empty-add-nav');
      if (emptyAddBtn) emptyAddBtn.addEventListener('click', addBlankTopItem);

      function loadDefaultsIntoEditor() {
        state.items = cloneNavItems(state.defaultItems);
        API.toast('已载入推荐默认导航，调整完成后点击「保存并静态化」生效', 'info');
        renderUI();
      }
      document.getElementById('btn-nav-load-default').addEventListener('click', loadDefaultsIntoEditor);
      var emptyDefBtn = document.getElementById('btn-empty-load-def');
      if (emptyDefBtn) emptyDefBtn.addEventListener('click', loadDefaultsIntoEditor);

      document.getElementById('btn-nav-from-cat').addEventListener('click', function () {
        openQuickAddCategoryModal(categories, function (newItem) {
          if (state.items.length >= 20) {
            API.toast('一级导航最多支持配置 20 项', 'warning');
            return;
          }
          state.items.push(newItem);
          renderUI();
        });
      });

      document.getElementById('btn-nav-from-page').addEventListener('click', function () {
        openQuickAddPageModal(pages, function (newItem) {
          if (state.items.length >= 20) {
            API.toast('一级导航最多支持配置 20 项', 'warning');
            return;
          }
          state.items.push(newItem);
          renderUI();
        });
      });

      document.getElementById('btn-nav-reset').addEventListener('click', async function () {
        var ok = await API.confirmDialog({
          title: '恢复自动默认导航',
          message: '确认清空自定义顶部导航并恢复前台自动默认导航吗？保存后将自动重建静态站点。',
          confirmText: '恢复默认',
          danger: true
        });
        if (!ok) return;
        var resetBtn = document.getElementById('btn-nav-reset');
        API.setButtonLoading(resetBtn, true, '恢复中...');
        try {
          var res = await API.put('/api/nav', { items: [] });
          state.items = [];
          state.isCustom = false;
          if (res.max_visible != null) {
            state.maxVisible = Number(res.max_visible) || 4;
            state.maxVisibleRaw = String(state.maxVisible);
          }
          API.toast((res.build && res.build.message) || '已恢复自动默认导航', 'success');
          renderUI();
        } catch (err) {
          API.toast(err.message || '恢复默认失败', 'error');
        } finally {
          API.setButtonLoading(resetBtn, false);
        }
      });

      var saveBtn = document.getElementById('btn-nav-save');
      saveBtn.addEventListener('click', async function () {
        var rawMax = String(state.maxVisibleRaw || '').trim();
        var maxVis = rawMax === '' ? 4 : Number(rawMax);
        if (!/^\d+$/.test(rawMax === '' ? '4' : rawMax) || !Number.isInteger(maxVis) || maxVis < 2 || maxVis > 12) {
          API.toast('桌面端最大显示数须为 2–12 之间的整数', 'warning');
          if (maxVisibleEl) maxVisibleEl.focus();
          return;
        }
        for (var i = 0; i < state.items.length; i++) {
          var it = state.items[i];
          if (!String(it.label || '').trim() || !String(it.url || '').trim()) {
            API.toast('第 ' + (i + 1) + ' 项导航的名称与链接不能为空', 'warning');
            return;
          }
          var chs = it.children || [];
          for (var j = 0; j < chs.length; j++) {
            if (!String(chs[j].label || '').trim() || !String(chs[j].url || '').trim()) {
              API.toast('第 ' + (i + 1) + ' 项的第 ' + (j + 1) + ' 个子菜单名称与链接不能为空', 'warning');
              return;
            }
          }
        }
        API.setButtonLoading(saveBtn, true, '保存并静态化...');
        try {
          var res = await API.put('/api/nav', { items: state.items, max_visible: maxVis });
          state.items = cloneNavItems(res.items || []);
          state.isCustom = Boolean(res.is_custom);
          state.maxVisible = Number(res.max_visible || maxVis);
          state.maxVisibleRaw = String(state.maxVisible);
          API.toast((res.build && res.build.message) || '顶部导航已保存并静态化', 'success');
          renderUI();
        } catch (err) {
          API.toast(err.message || '保存导航失败', 'error');
        } finally {
          API.setButtonLoading(saveBtn, false);
        }
      });

      // 一级项事件绑定
      ws.querySelectorAll('[data-item-icon]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var i = Number(btn.getAttribute('data-item-icon'));
          openColorIconPickerModal(state.colorIcons, state.items[i].icon, function (picked) {
            state.items[i].icon = picked;
            renderUI();
          });
        });
      });
      ws.querySelectorAll('[data-item-field]').forEach(function (inp) {
        inp.addEventListener('input', function () {
          var parts = inp.getAttribute('data-item-field').split(':');
          state.items[Number(parts[0])][parts[1]] = inp.value;
        });
      });
      ws.querySelectorAll('[data-item-new]').forEach(function (cb) {
        cb.addEventListener('change', function () {
          state.items[Number(cb.getAttribute('data-item-new'))].open_new = cb.checked;
        });
      });
      ws.querySelectorAll('[data-item-up]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var i = Number(btn.getAttribute('data-item-up'));
          if (i > 0) {
            var tmp = state.items[i - 1];
            state.items[i - 1] = state.items[i];
            state.items[i] = tmp;
            renderUI();
          }
        });
      });
      ws.querySelectorAll('[data-item-down]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var i = Number(btn.getAttribute('data-item-down'));
          if (i < state.items.length - 1) {
            var tmp = state.items[i + 1];
            state.items[i + 1] = state.items[i];
            state.items[i] = tmp;
            renderUI();
          }
        });
      });
      ws.querySelectorAll('[data-item-add-child]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var i = Number(btn.getAttribute('data-item-add-child'));
          state.items[i].children = state.items[i].children || [];
          if (state.items[i].children.length >= 20) {
            API.toast('单个菜单最多支持 20 个子菜单项', 'warning');
            return;
          }
          state.items[i].children.push({
            id: 'sub-' + Date.now(),
            label: '',
            url: '/',
            icon: 'color-tag',
            open_new: false
          });
          renderUI();
        });
      });
      ws.querySelectorAll('[data-item-del]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          state.items.splice(Number(btn.getAttribute('data-item-del')), 1);
          renderUI();
        });
      });

      // 子菜单事件绑定
      ws.querySelectorAll('[data-child-icon]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var p = btn.getAttribute('data-child-icon').split(':');
          var i = Number(p[0]), j = Number(p[1]);
          openColorIconPickerModal(state.colorIcons, state.items[i].children[j].icon, function (picked) {
            state.items[i].children[j].icon = picked;
            renderUI();
          });
        });
      });
      ws.querySelectorAll('[data-child-field]').forEach(function (inp) {
        inp.addEventListener('input', function () {
          var p = inp.getAttribute('data-child-field').split(':');
          state.items[Number(p[0])].children[Number(p[1])][p[2]] = inp.value;
        });
      });
      ws.querySelectorAll('[data-child-new]').forEach(function (cb) {
        cb.addEventListener('change', function () {
          var p = cb.getAttribute('data-child-new').split(':');
          state.items[Number(p[0])].children[Number(p[1])].open_new = cb.checked;
        });
      });
      ws.querySelectorAll('[data-child-up]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var p = btn.getAttribute('data-child-up').split(':');
          var i = Number(p[0]), j = Number(p[1]);
          if (j > 0) {
            var arr = state.items[i].children;
            var tmp = arr[j - 1];
            arr[j - 1] = arr[j];
            arr[j] = tmp;
            renderUI();
          }
        });
      });
      ws.querySelectorAll('[data-child-down]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var p = btn.getAttribute('data-child-down').split(':');
          var i = Number(p[0]), j = Number(p[1]);
          var arr = state.items[i].children;
          if (j < arr.length - 1) {
            var tmp = arr[j + 1];
            arr[j + 1] = arr[j];
            arr[j] = tmp;
            renderUI();
          }
        });
      });
      ws.querySelectorAll('[data-child-del]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var p = btn.getAttribute('data-child-del').split(':');
          state.items[Number(p[0])].children.splice(Number(p[1]), 1);
          renderUI();
        });
      });
    }

    renderUI();
    API.animateEnter(ws);
  }

  window.ZBlogNav = {
    renderNavManager: renderNavManager
  };
})();
