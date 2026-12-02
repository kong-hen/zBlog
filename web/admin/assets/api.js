/* zBlog 管理后台 API 客户端与通用 UI 工具 */
(function () {
  'use strict';

  function resolveAdminBase() {
    var base = window.__ZBLOG_ADMIN_BASE__;
    if (!base) {
      var meta = document.querySelector('meta[name="zblog-admin-base"]');
      base = meta ? meta.getAttribute('content') : '/admin';
    }
    base = String(base || '/admin').replace(/\/+$/, '');
    return base || '/admin';
  }

  var ADMIN_BASE = resolveAdminBase();

  function apiURL(path) {
    if (!path.startsWith('/')) path = '/' + path;
    return ADMIN_BASE + path;
  }

  function escapeHTML(str) {
    return String(str == null ? '' : str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function safeURL(raw, allowRelative) {
    var s = String(raw == null ? '' : raw).trim();
    if (!s || /[\u0000-\u0020\u007f"'<>\\]/.test(s)) return '';
    if (/^https?:\/\//i.test(s)) return s;
    if (allowRelative !== false && s.charAt(0) === '/' && s.charAt(1) !== '/') return s;
    return '';
  }

  function formatDate(iso) {
    if (!iso) return '-';
    var d = new Date(iso);
    if (isNaN(d.getTime())) return String(iso);
    var pad = function (n) { return n < 10 ? '0' + n : String(n); };
    return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) +
      ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  function formatBytes(bytes) {
    var n = Number(bytes || 0);
    if (n < 1024) return n + ' B';
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
    if (n < 1024 * 1024 * 1024) return (n / (1024 * 1024)).toFixed(2) + ' MB';
    return (n / (1024 * 1024 * 1024)).toFixed(2) + ' GB';
  }

  function slugifyASCII(text) {
    return String(text || '')
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-+|-+$/g, '')
      .slice(0, 120);
  }

  function toast(message, type) {
    var container = document.getElementById('toast-container');
    if (!container) return;
    var kind = type || 'info';
    var iconName = kind === 'success' ? 'check-circle' : (kind === 'error' ? 'alert-triangle' : (kind === 'warning' ? 'alert-triangle' : 'info'));
    var el = document.createElement('div');
    el.className = 'toast toast-' + kind;
    el.innerHTML = window.ZBlogIcons.svg(iconName) + '<span>' + escapeHTML(message) + '</span>';
    container.appendChild(el);
    setTimeout(function () {
      el.remove();
    }, 3600);
  }

  function closeModal() {
    var root = document.getElementById('modal-root');
    if (root) root.innerHTML = '';
  }

  function openModal(opts) {
    var root = document.getElementById('modal-root');
    if (!root) return null;
    var sizeCls = opts.large ? ' modal-lg' : '';
    root.innerHTML =
      '<div class="modal-overlay" data-modal-backdrop>' +
        '<div class="modal-dialog' + sizeCls + '" role="dialog" aria-modal="true">' +
          '<div class="modal-header">' +
            '<h3 class="modal-title">' + escapeHTML(opts.title || '') + '</h3>' +
            '<button type="button" class="btn btn-ghost btn-icon btn-sm" data-modal-close aria-label="关闭">' + window.ZBlogIcons.svg('x') + '</button>' +
          '</div>' +
          '<div class="modal-body">' + (opts.body || '') + '</div>' +
          (opts.footer ? '<div class="modal-footer">' + opts.footer + '</div>' : '') +
        '</div>' +
      '</div>';

    var overlay = root.querySelector('[data-modal-backdrop]');
    var backdropDown = false;
    overlay.addEventListener('pointerdown', function (e) {
      backdropDown = e.target === overlay;
    });
    overlay.addEventListener('pointerup', function (e) {
      if (e.target !== overlay) backdropDown = false;
    });
    overlay.addEventListener('pointercancel', function () {
      backdropDown = false;
    });
    overlay.addEventListener('click', function (e) {
      var isCloseBtn = Boolean(e.target.closest('[data-modal-close]'));
      var isBackdropClick = backdropDown && e.target === overlay;
      backdropDown = false;
      if (isCloseBtn || isBackdropClick) {
        closeModal();
        if (typeof opts.onClose === 'function') opts.onClose();
      }
    });
    return overlay;
  }

  function confirmDialog(opts) {
    return new Promise(function (resolve) {
      var done = false;
      var finish = function (val) {
        if (done) return;
        done = true;
        closeModal();
        resolve(val);
      };
      var confirmCls = opts.danger ? 'btn-danger-solid' : 'btn-primary';
      var overlay = openModal({
        title: opts.title || '确认操作',
        body: '<p style="margin:0;color:var(--text-body);">' + escapeHTML(opts.message || '') + '</p>' +
          (opts.extraHTML || ''),
        footer:
          '<button type="button" class="btn" data-confirm-cancel>' + escapeHTML(opts.cancelText || '取消') + '</button>' +
          '<button type="button" class="btn ' + confirmCls + '" data-confirm-ok>' + escapeHTML(opts.confirmText || '确认') + '</button>',
        onClose: function () { finish(false); }
      });
      if (!overlay) {
        resolve(false);
        return;
      }
      overlay.querySelector('[data-confirm-cancel]').addEventListener('click', function () { finish(false); });
      overlay.querySelector('[data-confirm-ok]').addEventListener('click', function () { finish(true); });
    });
  }

  var onUnauthorized = null;

  async function request(method, path, options) {
    var opts = options || {};
    var headers = Object.assign({}, opts.headers || {});
    if (method !== 'GET' && method !== 'HEAD') {
      headers['X-Requested-With'] = 'zblog-admin';
    }
    var body = opts.body;
    if (body !== undefined && !(body instanceof FormData)) {
      headers['Content-Type'] = 'application/json';
      body = JSON.stringify(body);
    }

    var resp = await fetch(apiURL(path), {
      method: method,
      headers: headers,
      body: body,
      credentials: 'same-origin',
      signal: opts.signal
    });

    function extractNonJSONError(status, rawText) {
      var s = String(rawText || '').trim();
      if (!s) return '请求失败（HTTP ' + status + '）';
      if (/<(?:!doctype|html|head|body|title|h1)\b/i.test(s)) {
        var titleMatch = s.match(/<title[^>]*>([^<]+)<\/title>/i);
        var h1Match = s.match(/<h1[^>]*>([^<]+)<\/h1>/i);
        var reqIdMatch = s.match(/请求ID[\s\S]{0,120}?<div[^>]*class=["']?value["']?[^>]*>([^<]+)<\/div>/i);
        var hint = (h1Match && h1Match[1]) || (titleMatch && titleMatch[1]) || '';
        hint = String(hint).replace(/\s+/g, ' ').trim();
        if (/WAF|防火墙|拦截/i.test(s)) {
          var wafMsg = '请求被上游 WAF 防护拦截（HTTP ' + status + '）';
          if (reqIdMatch && reqIdMatch[1]) {
            wafMsg += '，请求ID: ' + String(reqIdMatch[1]).trim();
          }
          return wafMsg;
        }
        if (hint) {
          return hint + '（HTTP ' + status + '）';
        }
        return '网关或安全策略返回异常页面（HTTP ' + status + '）';
      }
      if (s.length > 200) {
        return s.slice(0, 200) + '...';
      }
      return s;
    }

    var text = await resp.text();
    var data = null;
    if (text) {
      try {
        data = JSON.parse(text);
      } catch (_) {
        data = { error: extractNonJSONError(resp.status, text) };
      }
    }

    if (!resp.ok) {
      if (resp.status === 401 && !opts.skipAuthRedirect && typeof onUnauthorized === 'function') {
        onUnauthorized();
      }
      var err = new Error((data && data.error) || ('请求失败（HTTP ' + resp.status + '）'));
      err.status = resp.status;
      err.field = data && data.field;
      err.data = data;
      throw err;
    }
    return data;
  }

  var maxUploadMB = 500;

  function setMaxUploadMB(mb) {
    var n = parseInt(mb, 10);
    if (n > 0) maxUploadMB = n;
  }

  function getMaxUploadMB() {
    return maxUploadMB;
  }

  function uploadMediaFile(file, altText, onProgress) {
    if (!file) {
      return Promise.reject(new Error('请选择待上传的文件'));
    }
    var limitBytes = maxUploadMB * 1024 * 1024;
    if (file.size > limitBytes) {
      return Promise.reject(new Error('文件体积超过 ' + maxUploadMB + ' MB 限制（当前 ' + formatBytes(file.size) + '）'));
    }

    var fd = new FormData();
    if (altText) fd.append('alt_text', String(altText));
    fd.append('file', file);

    return new Promise(function (resolve, reject) {
      var xhr = new XMLHttpRequest();
      xhr.open('POST', apiURL('/api/media'), true);
      xhr.setRequestHeader('X-Requested-With', 'zblog-admin');

      if (xhr.upload && typeof onProgress === 'function') {
        xhr.upload.addEventListener('progress', function (ev) {
          var total = ev.lengthComputable && ev.total > 0 ? ev.total : (file.size || 0);
          var loaded = ev.loaded || 0;
          var pct = total > 0 ? Math.min(100, Math.round((loaded / total) * 100)) : 0;
          onProgress({
            loaded: loaded,
            total: total,
            percent: pct,
            determinate: total > 0,
            processing: false
          });
        });
        xhr.upload.addEventListener('load', function () {
          onProgress({
            loaded: file.size || 0,
            total: file.size || 0,
            percent: 100,
            determinate: true,
            processing: true
          });
        });
      }

      xhr.addEventListener('load', function () {
        var data = null;
        if (xhr.responseText) {
          try {
            data = JSON.parse(xhr.responseText);
          } catch (_) {
            var raw = String(xhr.responseText || '').trim();
            var fallbackErr = raw;
            if (/<(?:!doctype|html|head|body|title|h1)\b/i.test(raw)) {
              if (/WAF|防火墙|拦截/i.test(raw)) {
                fallbackErr = '上传请求被上游 WAF 防护拦截（HTTP ' + xhr.status + '）';
              } else {
                fallbackErr = '网关或安全策略返回异常页面（HTTP ' + xhr.status + '）';
              }
            } else if (raw.length > 200) {
              fallbackErr = raw.slice(0, 200) + '...';
            }
            data = { error: fallbackErr };
          }
        }
        if (xhr.status >= 200 && xhr.status < 300) {
          resolve(data && data.media);
          return;
        }
        if (xhr.status === 401 && typeof onUnauthorized === 'function') {
          onUnauthorized();
        }
        var err = new Error((data && data.error) || ('上传失败（HTTP ' + xhr.status + '）'));
        err.status = xhr.status;
        err.field = data && data.field;
        err.data = data;
        reject(err);
      });

      xhr.addEventListener('error', function () {
        reject(new Error('网络异常，上传中断'));
      });
      xhr.addEventListener('abort', function () {
        reject(new Error('上传已取消'));
      });
      xhr.addEventListener('timeout', function () {
        reject(new Error('上传超时，请检查网络或文件大小'));
      });

      xhr.send(fd);
    });
  }

  var ARCHIVE_EXTS = { '.zip': 1, '.rar': 1, '.7z': 1, '.tar': 1, '.gz': 1, '.tgz': 1, '.tar.gz': 1, '.bz2': 1, '.tar.bz2': 1, '.xz': 1, '.tar.xz': 1, '.zst': 1, '.tar.zst': 1, '.lz4': 1, '.cab': 1 };
  var PACKAGE_EXTS = { '.apk': 1, '.aab': 1, '.xapk': 1, '.apkm': 1, '.apks': 1, '.ipa': 1, '.jar': 1, '.war': 1, '.xpi': 1, '.vsix': 1, '.crx': 1, '.exe': 1, '.dll': 1, '.msi': 1, '.dmg': 1, '.pkg': 1, '.deb': 1, '.rpm': 1, '.appimage': 1, '.iso': 1 };
  var DOCUMENT_EXTS = { '.pdf': 1, '.doc': 1, '.docx': 1, '.xls': 1, '.xlsx': 1, '.ppt': 1, '.pptx': 1, '.odt': 1, '.ods': 1, '.odp': 1, '.wps': 1, '.et': 1, '.dps': 1, '.epub': 1, '.xmind': 1, '.rtf': 1, '.txt': 1, '.md': 1, '.markdown': 1, '.csv': 1, '.tsv': 1, '.log': 1 };
  var SHEET_EXTS = { '.xls': 1, '.xlsx': 1, '.csv': 1, '.tsv': 1, '.ods': 1, '.et': 1 };
  var CODE_EXTS = { '.json': 1, '.yaml': 1, '.yml': 1, '.toml': 1, '.ini': 1, '.conf': 1, '.cfg': 1, '.properties': 1, '.sql': 1, '.patch': 1, '.diff': 1 };
  var IMAGE_EXTS = { '.jpg': 1, '.jpeg': 1, '.png': 1, '.webp': 1, '.gif': 1, '.bmp': 1, '.ico': 1, '.avif': 1, '.heic': 1, '.heif': 1, '.tif': 1, '.tiff': 1 };
  var PLAYABLE_VIDEO_EXTS = { '.mp4': 1, '.webm': 1, '.ogv': 1, '.mov': 1, '.m4v': 1 };
  var PLAYABLE_AUDIO_EXTS = { '.mp3': 1, '.wav': 1, '.ogg': 1, '.oga': 1, '.opus': 1, '.m4a': 1, '.flac': 1, '.aac': 1 };

  function extractMediaExt(media) {
    var raw = String((media && (media.storage_path || media.url || media.filename)) || '').split('?')[0].split('#')[0].toLowerCase();
    var compound = ['.tar.gz', '.tar.bz2', '.tar.xz', '.tar.zst'];
    for (var i = 0; i < compound.length; i++) {
      if (raw.slice(-compound[i].length) === compound[i]) return compound[i];
    }
    var dot = raw.lastIndexOf('.');
    return dot >= 0 ? raw.slice(dot) : '';
  }

  function isImageMedia(media) {
    if (!media) return false;
    var mime = String(media.mime_type || '').toLowerCase();
    if (mime.indexOf('image/') === 0 && mime !== 'image/vnd.adobe.photoshop') return true;
    return Boolean(IMAGE_EXTS[extractMediaExt(media)]);
  }

  function isPlayableVideoMedia(media) {
    if (!media) return false;
    var ext = extractMediaExt(media);
    if (PLAYABLE_VIDEO_EXTS[ext]) return true;
    var mime = String(media.mime_type || '').toLowerCase();
    return mime === 'video/mp4' || mime === 'video/webm' || mime === 'video/ogg' || mime === 'video/quicktime' || mime === 'video/x-m4v';
  }

  function isPlayableAudioMedia(media) {
    if (!media) return false;
    var ext = extractMediaExt(media);
    if (PLAYABLE_AUDIO_EXTS[ext]) return true;
    var mime = String(media.mime_type || '').toLowerCase();
    return mime.indexOf('audio/') === 0 && mime !== 'audio/x-ms-wma';
  }

  function getMediaCategory(media) {
    if (!media) return 'other';
    var mime = String(media.mime_type || '').toLowerCase();
    var ext = extractMediaExt(media);
    if (mime.indexOf('image/') === 0) return 'image';
    if (mime.indexOf('video/') === 0) return 'video';
    if (mime.indexOf('audio/') === 0) return 'audio';
    if (ARCHIVE_EXTS[ext]) return 'archive';
    if (PACKAGE_EXTS[ext]) return 'package';
    if (DOCUMENT_EXTS[ext]) return 'document';
    return 'other';
  }

  function getMediaExtLabel(media) {
    var ext = extractMediaExt(media).replace(/^\./, '').toUpperCase();
    return ext || 'FILE';
  }

  function getMediaIconName(media) {
    var cat = getMediaCategory(media);
    var ext = extractMediaExt(media);
    if (cat === 'image') return 'image';
    if (cat === 'video') return 'video';
    if (cat === 'audio') return 'music';
    if (cat === 'archive') return 'file-archive';
    if (cat === 'package') return 'package';
    if (SHEET_EXTS[ext]) return 'file-spreadsheet';
    if (CODE_EXTS[ext]) return 'file-code';
    if (cat === 'document') return 'file-text';
    return 'file';
  }

  function formatMediaMeta(media) {
    if (!media) return '';
    var sizeText = formatBytes(media.size_bytes);
    if (isImageMedia(media) && media.width > 0 && media.height > 0) {
      return media.width + '×' + media.height + ' · ' + sizeText;
    }
    return getMediaExtLabel(media) + ' · ' + sizeText;
  }

  function buildMediaInsertMarkdown(media, opts) {
    if (!media || !media.url) return '';
    var o = opts || {};
    var url = String(media.url);
    var filename = String(media.filename || url.split('/').pop() || '附件');

    if (isImageMedia(media)) {
      var rawAlt = media.alt_text || media.alt || filename.replace(/\.[^.]+$/, '') || '图片';
      return '![' + String(rawAlt).replace(/[\[\]\r\n]/g, '') + '](' + url + ')';
    }
    if (!o.asLink && isPlayableVideoMedia(media)) {
      return buildVideoInsertMarkdown({
        url: url,
        filename: filename,
        poster: o.poster || '',
        title: o.title || '',
        muted: Boolean(o.muted),
        loop: Boolean(o.loop)
      });
    }
    if (!o.asLink && isPlayableAudioMedia(media)) {
      return '<audio controls preload="metadata" src="' + escapeHTML(url) + '"></audio>';
    }
    var safeLabel = filename.replace(/[\[\]\r\n]/g, '');
    if (Number(media.size_bytes) > 0) {
      safeLabel += ' (' + formatBytes(media.size_bytes) + ')';
    }
    return '[' + safeLabel + '](' + url + ')';
  }

  function renderMediaThumbHTML(media, variant) {
    if (isImageMedia(media)) {
      if (variant === 'attach') {
        return '<img class="te-attach-thumb" src="' + escapeHTML(media.url) + '" alt="' + escapeHTML(media.alt_text || media.filename) + '" loading="lazy">';
      }
      return '<div class="media-preview"><img src="' + escapeHTML(media.url) + '" alt="' + escapeHTML(media.alt_text || media.filename) + '" loading="lazy"></div>';
    }
    var iconName = getMediaIconName(media);
    var extLabel = getMediaExtLabel(media);
    if (variant === 'attach') {
      return '<div class="te-attach-file-thumb" aria-hidden="true">' +
        window.ZBlogIcons.svg(iconName) +
        '<span class="te-attach-ext-pill">' + escapeHTML(extLabel) + '</span>' +
      '</div>';
    }
    return '<div class="media-preview media-file-preview">' +
      window.ZBlogIcons.svg(iconName, 'icon-xl') +
      '<span class="media-ext-badge">' + escapeHTML(extLabel) + '</span>' +
    '</div>';
  }

  async function copyText(text, okMsg) {
    try {
      if (navigator.clipboard && navigator.clipboard.writeText) {
        await navigator.clipboard.writeText(text);
      } else {
        var ta = document.createElement('textarea');
        ta.value = text;
        ta.style.position = 'fixed';
        ta.style.opacity = '0';
        document.body.appendChild(ta);
        ta.select();
        document.execCommand('copy');
        ta.remove();
      }
      toast(okMsg || '已复制到剪贴板', 'success');
    } catch (_) {
      toast('复制失败，请手动复制', 'error');
    }
  }

  function buildVideoInsertMarkdown(opts) {
    var o = opts || {};
    var url = String(o.url || '').trim();
    if (!url) return '';
    var filename = String(o.filename || url.split('/').pop() || '视频');
    var attrs = [
      'controls',
      'preload="metadata"',
      'playsinline',
      'width="800"',
      'height="450"'
    ];
    if (o.muted) attrs.push('muted');
    if (o.loop) attrs.push('loop');
    var poster = String(o.poster || '').trim();
    if (poster) {
      attrs.push('poster="' + escapeHTML(poster) + '"');
    }
    var title = String(o.title || '').trim();
    if (title) {
      attrs.push('title="' + escapeHTML(title) + '"');
    }
    attrs.push('src="' + escapeHTML(url) + '"');
    var downloadHref = url.indexOf('/uploads/') === 0
      ? (url + (url.indexOf('?') === -1 ? '?download=1' : '&download=1'))
      : url;
    return '<video ' + attrs.join(' ') + '><a href="' + escapeHTML(downloadHref) + '">下载 ' + escapeHTML(filename) + '</a></video>';
  }

  function setContainerLoading(container, loading, text) {
    if (!container) return;
    var existingBar = container.querySelector(':scope > .panel-loading-bar');
    var existingOverlay = container.querySelector(':scope > .panel-loading-overlay');
    if (loading) {
      container.classList.add('async-panel');
      container.setAttribute('aria-busy', 'true');
      var msg = String(text || '加载中...');
      // 当容器为空或仅包含占位 loading 时直接展示标准等待块；已有内容时叠加不遮挡排版的高斯蒙层，避免白屏闪烁
      var hasNonLoaderChildren = false;
      for (var i = 0; i < container.children.length; i++) {
        var ch = container.children[i];
        if (!ch.classList.contains('boot-loading') && !ch.classList.contains('panel-loading-bar') && !ch.classList.contains('panel-loading-overlay')) {
          hasNonLoaderChildren = true;
          break;
        }
      }
      if (!hasNonLoaderChildren) {
        container.innerHTML = '<div class="boot-loading" style="min-height:180px;"><span class="spinner" aria-hidden="true"></span><span>' + escapeHTML(msg) + '</span></div>';
        return;
      }
      if (!existingBar) {
        var bar = document.createElement('div');
        bar.className = 'panel-loading-bar';
        bar.setAttribute('aria-hidden', 'true');
        container.prepend(bar);
      }
      if (!existingOverlay) {
        var ov = document.createElement('div');
        ov.className = 'panel-loading-overlay';
        ov.innerHTML = '<div class="panel-loading-pill" role="status"><span class="spinner" aria-hidden="true"></span><span>' + escapeHTML(msg) + '</span></div>';
        container.appendChild(ov);
      } else {
        var pillSpan = existingOverlay.querySelector('.panel-loading-pill span:last-child');
        if (pillSpan) pillSpan.textContent = msg;
      }
      container.querySelectorAll('.pagination button').forEach(function (btn) {
        if (!btn.disabled) {
          btn.dataset.loadingDisabled = '1';
          btn.disabled = true;
        }
      });
    } else {
      container.removeAttribute('aria-busy');
      if (existingBar) existingBar.remove();
      if (existingOverlay) existingOverlay.remove();
      container.querySelectorAll('.pagination button[data-loading-disabled="1"]').forEach(function (btn) {
        btn.disabled = false;
        delete btn.dataset.loadingDisabled;
      });
    }
  }

  function animateEnter(el) {
    if (!el) return;
    el.classList.remove('view-enter');
    void el.offsetWidth;
    el.classList.add('view-enter');
  }

  function scrollWorkspaceTop() {
    var ws = document.getElementById('workspace-scroll') || document.getElementById('workspace');
    var reduce = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    if (ws && ws.scrollTop > 24) {
      ws.scrollTo({ top: 0, behavior: reduce ? 'auto' : 'smooth' });
      return;
    }
    if (window.scrollY > 24) {
      window.scrollTo({ top: 0, behavior: reduce ? 'auto' : 'smooth' });
    }
  }

  function setButtonLoading(btn, loading, loadingText) {
    if (!btn) return;
    if (loading) {
      if (!btn.dataset.origHtml) btn.dataset.origHtml = btn.innerHTML;
      btn.disabled = true;
      btn.innerHTML = '<span class="spinner" aria-hidden="true"></span><span>' + escapeHTML(loadingText || '处理中...') + '</span>';
    } else {
      btn.disabled = false;
      if (btn.dataset.origHtml) {
        btn.innerHTML = btn.dataset.origHtml;
        delete btn.dataset.origHtml;
      }
    }
  }

  window.ZBlogAPI = {
    adminBase: ADMIN_BASE,
    apiURL: apiURL,
    request: request,
    get: function (p, o) { return request('GET', p, o); },
    post: function (p, b, o) { return request('POST', p, Object.assign({ body: b }, o)); },
    put: function (p, b, o) { return request('PUT', p, Object.assign({ body: b }, o)); },
    del: function (p, o) { return request('DELETE', p, o); },
    uploadMediaFile: uploadMediaFile,
    setMaxUploadMB: setMaxUploadMB,
    getMaxUploadMB: getMaxUploadMB,
    isImageMedia: isImageMedia,
    isPlayableVideoMedia: isPlayableVideoMedia,
    isPlayableAudioMedia: isPlayableAudioMedia,
    formatMediaMeta: formatMediaMeta,
    buildMediaInsertMarkdown: buildMediaInsertMarkdown,
    buildVideoInsertMarkdown: buildVideoInsertMarkdown,
    renderMediaThumbHTML: renderMediaThumbHTML,
    setContainerLoading: setContainerLoading,
    animateEnter: animateEnter,
    scrollWorkspaceTop: scrollWorkspaceTop,
    setOnUnauthorized: function (fn) { onUnauthorized = fn; },
    escapeHTML: escapeHTML,
    safeURL: safeURL,
    formatDate: formatDate,
    formatBytes: formatBytes,
    slugifyASCII: slugifyASCII,
    toast: toast,
    openModal: openModal,
    closeModal: closeModal,
    confirmDialog: confirmDialog,
    copyText: copyText,
    setButtonLoading: setButtonLoading
  };
})();
