/* zBlog 注册用户管理模块（状态筛选、模糊搜索、禁用踢下线、启用与删除清理） */
(function () {
  'use strict';

  var API = window.ZBlogAPI;
  var ICONS = window.ZBlogIcons;
  var esc = API.escapeHTML;

  var userQuery = {
    status: '',
    q: '',
    page: 1,
    pageSize: 20
  };

  var activeRenderSeq = 0;

  // 仅放行相对路径（单斜杠开头）或 http(s) 绝对地址，拦截 javascript:/data: 等危险协议。
  function safeAvatarURL(raw) {
    var s = String(raw || '').trim();
    if (!s || /[\u0000-\u001f\u007f]/.test(s)) return '';
    if (/^\/([^\/]|$)/.test(s)) return s;
    if (/^https?:\/\/\S+/i.test(s)) return s;
    return '';
  }

  function safeWebsiteURL(raw) {
    var s = String(raw || '').trim();
    if (!s || /[\u0000-\u001f\u007f]/.test(s)) return '';
    if (/^https?:\/\/\S+/i.test(s)) return s;
    return '';
  }

  function getUserInitial(name) {
    var s = String(name || '').trim();
    if (!s) return 'U';
    if (typeof s.codePointAt === 'function' && typeof String.fromCodePoint === 'function') {
      var cp = s.codePointAt(0);
      if (cp !== undefined) return String.fromCodePoint(cp).toUpperCase();
    }
    return s.charAt(0).toUpperCase();
  }

  function avatarColorClass(u) {
    var seed = Number(u.id || 0);
    if (!seed) {
      var text = String(u.username || u.nickname || '');
      for (var i = 0; i < text.length; i++) {
        seed += text.charCodeAt(i);
      }
    }
    return 'user-avatar-c' + (Math.abs(seed) % 6);
  }

  function statusBadgeHTML(st) {
    if (st === 'disabled') return '<span class="badge badge-danger">已禁用</span>';
    return '<span class="badge badge-success">正常</span>';
  }

  function authorBadgeHTML(u) {
    return (u && u.is_author) ? '<span class="badge badge-brand">博主</span>' : '';
  }

  function renderAvatarHTML(u, displayName) {
    var initial = getUserInitial(displayName);
    var colorCls = avatarColorClass(u);
    var src = safeAvatarURL(u.avatar);
    if (!src) {
      return '<div class="user-avatar">' +
        '<span class="user-avatar-fallback ' + colorCls + '" aria-hidden="true">' + esc(initial) + '</span>' +
      '</div>';
    }
    return '<div class="user-avatar">' +
      '<img class="user-avatar-img" src="' + esc(src) + '" alt="' + esc(displayName) + ' 的头像" loading="lazy" data-user-avatar>' +
      '<span class="user-avatar-fallback ' + colorCls + '" data-user-avatar-fallback hidden aria-hidden="true">' + esc(initial) + '</span>' +
    '</div>';
  }

  function bindAvatarFallbacks(root) {
    if (!root) return;
    function showFallback(img) {
      img.hidden = true;
      var wrap = img.parentElement;
      if (!wrap) return;
      var fb = wrap.querySelector('[data-user-avatar-fallback]');
      if (fb) fb.hidden = false;
    }
    root.querySelectorAll('img[data-user-avatar]').forEach(function (img) {
      img.addEventListener('error', function () {
        showFallback(img);
      });
      if (img.complete && img.naturalWidth === 0) {
        showFallback(img);
      }
    });
  }

  function setCardActionsLocked(btn, locked) {
    var card = btn && btn.closest('.user-card');
    if (!card) return;
    card.querySelectorAll('.user-actions button').forEach(function (b) {
      if (b !== btn) b.disabled = locked;
    });
  }

  function openSendNotificationModal(targetUser) {
    var isAll = !targetUser;
    var targetDesc = isAll
      ? '全部正常状态注册用户（status = active）'
      : ('指定用户「' + esc(String(targetUser.nickname || '').trim() || targetUser.username || '用户') + '」（@' + esc(targetUser.username || '') + '）');

    var ov = API.openModal({
      title: isAll ? '发送全站站内通知' : '向用户发送站内通知',
      body:
        '<div class="comment-quote-preview" style="margin-bottom:12px;">' +
          '<div style="font-size:12px;color:var(--text-muted);margin-bottom:2px;">接收对象</div>' +
          '<div style="font-weight:600;">' + targetDesc + '</div>' +
        '</div>' +
        '<div class="form-group">' +
          '<label class="form-label" for="u-notif-title">通知标题 *</label>' +
          '<input id="u-notif-title" class="input" type="text" maxlength="80" placeholder="例如：网站维护通知或欢迎公告（1-80 字）">' +
        '</div>' +
        '<div class="form-group">' +
          '<label class="form-label" for="u-notif-content">通知内容 *</label>' +
          '<textarea id="u-notif-content" class="textarea" rows="4" maxlength="500" placeholder="填写站内消息正文内容（1-500 字）..."></textarea>' +
        '</div>' +
        '<div class="form-group">' +
          '<label class="form-label" for="u-notif-link">跳转链接（选填）</label>' +
          '<input id="u-notif-link" class="input" type="text" maxlength="500" placeholder="/posts/welcome.html 或 https://...">' +
        '</div>' +
        '<div id="u-notif-err" class="form-error" hidden></div>',
      footer:
        '<button type="button" class="btn" data-modal-close>取消</button>' +
        '<button type="button" class="btn btn-primary" id="btn-u-notif-send">' + ICONS.svg('send') + '<span>发送通知</span></button>'
    });
    if (!ov) return;

    var titleEl = ov.querySelector('#u-notif-title');
    var contentEl = ov.querySelector('#u-notif-content');
    var linkEl = ov.querySelector('#u-notif-link');
    var errEl = ov.querySelector('#u-notif-err');
    var sendBtn = ov.querySelector('#btn-u-notif-send');
    if (titleEl) titleEl.focus();

    sendBtn.addEventListener('click', async function () {
      errEl.hidden = true;
      var title = titleEl ? titleEl.value.trim() : '';
      var content = contentEl ? contentEl.value.trim() : '';
      var linkURL = linkEl ? linkEl.value.trim() : '';
      if (!title || title.length > 80) {
        errEl.textContent = '请输入 1-80 字的通知标题';
        errEl.hidden = false;
        if (titleEl) titleEl.focus();
        return;
      }
      if (!content || content.length > 500) {
        errEl.textContent = '请输入 1-500 字的通知内容';
        errEl.hidden = false;
        if (contentEl) contentEl.focus();
        return;
      }

      API.setButtonLoading(sendBtn, true, '发送中...');
      try {
        var payload = {
          scope: isAll ? 'all' : 'user',
          title: title,
          content: content,
          link_url: linkURL
        };
        if (!isAll) payload.user_id = Number(targetUser.id);
        var res = await API.post('/api/users/notifications', payload);
        API.closeModal();
        var cnt = Number((res && res.recipient_count) || 0);
        API.toast(isAll ? ('全站通知已发送至 ' + cnt + ' 位活跃用户') : '站内通知已送达用户', 'success');
      } catch (err) {
        errEl.textContent = err.message || '发送通知失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(sendBtn, false);
      }
    });
  }

  function openResetPasswordModal(targetUser, onDone) {
    if (!targetUser) return;
    var displayName = String(targetUser.nickname || '').trim() || targetUser.username || '用户';
    var isAuthor = Boolean(targetUser.is_author);
    var hintHTML = isAuthor
      ? '<div class="comment-quote-preview" style="margin-bottom:12px;">' +
          '<div style="font-size:12px;color:var(--text-muted);margin-bottom:2px;">安全隔离说明</div>' +
          '<div style="font-size:13px;">博主前台账号密码与后台管理员密码完全独立，不可互相通用。设置后将立即注销该账号全部既有前台会话。</div>' +
        '</div>'
      : '<div class="comment-quote-preview" style="margin-bottom:12px;">' +
          '<div style="font-size:12px;color:var(--text-muted);margin-bottom:2px;">目标用户</div>' +
          '<div style="font-weight:600;">「' + esc(displayName) + '」（@' + esc(targetUser.username || '') + '）</div>' +
        '</div>';

    var ov = API.openModal({
      title: isAuthor ? '设置博主独立前台密码' : '重设用户登录密码',
      body:
        hintHTML +
        '<div class="form-group">' +
          '<label class="form-label" for="u-reset-pwd">新密码 *</label>' +
          '<input id="u-reset-pwd" class="input" type="password" minlength="8" maxlength="128" autocomplete="new-password" placeholder="请输入 8–128 位独立新密码">' +
        '</div>' +
        '<div class="form-group">' +
          '<label class="form-label" for="u-reset-pwd-confirm">确认新密码 *</label>' +
          '<input id="u-reset-pwd-confirm" class="input" type="password" minlength="8" maxlength="128" autocomplete="new-password" placeholder="再次输入以确认">' +
        '</div>' +
        '<div id="u-reset-pwd-err" class="form-error" hidden></div>',
      footer:
        '<button type="button" class="btn" data-modal-close>取消</button>' +
        '<button type="button" class="btn btn-primary" id="btn-u-reset-pwd-save">' + ICONS.svg('key') + '<span>保存密码</span></button>'
    });
    if (!ov) return;

    var pwdEl = ov.querySelector('#u-reset-pwd');
    var confirmEl = ov.querySelector('#u-reset-pwd-confirm');
    var errEl = ov.querySelector('#u-reset-pwd-err');
    var saveBtn = ov.querySelector('#btn-u-reset-pwd-save');
    if (pwdEl) pwdEl.focus();

    saveBtn.addEventListener('click', async function () {
      errEl.hidden = true;
      var pwd = pwdEl ? pwdEl.value : '';
      var confirmPwd = confirmEl ? confirmEl.value : '';
      if (pwd.length < 8 || pwd.length > 128) {
        errEl.textContent = '新密码长度须在 8–128 位之间';
        errEl.hidden = false;
        if (pwdEl) pwdEl.focus();
        return;
      }
      if (pwd !== confirmPwd) {
        errEl.textContent = '两次输入的新密码不一致';
        errEl.hidden = false;
        if (confirmEl) confirmEl.focus();
        return;
      }

      API.setButtonLoading(saveBtn, true, '保存中...');
      try {
        await API.post('/api/users/' + Number(targetUser.id) + '/password', { new_password: pwd });
        API.closeModal();
        API.toast('密码已更新并吊销该账号既有前台会话', 'success');
        if (typeof onDone === 'function') onDone();
      } catch (err) {
        errEl.textContent = err.message || '重设密码失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(saveBtn, false);
      }
    });
  }

  async function renderUsersView(ws, appState) {
    var shellInitialized = Boolean(ws.querySelector('#users-list-wrap'));

    if (!shellInitialized) {
      ws.innerHTML =
        '<div class="tabs" id="users-tabs" style="margin-bottom:14px;">' +
          '<button type="button" class="tab-btn' + (userQuery.status === '' ? ' active' : '') + '" data-ust="">全部<span class="tab-badge" id="u-badge-all">0</span></button>' +
          '<button type="button" class="tab-btn' + (userQuery.status === 'active' ? ' active' : '') + '" data-ust="active">正常<span class="tab-badge" id="u-badge-active">0</span></button>' +
          '<button type="button" class="tab-btn' + (userQuery.status === 'disabled' ? ' active' : '') + '" data-ust="disabled">已禁用<span class="tab-badge" id="u-badge-disabled">0</span></button>' +
        '</div>' +
        '<div class="toolbar">' +
          '<div class="toolbar-group">' +
            '<div class="search-box">' +
              ICONS.svg('search') +
              '<input id="users-search" name="users_search" class="input" type="search" value="' + esc(userQuery.q) + '" placeholder="搜索用户名、昵称或邮箱..." aria-label="搜索用户">' +
            '</div>' +
            '<button type="button" class="btn btn-sm" id="btn-u-search">搜索</button>' +
            '<button type="button" class="btn btn-sm btn-ghost" id="btn-u-clear"' + (userQuery.q ? '' : ' hidden') + '>清空</button>' +
          '</div>' +
          '<div class="toolbar-group">' +
            '<button type="button" class="btn btn-sm btn-primary" id="btn-u-notify-all">' + ICONS.svg('bell') + '<span>发送全站通知</span></button>' +
            '<button type="button" class="btn btn-sm" id="btn-u-refresh">' + ICONS.svg('refresh-cw') + '<span>刷新</span></button>' +
          '</div>' +
        '</div>' +
        '<div id="users-list-wrap" class="async-panel"></div>';

      API.animateEnter(ws);

      ws.querySelectorAll('[data-ust]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          userQuery.status = btn.getAttribute('data-ust') || '';
          userQuery.page = 1;
          syncControls();
          loadList(false);
        });
      });

      var searchInput = document.getElementById('users-search');
      function doSearch() {
        userQuery.q = searchInput ? searchInput.value.trim() : '';
        userQuery.page = 1;
        syncControls();
        loadList(false);
      }
      document.getElementById('btn-u-search').addEventListener('click', doSearch);
      if (searchInput) {
        searchInput.addEventListener('keydown', function (e) {
          if (e.key === 'Enter') {
            e.preventDefault();
            doSearch();
          }
        });
      }
      document.getElementById('btn-u-clear').addEventListener('click', function () {
        userQuery.q = '';
        userQuery.page = 1;
        if (searchInput) searchInput.value = '';
        syncControls();
        loadList(false);
      });
      document.getElementById('btn-u-refresh').addEventListener('click', function () {
        loadList(false);
      });
      var notifyAllBtn = document.getElementById('btn-u-notify-all');
      if (notifyAllBtn) {
        notifyAllBtn.addEventListener('click', function () {
          openSendNotificationModal(null);
        });
      }
    }

    function syncControls() {
      ws.querySelectorAll('[data-ust]').forEach(function (btn) {
        var st = btn.getAttribute('data-ust') || '';
        btn.classList.toggle('active', st === userQuery.status);
      });
      var clearBtn = document.getElementById('btn-u-clear');
      if (clearBtn) clearBtn.hidden = !userQuery.q;
    }

    function updateBadges(stats) {
      var s = stats || {};
      var allEl = document.getElementById('u-badge-all');
      var actEl = document.getElementById('u-badge-active');
      var disEl = document.getElementById('u-badge-disabled');
      if (allEl) allEl.textContent = String(Number(s.total || 0));
      if (actEl) actEl.textContent = String(Number(s.active || 0));
      if (disEl) {
        var dis = Number(s.disabled || 0);
        disEl.textContent = String(dis);
        disEl.className = dis > 0 ? 'tab-badge tab-badge-warn' : 'tab-badge';
      }
    }

    async function loadList(shouldScrollTop) {
      var listWrap = ws.querySelector('#users-list-wrap');
      if (!listWrap) return;
      var seq = ++activeRenderSeq;
      API.setContainerLoading(listWrap, true, '加载用户列表...');

      try {
        var qs = new URLSearchParams();
        if (userQuery.status) qs.set('status', userQuery.status);
        if (userQuery.q) qs.set('q', userQuery.q);
        qs.set('page', String(userQuery.page));
        qs.set('page_size', String(userQuery.pageSize));

        var data = await API.get('/api/users?' + qs.toString());
        if (seq !== activeRenderSeq || !document.body.contains(listWrap)) return;
        API.setContainerLoading(listWrap, false);

        var items = Array.isArray(data.items) ? data.items : [];
        var stats = data.stats || { total: 0, active: 0, disabled: 0 };
        var total = Number(data.total || 0);
        var page = Number(data.page || 1);
        var totalPages = Number(data.total_pages || 1);
        userQuery.page = Math.max(1, page);

        updateBadges(stats);
        syncControls();

        var listHTML = '';
        if (items.length === 0) {
          var hasFilter = Boolean(userQuery.q || userQuery.status);
          listHTML =
            '<div class="card"><div class="empty-state">' +
              ICONS.svg('users', 'icon-xl') +
              '<div class="empty-state-title">' + (hasFilter ? '没有符合筛选条件的用户' : '暂无注册用户') + '</div>' +
              '<div>' + (hasFilter ? '可尝试切换状态标签或清空搜索关键词后重新检索。' : '在站点设置开放新用户邮箱注册并配置 SMTP 渠道后，注册用户将统一在此管理。') + '</div>' +
              (hasFilter ? '<button type="button" class="btn btn-sm" id="btn-u-reset-filter">重置筛选条件</button>' : '') +
            '</div></div>';
        } else {
          listHTML = '<div class="user-list">' + items.map(function (u) {
            var displayName = String(u.nickname || '').trim() || String(u.username || '').trim() || '未知用户';
            var username = String(u.username || '').trim();
            var webURL = safeWebsiteURL(u.website);
            var webHTML = webURL
              ? '<a href="' + esc(webURL) + '" target="_blank" rel="noopener noreferrer" class="user-site-link" title="访问个人主页">' + ICONS.svg('globe') + '</a>'
              : '';
            var bioText = String(u.bio || '').trim();
            var lastLoginText = u.last_login_at ? API.formatDate(u.last_login_at) : '从未登录';

            var toggleBtn = u.status === 'disabled'
              ? '<button type="button" class="btn btn-sm btn-primary" data-u-enable="' + u.id + '" data-name="' + esc(displayName) + '" data-username="' + esc(username) + '">' + ICONS.svg('user-check') + '<span>启用</span></button>'
              : '<button type="button" class="btn btn-sm" data-u-disable="' + u.id + '" data-name="' + esc(displayName) + '" data-username="' + esc(username) + '">' + ICONS.svg('user-x') + '<span>禁用</span></button>';

            return '<article class="user-card">' +
              '<div class="user-card-head">' +
                '<div class="user-identity">' +
                  renderAvatarHTML(u, displayName) +
                  '<div class="user-info">' +
                    '<div class="user-name-line">' +
                      '<span class="user-nickname">' + esc(displayName) + '</span>' +
                      '<span class="user-handle">@' + esc(username) + '</span>' +
                      authorBadgeHTML(u) +
                      statusBadgeHTML(u.status) +
                      webHTML +
                    '</div>' +
                    '<div class="user-meta-line">' +
                      '<span class="user-meta-item">' + ICONS.svg('mail') + '<span>' + esc(u.email || '-') + '</span></span>' +
                      '<span class="user-meta-item">注册：' + API.formatDate(u.created_at) + '</span>' +
                      '<span class="user-meta-item">最近登录：' + lastLoginText + '</span>' +
                    '</div>' +
                    (bioText ? '<div class="user-bio" title="' + esc(bioText) + '">' + esc(bioText) + '</div>' : '') +
                  '</div>' +
                '</div>' +
                '<span class="user-id-tag">#' + u.id + '</span>' +
              '</div>' +
              '<div class="user-card-foot">' +
                '<div class="user-stats-row">' +
                  '<span class="user-stat-item">' + ICONS.svg('message-square') + '<span>评论 ' + Number(u.comment_count || 0) + '</span></span>' +
                  '<span class="user-stat-item">' + ICONS.svg('heart') + '<span>点赞 ' + Number(u.like_count || 0) + '</span></span>' +
                '</div>' +
                '<div class="user-actions">' +
                  '<button type="button" class="btn btn-sm" data-u-pwd="' + u.id + '">' + ICONS.svg('key') + '<span>重设密码</span></button>' +
                  '<button type="button" class="btn btn-sm" data-u-notify="' + u.id + '">' + ICONS.svg('bell') + '<span>发通知</span></button>' +
                  toggleBtn +
                  '<button type="button" class="btn btn-sm btn-danger" data-u-del="' + u.id + '" data-name="' + esc(displayName) + '" data-username="' + esc(username) + '">' + ICONS.svg('trash-2') + '<span>删除</span></button>' +
                '</div>' +
              '</div>' +
            '</article>';
          }).join('') + '</div>';
        }

        var pagerHTML = totalPages > 1
          ? '<div class="pagination" style="margin-top:16px;">' +
              '<span>共 ' + total + ' 位用户，第 ' + page + ' / ' + totalPages + ' 页</span>' +
              '<div class="toolbar-group">' +
                '<button type="button" class="btn btn-sm" id="btn-u-prev"' + (page <= 1 ? ' disabled' : '') + '>上一页</button>' +
                '<button type="button" class="btn btn-sm" id="btn-u-next"' + (page >= totalPages ? ' disabled' : '') + '>下一页</button>' +
              '</div>' +
            '</div>'
          : '';

        listWrap.innerHTML = listHTML + pagerHTML;
        API.animateEnter(listWrap);
        if (shouldScrollTop) {
          API.scrollWorkspaceTop();
        }
        bindAvatarFallbacks(listWrap);

        var resetFilterBtn = document.getElementById('btn-u-reset-filter');
        if (resetFilterBtn) {
          resetFilterBtn.addEventListener('click', function () {
            userQuery.status = '';
            userQuery.q = '';
            userQuery.page = 1;
            var inp = document.getElementById('users-search');
            if (inp) inp.value = '';
            syncControls();
            loadList(false);
          });
        }
        listWrap.querySelectorAll('[data-u-notify]').forEach(function (btn) {
          btn.addEventListener('click', function () {
            var id = Number(btn.getAttribute('data-u-notify'));
            var found = items.find(function (x) { return Number(x.id) === id; });
            if (found) openSendNotificationModal(found);
          });
        });
        listWrap.querySelectorAll('[data-u-pwd]').forEach(function (btn) {
          btn.addEventListener('click', function () {
            var id = Number(btn.getAttribute('data-u-pwd'));
            var found = items.find(function (x) { return Number(x.id) === id; });
            if (found) openResetPasswordModal(found);
          });
        });

        // 分页
        var prevBtn = document.getElementById('btn-u-prev');
        if (prevBtn) {
          prevBtn.addEventListener('click', function () {
            if (userQuery.page > 1) {
              userQuery.page -= 1;
              loadList(true);
            }
          });
        }
        var nextBtn = document.getElementById('btn-u-next');
        if (nextBtn) {
          nextBtn.addEventListener('click', function () {
            if (userQuery.page < totalPages) {
              userQuery.page += 1;
              loadList(true);
            }
          });
        }

        // 禁用用户（二次确认：踢出在线会话并阻止登录、评论与点赞）
        listWrap.querySelectorAll('[data-u-disable]').forEach(function (btn) {
          btn.addEventListener('click', async function () {
            if (btn.disabled) return;
            var id = Number(btn.getAttribute('data-u-disable'));
            var name = btn.getAttribute('data-name') || '该用户';
            var username = btn.getAttribute('data-username') || '';
            var label = username ? ('「' + name + '」（@' + username + '）') : ('「' + name + '」');

            var ok = await API.confirmDialog({
              title: '禁用用户账号',
              message: '确认禁用用户' + label + '吗？禁用后将立即踢出其所有在线会话，并阻止其继续登录、发表评论与点赞操作。',
              confirmText: '确认禁用',
              danger: true
            });
            if (!ok) return;

            API.setButtonLoading(btn, true, '禁用中...');
            setCardActionsLocked(btn, true);
            try {
              await API.put('/api/users/' + id + '/status', { status: 'disabled' });
              API.toast('已禁用用户并踢出其在线会话', 'success');
              if (items.length === 1 && userQuery.status === 'active' && userQuery.page > 1) {
                userQuery.page -= 1;
              }
              loadList(false);
            } catch (err) {
              API.toast(err.message || '禁用用户失败', 'error');
              API.setButtonLoading(btn, false);
              setCardActionsLocked(btn, false);
            }
          });
        });

        // 重新启用用户
        listWrap.querySelectorAll('[data-u-enable]').forEach(function (btn) {
          btn.addEventListener('click', async function () {
            if (btn.disabled) return;
            var id = Number(btn.getAttribute('data-u-enable'));
            API.setButtonLoading(btn, true, '启用中...');
            setCardActionsLocked(btn, true);
            try {
              await API.put('/api/users/' + id + '/status', { status: 'active' });
              API.toast('已恢复启用该用户账号', 'success');
              if (items.length === 1 && userQuery.status === 'disabled' && userQuery.page > 1) {
                userQuery.page -= 1;
              }
              loadList(false);
            } catch (err) {
              API.toast(err.message || '启用用户失败', 'error');
              API.setButtonLoading(btn, false);
              setCardActionsLocked(btn, false);
            }
          });
        });

        // 删除用户（危险确认：不可恢复并扣减其点赞文章的点赞数）
        listWrap.querySelectorAll('[data-u-del]').forEach(function (btn) {
          btn.addEventListener('click', async function () {
            if (btn.disabled) return;
            var id = Number(btn.getAttribute('data-u-del'));
            var name = btn.getAttribute('data-name') || '该用户';
            var username = btn.getAttribute('data-username') || '';
            var label = username ? ('「' + name + '」（@' + username + '）') : ('「' + name + '」');

            var ok = await API.confirmDialog({
              title: '永久删除用户',
              message: '确认永久删除用户' + label + '吗？删除后账号与登录会话不可恢复，并会扣减其曾点赞文章的点赞数；历史评论内容将保留但解除与该账号的关联。',
              confirmText: '确认删除',
              danger: true
            });
            if (!ok) return;

            API.setButtonLoading(btn, true, '删除中...');
            setCardActionsLocked(btn, true);
            try {
              await API.del('/api/users/' + id);
              API.toast('用户已永久删除', 'success');
              if (items.length === 1 && userQuery.page > 1) {
                userQuery.page -= 1;
              }
              loadList(false);
            } catch (err) {
              API.toast(err.message || '删除用户失败', 'error');
              API.setButtonLoading(btn, false);
              setCardActionsLocked(btn, false);
            }
          });
        });
      } catch (err) {
        if (seq !== activeRenderSeq || !document.body.contains(listWrap)) return;
        API.setContainerLoading(listWrap, false);
        listWrap.innerHTML =
          '<div class="card"><div class="empty-state">' +
            ICONS.svg('alert-triangle', 'icon-xl') +
            '<div class="empty-state-title">加载用户失败</div>' +
            '<div>' + esc(err.message || '请稍后重试') + '</div>' +
            '<button type="button" class="btn btn-sm" id="btn-u-retry">' + ICONS.svg('refresh-cw') + '<span>重试</span></button>' +
          '</div></div>';
        var retryBtn = document.getElementById('btn-u-retry');
        if (retryBtn) {
          retryBtn.addEventListener('click', function () {
            loadList(false);
          });
        }
      }
    }

    await loadList(false);
  }

  window.ZBlogUsers = {
    renderUsersView: renderUsersView
  };
})();
