/* zBlog 多渠道通知管理模块（支持 Telegram Bot / 企业微信 / SMTP 邮箱与真实测试投递） */
(function () {
  'use strict';

  var API = window.ZBlogAPI;
  var ICONS = window.ZBlogIcons;
  var esc = API.escapeHTML;
  var notifyLoadSeq = 0;

  var CHANNEL_TYPE_LABELS = {
    telegram: 'Telegram Bot',
    wecom: '企业微信',
    smtp: 'SMTP 邮箱'
  };

  var NOTIFY_EVENTS = [
    { key: 'comment.created', label: '新评论' },
    { key: 'comment.replied', label: '评论回复' },
    { key: 'post.published', label: '文章发布' }
  ];

  function eventLabel(ev) {
    for (var i = 0; i < NOTIFY_EVENTS.length; i++) {
      if (NOTIFY_EVENTS[i].key === ev) return NOTIFY_EVENTS[i].label;
    }
    return ev;
  }

  function parseFromParts(summary) {
    var s = summary || {};
    if (s.from_email) {
      return { email: String(s.from_email), name: String(s.from_name || '') };
    }
    var raw = String(s.from || '').trim();
    if (!raw) return { email: '', name: '' };
    var m = raw.match(/^(.*)<([^>]+)>$/);
    if (m) {
      return { name: m[1].trim().replace(/^["']|["']$/g, ''), email: m[2].trim() };
    }
    return { email: raw, name: '' };
  }

  function renderChannelMetaRows(ch) {
    var s = ch.config_summary || {};
    var rows = [];
    if (ch.type === 'telegram') {
      if (s.chat_id) rows.push(['Chat ID', s.chat_id]);
      if (s.api_base_url) rows.push(['API 地址', s.api_base_url]);
      rows.push(['Bot Token', ch.secret_configured ? (ch.secret_masked || '已加密保存') : '未配置']);
    } else if (ch.type === 'wecom') {
      if (s.webhook_host) rows.push(['Webhook 主机', s.webhook_host]);
      rows.push(['Webhook 密钥', ch.secret_configured ? (ch.secret_masked || '已加密保存') : '未配置']);
    } else if (ch.type === 'smtp') {
      if (s.host) rows.push(['SMTP 服务器', String(s.host) + ':' + String(s.port || 465)]);
      if (s.username) rows.push(['用户名', s.username]);
      var fromDisp = s.from || s.from_email || '';
      if (fromDisp) rows.push(['发件人', fromDisp]);
      var toDisp = s.to || s.to_email || '';
      if (toDisp) rows.push(['收件人', toDisp]);
      rows.push(['密码凭据', ch.secret_configured ? (ch.secret_masked || '已加密保存') : '未配置']);
    }
    if (rows.length === 0) {
      rows.push(['配置状态', ch.secret_configured ? '已配置' : '待完善']);
    }
    return rows.map(function (r) {
      return '<div class="notify-meta-row"><span>' + esc(r[0]) + '</span><span class="notify-meta-val">' + esc(String(r[1])) + '</span></div>';
    }).join('');
  }

  function buildTogglePayload(ch, nextEnabled) {
    var s = ch.config_summary || {};
    var payload = {
      name: ch.name,
      type: ch.type,
      enabled: Boolean(nextEnabled),
      events: Array.isArray(ch.events) ? ch.events : []
    };
    if (ch.type === 'telegram') {
      payload.telegram = {
        bot_token: '',
        chat_id: String(s.chat_id || ''),
        api_base_url: String(s.api_base_url || '')
      };
    } else if (ch.type === 'wecom') {
      payload.wecom = { webhook_url: '' };
    } else if (ch.type === 'smtp') {
      var tlsMode = String(s.tls_mode || (s.use_tls === false ? 'none' : 'auto')).toLowerCase();
      var fromParts = parseFromParts(s);
      payload.smtp = {
        host: String(s.host || ''),
        port: Number(s.port || 465),
        username: String(s.username || ''),
        password: '',
        from: fromParts.email ? '' : String(s.from || ''),
        from_email: fromParts.email,
        from_name: fromParts.name,
        to: String(s.to || s.to_email || ''),
        to_email: String(s.to || s.to_email || ''),
        use_tls: tlsMode !== 'none',
        tls_mode: tlsMode
      };
    }
    return payload;
  }

  function openChannelModal(channel, onSaved) {
    var isEdit = Boolean(channel && channel.id);
    var ch = channel || {
      id: 0,
      name: '',
      type: 'telegram',
      enabled: true,
      events: ['comment.created', 'comment.replied', 'post.published'],
      config_summary: {},
      secret_configured: false,
      secret_masked: ''
    };
    var summary = ch.config_summary || {};
    var evSet = {};
    (ch.events || []).forEach(function (e) { evSet[e] = true; });
    var fromParts = parseFromParts(summary);

    var initialTLSMode = 'auto';
    if (summary.tls_mode) {
      initialTLSMode = String(summary.tls_mode);
    } else if (summary.use_tls === false) {
      initialTLSMode = 'none';
    } else if (Number(summary.port) === 465) {
      initialTLSMode = 'ssl';
    } else if (Number(summary.port) === 587) {
      initialTLSMode = 'starttls';
    }

    var secretHint = isEdit && ch.secret_configured
      ? ('已保存：' + (ch.secret_masked || '****') + '（留空保持原密钥）')
      : '';

    var eventsHTML = NOTIFY_EVENTS.map(function (ev, i) {
      var cid = 'nf-ev-' + i;
      return '<label class="checkbox-pill" for="' + cid + '">' +
        '<input id="' + cid + '" name="notify_events[]" type="checkbox" value="' + ev.key + '"' + (evSet[ev.key] ? ' checked' : '') + '>' +
        '<span>' + esc(ev.label) + '</span>' +
      '</label>';
    }).join('');

    var ov = API.openModal({
      title: isEdit ? '编辑通知渠道' : '添加通知渠道',
      large: true,
      body:
        '<div class="form-grid-2">' +
          '<div class="form-group">' +
            '<label class="form-label" for="nf-name">渠道名称</label>' +
            '<input id="nf-name" name="name" class="input" value="' + esc(ch.name) + '" placeholder="例如：个人 TG 提醒 / 运维群机器人">' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="nf-type">渠道类型</label>' +
            '<select id="nf-type" name="type" class="select"' + (isEdit ? ' disabled' : '') + '>' +
              '<option value="telegram"' + (ch.type === 'telegram' ? ' selected' : '') + '>Telegram Bot</option>' +
              '<option value="wecom"' + (ch.type === 'wecom' ? ' selected' : '') + '>企业微信群机器人</option>' +
              '<option value="smtp"' + (ch.type === 'smtp' ? ' selected' : '') + '>SMTP 邮箱</option>' +
            '</select>' +
          '</div>' +
        '</div>' +

        '<div id="nf-fields-telegram"' + (ch.type !== 'telegram' ? ' hidden' : '') + '>' +
          '<div class="form-grid-2">' +
            '<div class="form-group">' +
              '<label class="form-label" for="nf-tg-token">Bot Token</label>' +
              '<input id="nf-tg-token" name="bot_token" type="password" class="input" autocomplete="off" placeholder="' + esc(secretHint || '例如 123456:ABC-DEF...') + '">' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="nf-tg-chat">Chat ID</label>' +
              '<input id="nf-tg-chat" name="chat_id" class="input" value="' + esc(summary.chat_id || '') + '" placeholder="个人或群组数字 ID，例如 123456789">' +
            '</div>' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="nf-tg-base">API 地址（可选，默认官方）</label>' +
            '<input id="nf-tg-base" name="api_base_url" class="input" value="' + esc(summary.api_base_url || '') + '" placeholder="https://api.telegram.org">' +
          '</div>' +
        '</div>' +

        '<div id="nf-fields-wecom"' + (ch.type !== 'wecom' ? ' hidden' : '') + '>' +
          '<div class="form-group">' +
            '<label class="form-label" for="nf-wc-url">企业微信群机器人 Webhook 地址</label>' +
            '<input id="nf-wc-url" name="webhook_url" type="password" class="input" autocomplete="off" placeholder="' + esc(secretHint || 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...') + '">' +
            '<div class="form-hint">Webhook 含敏感密钥，保存后以 AES-256-GCM 加密存储且不再回显明文。</div>' +
          '</div>' +
        '</div>' +

        '<div id="nf-fields-smtp"' + (ch.type !== 'smtp' ? ' hidden' : '') + '>' +
          '<div class="form-grid-2">' +
            '<div class="form-group">' +
              '<label class="form-label" for="nf-smtp-host">SMTP 主机</label>' +
              '<input id="nf-smtp-host" name="smtp_host" class="input" value="' + esc(summary.host || '') + '" placeholder="例如 smtp.qq.com / smtp.gmail.com">' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="nf-smtp-port">端口</label>' +
              '<input id="nf-smtp-port" name="smtp_port" type="number" min="1" max="65535" class="input" value="' + esc(String(summary.port || 465)) + '">' +
            '</div>' +
          '</div>' +
          '<div class="form-grid-2">' +
            '<div class="form-group">' +
              '<label class="form-label" for="nf-smtp-tls">加密模式</label>' +
              '<select id="nf-smtp-tls" name="smtp_tls_mode" class="select">' +
                '<option value="auto"' + (initialTLSMode === 'auto' ? ' selected' : '') + '>自动（推荐）</option>' +
                '<option value="ssl"' + (initialTLSMode === 'ssl' ? ' selected' : '') + '>SSL / 隐式 TLS（465）</option>' +
                '<option value="starttls"' + (initialTLSMode === 'starttls' ? ' selected' : '') + '>STARTTLS（587）</option>' +
                '<option value="none"' + (initialTLSMode === 'none' ? ' selected' : '') + '>不加密（仅内网）</option>' +
              '</select>' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="nf-smtp-user">SMTP 用户名</label>' +
              '<input id="nf-smtp-user" name="smtp_username" class="input" value="' + esc(summary.username || '') + '" placeholder="通常为发件邮箱账号">' +
            '</div>' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="nf-smtp-pass">SMTP 密码 / 授权码</label>' +
            '<input id="nf-smtp-pass" name="smtp_password" type="password" class="input" autocomplete="off" placeholder="' + esc(secretHint || '输入邮箱 SMTP 密码或授权码') + '">' +
          '</div>' +
          '<div class="form-grid-2">' +
            '<div class="form-group">' +
              '<label class="form-label" for="nf-smtp-from-email">发件人邮箱</label>' +
              '<input id="nf-smtp-from-email" name="smtp_from_email" type="email" class="input" value="' + esc(fromParts.email) + '" placeholder="noreply@example.com">' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="nf-smtp-from-name">发件人名称（可选）</label>' +
              '<input id="nf-smtp-from-name" name="smtp_from_name" class="input" value="' + esc(fromParts.name) + '" placeholder="例如 zBlog 站点通知">' +
            '</div>' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="nf-smtp-to">收件人邮箱</label>' +
            '<input id="nf-smtp-to" name="smtp_to" type="email" class="input" value="' + esc(summary.to || summary.to_email || '') + '" placeholder="admin@example.com">' +
          '</div>' +
        '</div>' +

        '<div class="form-group" style="margin-top:14px;">' +
          '<div class="form-label">订阅事件</div>' +
          '<div class="checkbox-group">' + eventsHTML + '</div>' +
        '</div>' +
        '<div class="switch-row" style="margin-top:6px;">' +
          '<label class="switch-label" for="nf-enabled">启用该通知渠道</label>' +
          '<label class="switch"><input id="nf-enabled" name="enabled" type="checkbox"' + (ch.enabled ? ' checked' : '') + '><span class="switch-slider"></span></label>' +
        '</div>' +
        '<div id="nf-err" class="form-error" hidden></div>',
      footer:
        '<button type="button" class="btn" data-modal-close>取消</button>' +
        '<button type="button" class="btn btn-primary" id="btn-nf-save">' + ICONS.svg('check') + '<span>保存渠道</span></button>'
    });
    if (!ov) return;

    var typeSel = ov.querySelector('#nf-type');
    var errEl = ov.querySelector('#nf-err');
    var saveBtn = ov.querySelector('#btn-nf-save');

    function syncTypePanels() {
      var t = typeSel.value;
      ov.querySelector('#nf-fields-telegram').hidden = t !== 'telegram';
      ov.querySelector('#nf-fields-wecom').hidden = t !== 'wecom';
      ov.querySelector('#nf-fields-smtp').hidden = t !== 'smtp';
    }
    typeSel.addEventListener('change', syncTypePanels);

    saveBtn.addEventListener('click', async function () {
      errEl.hidden = true;
      var name = ov.querySelector('#nf-name').value.trim();
      var type = typeSel.value;
      var enabled = ov.querySelector('#nf-enabled').checked;
      var events = [];
      ov.querySelectorAll('input[name="notify_events[]"]:checked').forEach(function (cb) {
        events.push(cb.value);
      });

      if (!name) {
        errEl.textContent = '请填写渠道名称';
        errEl.hidden = false;
        return;
      }
      if (events.length === 0) {
        errEl.textContent = '请至少勾选一个订阅事件';
        errEl.hidden = false;
        return;
      }

      var payload = {
        name: name,
        type: type,
        enabled: enabled,
        events: events
      };

      if (type === 'telegram') {
        var tgToken = ov.querySelector('#nf-tg-token').value.trim();
        var tgChat = ov.querySelector('#nf-tg-chat').value.trim();
        var tgBase = ov.querySelector('#nf-tg-base').value.trim();
        if (!isEdit && !tgToken) {
          errEl.textContent = '新建 Telegram 渠道须填写 Bot Token';
          errEl.hidden = false;
          return;
        }
        if (!tgChat) {
          errEl.textContent = '请填写 Telegram Chat ID';
          errEl.hidden = false;
          return;
        }
        payload.telegram = {
          bot_token: tgToken,
          chat_id: tgChat,
          api_base_url: tgBase
        };
      } else if (type === 'wecom') {
        var wcURL = ov.querySelector('#nf-wc-url').value.trim();
        if (!isEdit && !wcURL) {
          errEl.textContent = '新建企业微信渠道须填写 Webhook 地址';
          errEl.hidden = false;
          return;
        }
        payload.wecom = { webhook_url: wcURL };
      } else if (type === 'smtp') {
        var host = ov.querySelector('#nf-smtp-host').value.trim();
        var port = Number(ov.querySelector('#nf-smtp-port').value || 465);
        var tlsMode = ov.querySelector('#nf-smtp-tls').value;
        var user = ov.querySelector('#nf-smtp-user').value.trim();
        var pass = ov.querySelector('#nf-smtp-pass').value;
        var fromEmail = ov.querySelector('#nf-smtp-from-email').value.trim();
        var fromName = ov.querySelector('#nf-smtp-from-name').value.trim();
        var toEmail = ov.querySelector('#nf-smtp-to').value.trim();

        if (!host || !fromEmail || !toEmail) {
          errEl.textContent = 'SMTP 主机、发件人邮箱与收件人邮箱不能为空';
          errEl.hidden = false;
          return;
        }
        if (!isEdit && !pass) {
          errEl.textContent = '新建 SMTP 渠道须填写密码或授权码';
          errEl.hidden = false;
          return;
        }
        payload.smtp = {
          host: host,
          port: port,
          username: user,
          password: pass,
          from: '',
          from_email: fromEmail,
          from_name: fromName,
          to: toEmail,
          to_email: toEmail,
          use_tls: tlsMode !== 'none',
          tls_mode: tlsMode
        };
      }

      API.setButtonLoading(saveBtn, true, '保存中...');
      try {
        if (isEdit) {
          await API.put('/api/notifications/' + ch.id, payload);
          API.toast('通知渠道已更新', 'success');
        } else {
          await API.post('/api/notifications', payload);
          API.toast('通知渠道已添加', 'success');
        }
        API.closeModal();
        if (typeof onSaved === 'function') onSaved();
      } catch (err) {
        errEl.textContent = err.message || '保存通知渠道失败';
        errEl.hidden = false;
      } finally {
        API.setButtonLoading(saveBtn, false);
      }
    });
  }

  async function renderNotificationsView(ws) {
    var routeSeq = ws.dataset.routeSeq || '';
    var seq = ++notifyLoadSeq;
    if (ws.querySelector('.notify-grid, .empty-state')) {
      API.setContainerLoading(ws, true, '加载通知渠道...');
    } else {
      ws.innerHTML = '<div class="boot-loading" style="min-height:240px;"><span class="spinner"></span><span>加载通知渠道...</span></div>';
    }

    try {
      var res = await API.get('/api/notifications');
      if (seq !== notifyLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      var items = res.items || [];

      var bodyHTML = '';
      if (items.length === 0) {
        bodyHTML =
          '<div class="card"><div class="empty-state">' +
            ICONS.svg('bell', 'icon-xl') +
            '<div class="empty-state-title">尚未配置通知渠道</div>' +
            '<div>可同时添加多个 Telegram Bot、企业微信群机器人或 SMTP 邮箱渠道，实时接收新评论、回复与文章发布推送。</div>' +
            '<button type="button" class="btn btn-primary btn-sm" id="btn-empty-new-notify">' + ICONS.svg('plus') + '<span>添加第一个渠道</span></button>' +
          '</div></div>';
      } else {
        bodyHTML = '<div class="notify-grid">' + items.map(function (ch) {
          var evBadges = (ch.events || []).map(function (ev) {
            return '<span class="badge">' + esc(eventLabel(ev)) + '</span>';
          }).join('');

          return '<article class="notify-card">' +
            '<div class="notify-card-head">' +
              '<h2 class="notify-card-title">' +
                '<span>' + esc(ch.name) + '</span>' +
                '<span class="badge badge-brand">' + esc(CHANNEL_TYPE_LABELS[ch.type] || ch.type) + '</span>' +
              '</h2>' +
              '<label class="switch" title="' + (ch.enabled ? '已启用，点击停用' : '已停用，点击启用') + '">' +
                '<input id="nf-toggle-' + ch.id + '" name="notify_enabled_' + ch.id + '" type="checkbox" data-toggle-notify="' + ch.id + '" aria-label="切换启用状态"' + (ch.enabled ? ' checked' : '') + '>' +
                '<span class="switch-slider"></span>' +
              '</label>' +
            '</div>' +
            '<div class="notify-meta-list">' + renderChannelMetaRows(ch) + '</div>' +
            '<div class="notify-events">' +
              '<span style="font-size:12px;color:var(--text-muted);">订阅事件：</span>' +
              (evBadges || '<span class="badge">无</span>') +
            '</div>' +
            '<div class="notify-card-actions">' +
              '<button type="button" class="btn btn-sm" data-test-notify="' + ch.id + '">' + ICONS.svg('send') + '<span>发送测试</span></button>' +
              '<div class="toolbar-group">' +
                '<button type="button" class="btn btn-sm btn-ghost" data-edit-notify="' + ch.id + '">' + ICONS.svg('edit-3') + '<span>编辑</span></button>' +
                '<button type="button" class="btn btn-sm btn-danger" data-del-notify="' + ch.id + '" data-name="' + esc(ch.name) + '">' + ICONS.svg('trash-2') + '<span>删除</span></button>' +
              '</div>' +
            '</div>' +
          '</article>';
        }).join('') + '</div>';
      }

      ws.innerHTML =
        '<div class="toolbar">' +
          '<div class="form-hint" style="margin:0;">支持多渠道并行推送（Telegram Bot / 企业微信 / SMTP 邮箱），所有密钥均采用本地主密钥 AES-256-GCM 加密存库。</div>' +
          '<button type="button" class="btn btn-primary" id="btn-new-notify">' + ICONS.svg('plus') + '<span>添加通知渠道</span></button>' +
        '</div>' +
        bodyHTML;
      API.setContainerLoading(ws, false);
      API.animateEnter(ws);

      var openAdd = function () {
        openChannelModal(null, function () { renderNotificationsView(ws); });
      };
      document.getElementById('btn-new-notify').addEventListener('click', openAdd);
      var emptyAdd = document.getElementById('btn-empty-new-notify');
      if (emptyAdd) emptyAdd.addEventListener('click', openAdd);

      // 启用开关切换
      ws.querySelectorAll('[data-toggle-notify]').forEach(function (cb) {
        cb.addEventListener('change', async function () {
          var id = Number(cb.getAttribute('data-toggle-notify'));
          var found = items.find(function (x) { return x.id === id; });
          if (!found) return;
          cb.disabled = true;
          try {
            await API.put('/api/notifications/' + id, buildTogglePayload(found, cb.checked));
            found.enabled = cb.checked;
            API.toast(cb.checked ? '已启用该通知渠道' : '已停用该通知渠道', 'success');
          } catch (err) {
            cb.checked = !cb.checked;
            API.toast(err.message || '切换启用状态失败', 'error');
          } finally {
            cb.disabled = false;
          }
        });
      });

      // 发送测试通知
      ws.querySelectorAll('[data-test-notify]').forEach(function (btn) {
        btn.addEventListener('click', async function () {
          var id = Number(btn.getAttribute('data-test-notify'));
          API.setButtonLoading(btn, true, '发送测试中...');
          try {
            var testRes = await API.post('/api/notifications/' + id + '/test', {});
            API.toast((testRes && testRes.message) || '测试通知发送成功', 'success');
          } catch (err) {
            API.toast(err.message || '测试通知发送失败', 'error');
          } finally {
            API.setButtonLoading(btn, false);
          }
        });
      });

      // 编辑渠道
      ws.querySelectorAll('[data-edit-notify]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var id = Number(btn.getAttribute('data-edit-notify'));
          var found = items.find(function (x) { return x.id === id; });
          if (found) {
            openChannelModal(found, function () { renderNotificationsView(ws); });
          }
        });
      });

      // 删除渠道
      ws.querySelectorAll('[data-del-notify]').forEach(function (btn) {
        btn.addEventListener('click', async function () {
          var id = Number(btn.getAttribute('data-del-notify'));
          var name = btn.getAttribute('data-name') || '该渠道';
          var ok = await API.confirmDialog({
            title: '删除通知渠道',
            message: '确认删除通知渠道「' + name + '」吗？删除后将不再向该渠道推送事件消息。',
            confirmText: '确认删除',
            danger: true
          });
          if (!ok) return;
          API.setButtonLoading(btn, true, '删除中...');
          try {
            await API.del('/api/notifications/' + id);
            API.toast('通知渠道已删除', 'success');
            renderNotificationsView(ws);
          } catch (err) {
            API.toast(err.message || '删除渠道失败', 'error');
            API.setButtonLoading(btn, false);
          }
        });
      });
    } catch (err) {
      if (seq !== notifyLoadSeq || (ws.dataset.routeSeq || '') !== routeSeq || !document.body.contains(ws)) return;
      API.setContainerLoading(ws, false);
      ws.innerHTML =
        '<div class="card"><div class="empty-state">' +
          ICONS.svg('alert-triangle', 'icon-xl') +
          '<div class="empty-state-title">加载通知渠道失败</div>' +
          '<div>' + esc(err.message || '请稍后重试') + '</div>' +
        '</div></div>';
    }
  }

  window.ZBlogNotifications = {
    renderNotificationsView: renderNotificationsView
  };
})();
