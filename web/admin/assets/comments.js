/* zBlog 内置评论管理模块（状态筛选、搜索、审核流转、博主回复与级联删除） */
(function () {
  'use strict';

  var API = window.ZBlogAPI;
  var ICONS = window.ZBlogIcons;
  var esc = API.escapeHTML;

  var commentQuery = {
    status: '',
    q: '',
    page: 1,
    pageSize: 20
  };

  function statusBadgeHTML(st) {
    if (st === 'approved') return '<span class="badge badge-success">已通过</span>';
    if (st === 'pending') return '<span class="badge badge-warning">待审核</span>';
    if (st === 'spam') return '<span class="badge badge-danger">已屏蔽</span>';
    return '<span class="badge">' + esc(st || '-') + '</span>';
  }

  function buildTargetURL(siteURL, c) {
    var base = String(siteURL || '').replace(/\/+$/, '');
    var slug = String(c.target_slug || '').trim();
    if (!slug) return '';
    if (c.target_type === 'page') return base + '/' + slug + '/';
    return base + '/posts/' + slug + '.html';
  }

  function safeWebsiteURL(raw) {
    var s = String(raw || '').trim();
    if (!s || /[\u0000-\u001f\u007f]/.test(s)) return '';
    if (/^https?:\/\/\S+/i.test(s)) return s;
    return '';
  }

  function safeAvatarURL(raw) {
    var s = String(raw || '').trim();
    if (!s || /[\u0000-\u001f\u007f]/.test(s)) return '';
    if (/^\/([^\/]|$)/.test(s)) return s;
    if (/^https?:\/\/\S+/i.test(s)) return s;
    return '';
  }

  function openReplyModal(comment, onDone) {
    var quoteText = String(comment.content_raw || '').trim();
    if (quoteText.length > 220) quoteText = quoteText.slice(0, 220) + '...';

    var pendingHint = comment.status === 'pending'
      ? '<div class="inline-notice inline-notice-info" style="margin-top:8px;">' + ICONS.svg('info') + '<span>该评论当前为待审核状态，发布回复时将自动审核通过原评论以便前台可见。</span></div>'
      : '';

    var ov = API.openModal({
      title: '博主回复 @' + (comment.author_name || '访客'),
      body:
        '<div class="comment-quote-preview">' +
          '<div style="font-size:12px;color:var(--text-muted);margin-bottom:4px;">原评论 · ' + esc(comment.author_name || '访客') + '</div>' +
          '<div>' + esc(quoteText) + '</div>' +
        '</div>' +
        '<div class="form-group">' +
          '<label class="form-label" for="reply-content">回复内容</label>' +
          '<textarea id="reply-content" name="reply_content" class="textarea" rows="4" maxlength="2000" placeholder="输入博主回复内容，提交后直接展示在前台评论区..."></textarea>' +
          '<div class="form-hint">以当前站点博主身份发布，默认自动审核通过并附带「博主」徽章。</div>' +
        '</div>' +
        pendingHint +
        '<div id="reply-err" class="form-error" hidden></div>',
      footer:
        '<button type="button" class="btn" data-modal-close>取消</button>' +
        '<button type="button" class="btn btn-primary" id="btn-reply-submit">' + ICONS.svg('send') + '<span>发布回复</span></button>'
    });
    if (!ov) return;

    var contentEl = ov.querySelector('#reply-content');
    var errEl = ov.querySelector('#reply-err');
    var submitBtn = ov.querySelector('#btn-reply-submit');
    if (contentEl) contentEl.focus();

    async function doSubmit() {
      errEl.hidden = true;
      var text = contentEl ? contentEl.value.trim() : '';
      if (!text) {
        errEl.textContent = '请输入回复内容';
        errEl.hidden = false;
        if (contentEl) contentEl.focus();
        return;
      }
      API.setButtonLoading(submitBtn, true, '提交中...');
      try {
        await API.post('/api/comments/' + comment.id + '/reply', { content: text });
        API.closeModal();
        API.toast('博主回复已发布', 'success');
        if (typeof onDone === 'function') onDone();
      } catch (err) {
        errEl.textContent = err.message || '发布回复失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(submitBtn, false);
      }
    }

    submitBtn.addEventListener('click', doSubmit);
    if (contentEl) {
      contentEl.addEventListener('keydown', function (e) {
        if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
          e.preventDefault();
          doSubmit();
        }
      });
    }
  }

  var activeCommentsSeq = 0;

  async function renderCommentsView(ws, appState) {
    var shellInitialized = Boolean(ws.querySelector('#comments-list-wrap'));
    var scrollOnDone = false;

    if (!shellInitialized) {
      ws.innerHTML =
        '<div class="tabs" id="comments-tabs" style="margin-bottom:14px;">' +
          '<button type="button" class="tab-btn' + (commentQuery.status === '' ? ' active' : '') + '" data-cst="">全部<span class="tab-badge" id="c-badge-all">0</span></button>' +
          '<button type="button" class="tab-btn' + (commentQuery.status === 'pending' ? ' active' : '') + '" data-cst="pending">待审核<span class="tab-badge" id="c-badge-pending">0</span></button>' +
          '<button type="button" class="tab-btn' + (commentQuery.status === 'approved' ? ' active' : '') + '" data-cst="approved">已通过<span class="tab-badge" id="c-badge-approved">0</span></button>' +
          '<button type="button" class="tab-btn' + (commentQuery.status === 'spam' ? ' active' : '') + '" data-cst="spam">已屏蔽<span class="tab-badge" id="c-badge-spam">0</span></button>' +
        '</div>' +
        '<div class="toolbar">' +
          '<div class="toolbar-group">' +
            '<div class="search-box">' +
              ICONS.svg('search') +
              '<input id="comments-search" name="comments_search" class="input" type="search" value="' + esc(commentQuery.q) + '" placeholder="搜索评论内容、昵称或邮箱..." aria-label="搜索评论">' +
            '</div>' +
            '<button type="button" class="btn btn-sm" id="btn-c-search">搜索</button>' +
            '<button type="button" class="btn btn-sm btn-ghost" id="btn-c-clear"' + (commentQuery.q ? '' : ' hidden') + '>清空</button>' +
          '</div>' +
          '<div class="toolbar-group">' +
            '<button type="button" class="btn btn-sm" id="btn-c-refresh">' + ICONS.svg('refresh-cw') + '<span>刷新</span></button>' +
          '</div>' +
        '</div>' +
        '<div id="comments-list-wrap" class="async-panel"></div>';

      API.animateEnter(ws);

      ws.querySelectorAll('[data-cst]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          commentQuery.status = btn.getAttribute('data-cst') || '';
          commentQuery.page = 1;
          syncControls();
          loadList(false);
        });
      });

      var searchInput = document.getElementById('comments-search');
      function doSearch() {
        commentQuery.q = searchInput ? searchInput.value.trim() : '';
        commentQuery.page = 1;
        syncControls();
        loadList(false);
      }
      document.getElementById('btn-c-search').addEventListener('click', doSearch);
      if (searchInput) {
        searchInput.addEventListener('keydown', function (e) {
          if (e.key === 'Enter') {
            e.preventDefault();
            doSearch();
          }
        });
      }
      document.getElementById('btn-c-clear').addEventListener('click', function () {
        commentQuery.q = '';
        commentQuery.page = 1;
        if (searchInput) searchInput.value = '';
        syncControls();
        loadList(false);
      });
      document.getElementById('btn-c-refresh').addEventListener('click', function () {
        loadList(false);
      });
    }

    function syncControls() {
      ws.querySelectorAll('[data-cst]').forEach(function (btn) {
        var st = btn.getAttribute('data-cst') || '';
        btn.classList.toggle('active', st === commentQuery.status);
      });
      var clearBtn = document.getElementById('btn-c-clear');
      if (clearBtn) clearBtn.hidden = !commentQuery.q;
    }

    function updateBadges(stats) {
      var s = stats || {};
      var allEl = document.getElementById('c-badge-all');
      var pendEl = document.getElementById('c-badge-pending');
      var appEl = document.getElementById('c-badge-approved');
      var spamEl = document.getElementById('c-badge-spam');
      if (allEl) allEl.textContent = String(s.total || 0);
      if (pendEl) {
        var pend = Number(s.pending || 0);
        pendEl.textContent = String(pend);
        pendEl.className = pend > 0 ? 'tab-badge tab-badge-warn' : 'tab-badge';
      }
      if (appEl) appEl.textContent = String(s.approved || 0);
      if (spamEl) spamEl.textContent = String(s.spam || 0);
    }

    async function loadList(shouldScrollTop) {
      var listWrap = ws.querySelector('#comments-list-wrap');
      if (!listWrap) return;
      scrollOnDone = Boolean(shouldScrollTop);
      var seq = ++activeCommentsSeq;
      API.setContainerLoading(listWrap, true, '加载评论列表...');

      try {
        var qs = new URLSearchParams();
        if (commentQuery.status) qs.set('status', commentQuery.status);
        if (commentQuery.q) qs.set('q', commentQuery.q);
        qs.set('page', String(commentQuery.page));
        qs.set('page_size', String(commentQuery.pageSize));

        var data = await API.get('/api/comments?' + qs.toString());
        if (seq !== activeCommentsSeq || !document.body.contains(listWrap)) return;
        API.setContainerLoading(listWrap, false);

        var items = data.items || [];
        var stats = data.stats || { total: 0, approved: 0, pending: 0, spam: 0 };
        var total = Number(data.total || 0);
        var page = Number(data.page || 1);
        var totalPages = Number(data.total_pages || 1);
        commentQuery.page = Math.max(1, page);

        updateBadges(stats);
        syncControls();

        var listHTML = '';
        if (items.length === 0) {
          listHTML =
            '<div class="card"><div class="empty-state">' +
              ICONS.svg('message-square', 'icon-xl') +
              '<div class="empty-state-title">' + (commentQuery.q || commentQuery.status ? '没有符合筛选条件的评论' : '暂无评论记录') + '</div>' +
              '<div>当访客在前台文章或独立页发表评论后，将自动汇总展示于此以便审核与回复。</div>' +
            '</div></div>';
        } else {
          listHTML = '<div class="comment-list">' + items.map(function (c) {
            var targetURL = buildTargetURL(appState && appState.siteURL, c);
            var targetTypeLabel = c.target_type === 'page' ? '页面' : '文章';
            var targetTitle = c.target_title || (targetTypeLabel + ' #' + c.target_id);
            var targetHTML = targetURL
              ? '<a href="' + esc(targetURL) + '" target="_blank" rel="noopener noreferrer" class="comment-target-link">' + ICONS.svg('external-link') + '<span>' + esc(targetTitle) + '</span></a>'
              : '<span>' + esc(targetTitle) + '</span>';

            var safeAuthorURL = safeWebsiteURL(c.author_url);
            var authorURLHTML = safeAuthorURL
              ? '<a href="' + esc(safeAuthorURL) + '" target="_blank" rel="noopener noreferrer" title="访问评论者网站" style="display:inline-flex;align-items:center;color:var(--text-muted);">' + ICONS.svg('globe') + '</a>'
              : '';

            var avatarURL = safeAvatarURL(c.author_avatar);
            var authorAvatarHTML = avatarURL
              ? '<img class="comment-author-avatar" src="' + esc(avatarURL) + '" alt="" loading="lazy" data-comment-avatar>'
              : '';

            var registeredBadgeHTML = (c.user_id && !c.is_admin)
              ? '<span class="badge">注册用户</span>'
              : '';

            var replyToHTML = c.reply_to_author
              ? '<div class="comment-reply-tag">' + ICONS.svg('corner-down-right') + '<span>回复 @' + esc(c.reply_to_author) + '</span></div>'
              : '';

            var statusBtns = '';
            if (c.status !== 'approved') {
              statusBtns += '<button type="button" class="btn btn-sm" data-c-status="' + c.id + ':approved">' + ICONS.svg('check') + '<span>通过</span></button>';
            }
            if (c.status !== 'pending') {
              statusBtns += '<button type="button" class="btn btn-sm" data-c-status="' + c.id + ':pending">' + ICONS.svg('clock') + '<span>设待审</span></button>';
            }
            if (c.status !== 'spam') {
              statusBtns += '<button type="button" class="btn btn-sm" data-c-status="' + c.id + ':spam">' + ICONS.svg('slash') + '<span>屏蔽</span></button>';
            }

            return '<article class="comment-card">' +
              '<div class="comment-card-head">' +
                '<div>' +
                  '<div class="comment-author-line">' +
                    authorAvatarHTML +
                    '<span class="comment-author-name">' + esc(c.author_name || '匿名访客') + '</span>' +
                    (c.is_admin ? '<span class="badge badge-brand">博主</span>' : '') +
                    registeredBadgeHTML +
                    authorURLHTML +
                    statusBadgeHTML(c.status) +
                  '</div>' +
                  '<div class="comment-meta-line">' +
                    (c.author_email ? '<span>邮箱：' + esc(c.author_email) + '</span>' : '<span>未留邮箱</span>') +
                    '<span>来源' + targetTypeLabel + '：' + targetHTML + '</span>' +
                    '<span>' + API.formatDate(c.created_at) + '</span>' +
                  '</div>' +
                '</div>' +
                '<span style="font-size:12px;color:var(--text-muted);white-space:nowrap;">#' + c.id + '</span>' +
              '</div>' +
              replyToHTML +
              '<div class="comment-content-box">' + esc(c.content_raw || '') + '</div>' +
              '<div class="comment-card-foot">' +
                '<div class="comment-actions">' +
                  statusBtns +
                  (c.status !== 'spam'
                    ? '<button type="button" class="btn btn-sm btn-primary" data-c-reply="' + c.id + '">' + ICONS.svg('reply') + '<span>博主回复</span></button>'
                    : '') +
                '</div>' +
                '<button type="button" class="btn btn-sm btn-danger" data-c-del="' + c.id + '" data-author="' + esc(c.author_name || '访客') + '">' + ICONS.svg('trash-2') + '<span>删除</span></button>' +
              '</div>' +
            '</article>';
          }).join('') + '</div>';
        }

        var pagerHTML = totalPages > 1
          ? '<div class="pagination" style="margin-top:16px;">' +
              '<span>共 ' + total + ' 条评论，第 ' + page + ' / ' + totalPages + ' 页</span>' +
              '<div class="toolbar-group">' +
                '<button type="button" class="btn btn-sm" id="btn-c-prev"' + (page <= 1 ? ' disabled' : '') + '>上一页</button>' +
                '<button type="button" class="btn btn-sm" id="btn-c-next"' + (page >= totalPages ? ' disabled' : '') + '>下一页</button>' +
              '</div>' +
            '</div>'
          : '';

        listWrap.innerHTML = listHTML + pagerHTML;
        API.animateEnter(listWrap);
        if (scrollOnDone) {
          API.scrollWorkspaceTop();
        }

        // 头像加载失败时静默隐藏图片，避免使用内联事件处理器
        listWrap.querySelectorAll('img[data-comment-avatar]').forEach(function (img) {
          img.addEventListener('error', function () {
            img.hidden = true;
          });
          if (img.complete && img.naturalWidth === 0) {
            img.hidden = true;
          }
        });

        // 分页
        var prevBtn = document.getElementById('btn-c-prev');
        if (prevBtn) {
          prevBtn.addEventListener('click', function () {
            if (commentQuery.page > 1) {
              commentQuery.page -= 1;
              loadList(true);
            }
          });
        }
        var nextBtn = document.getElementById('btn-c-next');
        if (nextBtn) {
          nextBtn.addEventListener('click', function () {
            if (commentQuery.page < totalPages) {
              commentQuery.page += 1;
              loadList(true);
            }
          });
        }

        // 状态流转
        listWrap.querySelectorAll('[data-c-status]').forEach(function (btn) {
          btn.addEventListener('click', async function () {
            var parts = btn.getAttribute('data-c-status').split(':');
            var id = Number(parts[0]);
            var nextStatus = parts[1];
            var labelMap = { approved: '已通过审核', pending: '已设为待审核', spam: '已标记为屏蔽' };
            API.setButtonLoading(btn, true, '处理中...');
            try {
              await API.put('/api/comments/' + id + '/status', { status: nextStatus });
              API.toast(labelMap[nextStatus] || '评论状态已更新', 'success');
              loadList(false);
            } catch (err) {
              API.toast(err.message || '更新状态失败', 'error');
              API.setButtonLoading(btn, false);
            }
          });
        });

        // 博主回复
        listWrap.querySelectorAll('[data-c-reply]').forEach(function (btn) {
          btn.addEventListener('click', function () {
            var id = Number(btn.getAttribute('data-c-reply'));
            var found = items.find(function (x) { return x.id === id; });
            if (found) {
              openReplyModal(found, function () {
                loadList(false);
              });
            }
          });
        });

        // 删除确认
        listWrap.querySelectorAll('[data-c-del]').forEach(function (btn) {
          btn.addEventListener('click', async function () {
            var id = Number(btn.getAttribute('data-c-del'));
            var author = btn.getAttribute('data-author') || '访客';
            var ok = await API.confirmDialog({
              title: '删除评论',
              message: '确认删除「' + author + '」的这条评论吗？若为根评论，其楼层下的所有子回复也会一并清理且不可恢复。',
              confirmText: '确认删除',
              danger: true
            });
            if (!ok) return;
            API.setButtonLoading(btn, true, '删除中...');
            try {
              var delRes = await API.del('/api/comments/' + id);
              var cnt = Number(delRes.deleted_count || 1);
              API.toast('已删除 ' + cnt + ' 条评论记录', 'success');
              if (items.length === 1 && commentQuery.page > 1) {
                commentQuery.page -= 1;
              }
              loadList(false);
            } catch (err) {
              API.toast(err.message || '删除评论失败', 'error');
              API.setButtonLoading(btn, false);
            }
          });
        });
      } catch (err) {
        if (seq !== activeCommentsSeq || !document.body.contains(listWrap)) return;
        API.setContainerLoading(listWrap, false);
        listWrap.innerHTML =
          '<div class="card"><div class="empty-state">' +
            ICONS.svg('alert-triangle', 'icon-xl') +
            '<div class="empty-state-title">加载评论失败</div>' +
            '<div>' + esc(err.message || '请稍后重试') + '</div>' +
            '<button type="button" class="btn btn-sm" id="btn-c-retry">' + ICONS.svg('refresh-cw') + '<span>重试</span></button>' +
          '</div></div>';
        var retryBtn = document.getElementById('btn-c-retry');
        if (retryBtn) {
          retryBtn.addEventListener('click', function () {
            loadList(false);
          });
        }
      }
    }

    await loadList(false);
  }

  window.ZBlogComments = {
    renderCommentsView: renderCommentsView
  };
})();
