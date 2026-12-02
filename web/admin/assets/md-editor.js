/* zBlog Typecho 风格定制 Markdown 编辑器引擎 */
(function () {
  'use strict';

  var API = window.ZBlogAPI;
  var ICONS = window.ZBlogIcons;
  var esc = API.escapeHTML;

  var STORAGE_VIEW_MODE = 'zblog-editor-view-mode';
  var STORAGE_LINE_NUMBERS = 'zblog-editor-line-numbers';
  var STORAGE_SYNC_SCROLL = 'zblog-editor-sync-scroll';
  var STORAGE_SPLIT_RATIO = 'zblog-editor-split-ratio';
  var SESSION_LAST_LANG = 'zblog-editor-last-lang';

  var MAX_HISTORY = 150;
  var TYPING_MERGE_MS = 600;
  var PREVIEW_DEBOUNCE_MS = 280;
  var GUTTER_DEGRADE_LINES = 1500;

  var CODE_LANGUAGES = [
    { value: 'go', label: 'Go' },
    { value: 'javascript', label: 'JavaScript (js)' },
    { value: 'typescript', label: 'TypeScript (ts)' },
    { value: 'python', label: 'Python' },
    { value: 'bash', label: 'Bash / Shell' },
    { value: 'html', label: 'HTML' },
    { value: 'css', label: 'CSS / SCSS' },
    { value: 'json', label: 'JSON' },
    { value: 'yaml', label: 'YAML' },
    { value: 'toml', label: 'TOML' },
    { value: 'sql', label: 'SQL' },
    { value: 'markdown', label: 'Markdown' },
    { value: 'rust', label: 'Rust' },
    { value: 'java', label: 'Java' },
    { value: 'c', label: 'C' },
    { value: 'cpp', label: 'C++' },
    { value: 'csharp', label: 'C#' },
    { value: 'php', label: 'PHP' },
    { value: 'ruby', label: 'Ruby' },
    { value: 'swift', label: 'Swift' },
    { value: 'kotlin', label: 'Kotlin' },
    { value: 'dockerfile', label: 'Dockerfile' },
    { value: 'nginx', label: 'Nginx' },
    { value: 'xml', label: 'XML' },
    { value: 'diff', label: 'Diff' },
    { value: 'graphql', label: 'GraphQL' },
    { value: 'lua', label: 'Lua' },
    { value: 'ini', label: 'INI' },
    { value: 'text', label: '纯文本 (text)' }
  ];

  var PAIR_WRAP_MAP = {
    '`': ['`', '`'],
    '*': ['*', '*'],
    '~': ['~', '~'],
    '[': ['[', ']'],
    '(': ['(', ')']
  };

  var instanceSeq = 0;

  function safeStorageGet(storage, key) {
    try {
      return storage.getItem(key);
    } catch (_) {
      return null;
    }
  }

  function safeStorageSet(storage, key, val) {
    try {
      storage.setItem(key, String(val));
    } catch (_) {}
  }

  function clamp(num, min, max) {
    return Math.min(max, Math.max(min, num));
  }

  function prefersReducedMotion() {
    return typeof window.matchMedia === 'function' &&
      window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  }

  function isIMEEvent(e) {
    return Boolean(e && (e.isComposing || e.keyCode === 229));
  }

  function formatCurrentDateTime() {
    var d = new Date();
    var pad = function (n) { return n < 10 ? '0' + n : String(n); };
    return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) +
      ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
  }

  function sanitizeFilename(raw) {
    var s = String(raw || '').trim()
      .replace(/[\\/:*?"<>|\r\n]+/g, '-')
      .replace(/\s+/g, '-')
      .replace(/-+/g, '-')
      .replace(/^-+|-+$/g, '');
    return s || 'untitled';
  }

  function stripInlineMarkdown(raw) {
    return String(raw || '')
      .replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1')
      .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
      .replace(/`([^`]+)`/g, '$1')
      .replace(/(\*\*|__|~~|\*|_)/g, '')
      .replace(/<[^>]+>/g, '')
      .replace(/\s+/g, ' ')
      .trim();
  }

  function normalizeHeadingText(str) {
    return stripInlineMarkdown(str).toLowerCase();
  }

  function isValidMode(mode) {
    return mode === 'edit' || mode === 'split' || mode === 'preview';
  }

  function getLineBounds(text, start, end) {
    var lineStart = text.lastIndexOf('\n', start - 1) + 1;
    var effectiveEnd = end > start && text.charAt(end - 1) === '\n' ? end - 1 : end;
    var nextNl = text.indexOf('\n', effectiveEnd);
    var lineEnd = nextNl === -1 ? text.length : nextNl;
    return { start: lineStart, end: lineEnd };
  }

  function countNewlinesBefore(text, pos) {
    var count = 0;
    var idx = -1;
    while ((idx = text.indexOf('\n', idx + 1)) !== -1 && idx < pos) {
      count++;
    }
    return count;
  }

  function getCursorStats(text, pos) {
    var safePos = clamp(pos || 0, 0, text.length);
    var line = 1;
    var lastNl = -1;
    var idx = -1;
    while ((idx = text.indexOf('\n', idx + 1)) !== -1 && idx < safePos) {
      line++;
      lastNl = idx;
    }
    var col = safePos - lastNl;
    var totalLines = 1;
    idx = safePos - 1;
    while ((idx = text.indexOf('\n', idx + 1)) !== -1) {
      totalLines++;
    }
    return {
      line: line,
      col: col,
      totalLines: totalLines,
      chars: text.length
    };
  }

  function parseMarkdownHeadings(text) {
    var lines = text.split('\n');
    var headings = [];
    var offset = 0;
    var fenceChar = '';
    var fenceLen = 0;

    for (var i = 0; i < lines.length; i++) {
      var line = lines[i];
      var lineLen = line.length;

      if (fenceChar) {
        var closeMatch = line.match(/^\s{0,3}(`{3,}|~{3,})\s*$/);
        if (closeMatch && closeMatch[1].charAt(0) === fenceChar && closeMatch[1].length >= fenceLen) {
          fenceChar = '';
          fenceLen = 0;
        }
        offset += lineLen + 1;
        continue;
      }

      var openMatch = line.match(/^\s{0,3}(`{3,}|~{3,})(.*)$/);
      if (openMatch) {
        var marker = openMatch[1];
        var info = openMatch[2] || '';
        if (marker.charAt(0) !== '`' || info.indexOf('`') === -1) {
          fenceChar = marker.charAt(0);
          fenceLen = marker.length;
          offset += lineLen + 1;
          continue;
        }
      }

      var atxMatch = line.match(/^\s{0,3}(#{1,6})(?:\s+(.*?))?(?:\s+#+\s*)?$/);
      if (atxMatch) {
        var level = atxMatch[1].length;
        var rawText = (atxMatch[2] || '').trim();
        var plain = stripInlineMarkdown(rawText);
        if (plain) {
          headings.push({
            lineIndex: i,
            startOffset: offset,
            endOffset: offset + lineLen,
            level: level,
            rawText: rawText,
            plainText: plain
          });
        }
      } else if (i + 1 < lines.length && line.trim() !== '' && !/^\s{0,3}(?:>|[-*+]|\d+\.)\s/.test(line)) {
        var nextLine = lines[i + 1];
        var setextMatch = nextLine.match(/^\s{0,3}(=+|-+)\s*$/);
        if (setextMatch) {
          var sLevel = setextMatch[1].charAt(0) === '=' ? 1 : 2;
          var sRaw = line.trim();
          var sPlain = stripInlineMarkdown(sRaw);
          if (sPlain) {
            headings.push({
              lineIndex: i,
              startOffset: offset,
              endOffset: offset + lineLen,
              level: sLevel,
              rawText: sRaw,
              plainText: sPlain
            });
          }
        }
      }

      offset += lineLen + 1;
    }
    return headings;
  }

  function create(mountEl, options) {
    if (!mountEl) {
      throw new Error('ZBlogMdEditor.create 缺少挂载容器 mountEl');
    }

    var opts = options || {};
    var uid = 'te-' + (++instanceSeq);
    var textareaId = opts.textareaId || (uid + '-textarea');
    var headingPopoverId = uid + '-popover-heading';
    var morePopoverId = uid + '-popover-more';
    var owoPopoverId = uid + '-popover-owo';

    var savedMode = safeStorageGet(localStorage, STORAGE_VIEW_MODE);
    var initialMode = isValidMode(opts.initialMode)
      ? opts.initialMode
      : (isValidMode(savedMode) ? savedMode : 'split');

    var savedLineNumbers = safeStorageGet(localStorage, STORAGE_LINE_NUMBERS);
    var savedSyncScroll = safeStorageGet(localStorage, STORAGE_SYNC_SCROLL);
    var savedRatio = parseFloat(safeStorageGet(localStorage, STORAGE_SPLIT_RATIO) || '50');
    var initialRatio = isFinite(savedRatio) ? clamp(savedRatio, 25, 75) : 50;

    var supportsPopover = typeof HTMLElement !== 'undefined' && 'popover' in HTMLElement.prototype;
    var supportsPositionArea = typeof CSS !== 'undefined' &&
      typeof CSS.supports === 'function' &&
      CSS.supports('position-area', 'block-end');
    var supportsFocusGroup = typeof HTMLElement !== 'undefined' && 'focusGroup' in HTMLElement.prototype;

    var state = {
      mode: initialMode,
      lineNumbers: savedLineNumbers !== 'false',
      syncScroll: savedSyncScroll !== 'false',
      splitRatio: initialRatio,
      fullscreen: false,
      saving: false,
      publishLabel: opts.publishLabel || '发布',
      destroyed: false,
      isComposing: false,
      previewTimer: null,
      previewReqSeq: 0,
      previewAbort: null,
      lastWordCount: 0,
      lastReadingTime: 1,
      gutterRaf: null,
      lastGutterKey: '',
      lastLineHeights: [],
      syncLock: null,
      syncLockTimer: null,
      dragDepth: 0,
      findMatches: [],
      findIndex: -1,
      caseSensitive: false,
      uploadBarTimer: null,
      prevBodyOverflow: ''
    };

    var initialVal = String(opts.initialValue == null ? '' : opts.initialValue);
    var history = [{ value: initialVal, selStart: 0, selEnd: 0 }];
    var historyIndex = 0;
    var lastActionType = 'init';
    var lastTypingTime = 0;
    var cleanupFns = [];

    function addListener(target, type, fn, listenerOpts) {
      target.addEventListener(type, fn, listenerOpts);
      cleanupFns.push(function () {
        target.removeEventListener(type, fn, listenerOpts);
      });
    }

    function buildToolbarHTML() {
      return '' +
        '<div class="te-toolbar" role="toolbar" focusgroup="toolbar wrap" aria-label="Markdown 编辑工具栏" aria-controls="' + esc(textareaId) + '">' +
          '<div class="te-toolbar-group" role="group" aria-label="撤销与重做">' +
            '<button type="button" class="te-tool-btn" data-te-cmd="undo" title="撤销 (Ctrl/Cmd+Z)" aria-label="撤销" aria-disabled="true">' + ICONS.svg('undo-2') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="redo" title="重做 (Ctrl/Cmd+Shift+Z)" aria-label="重做" aria-disabled="true">' + ICONS.svg('redo-2') + '</button>' +
          '</div>' +
          '<span class="te-toolbar-sep" role="separator" aria-orientation="vertical"></span>' +
          '<div class="te-toolbar-group" role="group" aria-label="标题与文字格式">' +
            '<button type="button" class="te-tool-btn" data-te-popover-trigger="heading" popovertarget="' + esc(headingPopoverId) + '" title="插入标题" aria-label="插入标题" aria-expanded="false">' +
              ICONS.svg('heading') + ICONS.svg('chevron-down') +
            '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="bold" title="加粗 (Ctrl/Cmd+B)" aria-label="加粗">' + ICONS.svg('bold') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="italic" title="斜体 (Ctrl/Cmd+I)" aria-label="斜体">' + ICONS.svg('italic') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="strike" title="删除线 (Ctrl/Cmd+Shift+X)" aria-label="删除线">' + ICONS.svg('strikethrough') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="inline-code" title="行内代码 (Ctrl/Cmd+E)" aria-label="行内代码">' + ICONS.svg('code') + '</button>' +
          '</div>' +
          '<span class="te-toolbar-sep" role="separator" aria-orientation="vertical"></span>' +
          '<div class="te-toolbar-group" role="group" aria-label="段落与列表">' +
            '<button type="button" class="te-tool-btn" data-te-cmd="quote" title="引用" aria-label="引用">' + ICONS.svg('quote') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="ul" title="无序列表" aria-label="无序列表">' + ICONS.svg('list') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="ol" title="有序列表" aria-label="有序列表">' + ICONS.svg('list-ordered') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="task" title="任务列表" aria-label="任务列表">' + ICONS.svg('check-square') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="hr" title="分割线" aria-label="分割线">' + ICONS.svg('minus') + '</button>' +
          '</div>' +
          '<span class="te-toolbar-sep" role="separator" aria-orientation="vertical"></span>' +
          '<div class="te-toolbar-group" role="group" aria-label="媒体与结构化插入">' +
            '<button type="button" class="te-tool-btn" data-te-cmd="link" title="插入链接 (Ctrl/Cmd+K)" aria-label="插入链接">' + ICONS.svg('link-2') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="image" title="插入图片" aria-label="插入图片">' + ICONS.svg('image') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="video" title="插入视频" aria-label="插入视频">' + ICONS.svg('video') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="attachment" title="插入文件 / 附件" aria-label="插入文件 / 附件">' + ICONS.svg('paperclip') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="codeblock" title="插入代码块 (Ctrl/Cmd+Shift+C)" aria-label="插入代码块">' + ICONS.svg('file-code') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-cmd="table" title="插入表格" aria-label="插入表格">' + ICONS.svg('table') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-popover-trigger="owo" popovertarget="' + esc(owoPopoverId) + '" title="插入表情" aria-label="插入表情" aria-expanded="false">' + ICONS.svg('smile') + '</button>' +
          '</div>' +
          '<span class="te-toolbar-sep" role="separator" aria-orientation="vertical"></span>' +
          '<div class="te-toolbar-group" role="group" aria-label="更多语法与查找">' +
            '<button type="button" class="te-tool-btn" data-te-popover-trigger="more" popovertarget="' + esc(morePopoverId) + '" title="更多语法与导出" aria-label="更多语法与导出" aria-expanded="false">' +
              ICONS.svg('more-horizontal') + ICONS.svg('chevron-down') +
            '</button>' +
            '<button type="button" class="te-tool-btn" data-te-toggle="find" title="查找与替换 (Ctrl/Cmd+F)" aria-label="查找与替换" aria-pressed="false">' + ICONS.svg('search') + '</button>' +
          '</div>' +
          '<span class="te-toolbar-sep" role="separator" aria-orientation="vertical"></span>' +
          '<div class="te-toolbar-group" role="group" aria-label="视图与辅助选项">' +
            '<button type="button" class="te-tool-btn" data-te-toggle="line-numbers" title="显示行号" aria-label="显示行号" aria-pressed="' + (state.lineNumbers ? 'true' : 'false') + '">' + ICONS.svg('hash') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-toggle="sync-scroll" title="同步滚动" aria-label="同步滚动" aria-pressed="' + (state.syncScroll ? 'true' : 'false') + '">' + ICONS.svg('arrow-up-down') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-mode="edit" title="仅编辑视图" aria-label="仅编辑视图" aria-pressed="' + (state.mode === 'edit' ? 'true' : 'false') + '">' + ICONS.svg('type') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-mode="split" title="分栏对照视图" aria-label="分栏对照视图" aria-pressed="' + (state.mode === 'split' ? 'true' : 'false') + '">' + ICONS.svg('columns') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-mode="preview" title="仅预览视图" aria-label="仅预览视图" aria-pressed="' + (state.mode === 'preview' ? 'true' : 'false') + '">' + ICONS.svg('eye') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-toggle="fullscreen" title="全屏写作" aria-label="全屏写作" aria-pressed="false">' + ICONS.svg('maximize-2') + '</button>' +
          '</div>' +
          '<div class="te-toolbar-spacer"></div>' +
          '<div class="te-fullscreen-actions">' +
            '<button type="button" class="btn btn-sm" data-te-fs-action="save-draft">保存草稿</button>' +
            '<button type="button" class="btn btn-sm btn-primary" data-te-fs-action="publish">' + ICONS.svg('check') + '<span>' + esc(state.publishLabel) + '</span></button>' +
          '</div>' +
        '</div>';
    }

    function buildPopoversHTML() {
      return '' +
        '<div id="' + esc(headingPopoverId) + '" class="te-popover" popover="auto" data-te-popover="heading">' +
          '<button type="button" class="te-popover-item" data-te-heading="2"><span>H2 二级标题</span></button>' +
          '<button type="button" class="te-popover-item" data-te-heading="3"><span>H3 三级标题</span></button>' +
          '<button type="button" class="te-popover-item" data-te-heading="4"><span>H4 四级标题</span></button>' +
          '<button type="button" class="te-popover-item" data-te-heading="5"><span>H5 五级标题</span></button>' +
          '<button type="button" class="te-popover-item" data-te-heading="6"><span>H6 六级标题</span></button>' +
          '<div class="te-popover-hint">正文一级标题发布时自动降级为二级标题</div>' +
        '</div>' +
        '<div id="' + esc(morePopoverId) + '" class="te-popover" popover="auto" data-te-popover="more">' +
          '<button type="button" class="te-popover-item" data-te-more="details">' + ICONS.svg('folder-plus') + '<span>折叠面板</span></button>' +
          '<button type="button" class="te-popover-item" data-te-more="footnote">' + ICONS.svg('bookmark') + '<span>脚注引用</span></button>' +
          '<button type="button" class="te-popover-item" data-te-more="kbd">' + ICONS.svg('command') + '<span>快捷键标签</span></button>' +
          '<button type="button" class="te-popover-item" data-te-more="mark">' + ICONS.svg('highlighter') + '<span>高亮标记</span></button>' +
          '<button type="button" class="te-popover-item" data-te-more="datetime">' + ICONS.svg('calendar') + '<span>插入当前时间</span></button>' +
          '<button type="button" class="te-popover-item" data-te-more="export">' + ICONS.svg('download') + '<span>导出 .md 文件</span></button>' +
        '</div>' +
        '<div id="' + esc(owoPopoverId) + '" class="te-popover te-owo-popover" popover="auto" data-te-popover="owo">' +
          '<div class="te-owo-status">正在准备表情面板...</div>' +
        '</div>';
    }

    function buildFindbarHTML() {
      return '' +
        '<div class="te-findbar" hidden data-te-findbar>' +
          '<div class="te-findbar-row">' +
            '<input type="text" class="input" data-te-find-input placeholder="查找文本..." aria-label="查找文本">' +
            '<button type="button" class="te-tool-btn" data-te-find-case title="区分大小写" aria-label="区分大小写" aria-pressed="false">' + ICONS.svg('case-sensitive') + '</button>' +
            '<span class="te-find-count" data-te-find-count>0 / 0</span>' +
            '<button type="button" class="te-tool-btn" data-te-find-prev title="上一个匹配 (Shift+Enter)" aria-label="上一个匹配">' + ICONS.svg('arrow-up') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-find-next title="下一个匹配 (Enter)" aria-label="下一个匹配">' + ICONS.svg('arrow-down') + '</button>' +
            '<button type="button" class="te-tool-btn" data-te-find-close title="关闭查找条 (Esc)" aria-label="关闭查找条">' + ICONS.svg('x') + '</button>' +
          '</div>' +
          '<div class="te-findbar-row">' +
            '<input type="text" class="input" data-te-replace-input placeholder="替换为..." aria-label="替换为">' +
            '<button type="button" class="btn btn-sm" data-te-replace-one>' + ICONS.svg('replace') + '<span>替换</span></button>' +
            '<button type="button" class="btn btn-sm" data-te-replace-all><span>全部替换</span></button>' +
          '</div>' +
        '</div>';
    }

    mountEl.innerHTML = '' +
      '<div class="te-editor" data-te-root>' +
        buildToolbarHTML() +
        '<span class="sr-only" role="status" aria-live="polite" data-te-status></span>' +
        buildPopoversHTML() +
        buildFindbarHTML() +
        '<div class="te-upload-progress" data-te-upload-progress aria-hidden="true">' +
          '<progress class="z-progress te-upload-progress-bar" data-te-upload-bar max="100" value="0" aria-label="上传进度"></progress>' +
        '</div>' +
        '<div class="te-body mode-' + esc(state.mode) + '" data-te-body style="--te-split-left:' + state.splitRatio + '%;">' +
          '<div class="te-write-pane" data-te-write-pane>' +
            '<div class="te-gutter' + (state.lineNumbers ? '' : ' is-hidden') + '" data-te-gutter aria-hidden="true" style="padding:0;"><div class="te-gutter-track" data-te-gutter-track style="will-change:transform;"></div></div>' +
            '<textarea id="' + esc(textareaId) + '" class="te-textarea" spellcheck="false" placeholder="' + esc(opts.placeholder || '使用标准 GFM Markdown 写作，支持粘贴截图、拖拽文件上传与快捷键操作...') + '"></textarea>' +
            '<div class="te-drop-overlay" aria-hidden="true">' + ICONS.svg('upload') + '<span>松开鼠标上传并插入图片或文件</span></div>' +
          '</div>' +
          '<div class="te-resizer" data-te-resizer role="separator" aria-orientation="vertical" aria-label="拖动调整编辑与预览分栏比例" aria-valuemin="25" aria-valuemax="75" aria-valuenow="' + Math.round(state.splitRatio) + '" tabindex="0"></div>' +
          '<div class="te-preview-pane" data-te-preview-pane>' +
            '<div class="te-preview-content prose" data-te-preview-content></div>' +
          '</div>' +
        '</div>' +
        '<div class="te-statusbar" data-te-statusbar>' +
          '<div class="te-statusbar-left">' +
            '<span class="te-stat-item" data-te-stat-words>约 0 字 · 预计阅读 1 分钟</span>' +
            '<span class="te-stat-item" data-te-stat-chars>0 字符 · 1 行</span>' +
          '</div>' +
          '<div class="te-statusbar-right">' +
            '<span class="te-stat-item" data-te-stat-cursor>行 1, 列 1</span>' +
          '</div>' +
        '</div>' +
      '</div>';

    var editorEl = mountEl.querySelector('[data-te-root]');
    var toolbarEl = editorEl.querySelector('.te-toolbar');
    var statusEl = editorEl.querySelector('[data-te-status]');
    var headingPopover = editorEl.querySelector('[data-te-popover="heading"]');
    var morePopover = editorEl.querySelector('[data-te-popover="more"]');
    var owoPopover = editorEl.querySelector('[data-te-popover="owo"]');
    var headingTrigger = editorEl.querySelector('[data-te-popover-trigger="heading"]');
    var moreTrigger = editorEl.querySelector('[data-te-popover-trigger="more"]');
    var owoTrigger = editorEl.querySelector('[data-te-popover-trigger="owo"]');
    var findbarEl = editorEl.querySelector('[data-te-findbar]');
    var findInput = editorEl.querySelector('[data-te-find-input]');
    var replaceInput = editorEl.querySelector('[data-te-replace-input]');
    var findCaseBtn = editorEl.querySelector('[data-te-find-case]');
    var findCountEl = editorEl.querySelector('[data-te-find-count]');
    var uploadProgressEl = editorEl.querySelector('[data-te-upload-progress]');
    var uploadBarEl = editorEl.querySelector('[data-te-upload-bar]');
    var bodyEl = editorEl.querySelector('[data-te-body]');
    var writePaneEl = editorEl.querySelector('[data-te-write-pane]');
    var gutterEl = editorEl.querySelector('[data-te-gutter]');
    var gutterTrackEl = editorEl.querySelector('[data-te-gutter-track]');
    var textarea = document.getElementById(textareaId);
    var resizerEl = editorEl.querySelector('[data-te-resizer]');
    var previewPaneEl = editorEl.querySelector('[data-te-preview-pane]');
    var previewContentEl = editorEl.querySelector('[data-te-preview-content]');
    var statWordsEl = editorEl.querySelector('[data-te-stat-words]');
    var statCharsEl = editorEl.querySelector('[data-te-stat-chars]');
    var statCursorEl = editorEl.querySelector('[data-te-stat-cursor]');
    var undoBtn = editorEl.querySelector('[data-te-cmd="undo"]');
    var redoBtn = editorEl.querySelector('[data-te-cmd="redo"]');
    var findToggleBtn = editorEl.querySelector('[data-te-toggle="find"]');
    var lineNumToggleBtn = editorEl.querySelector('[data-te-toggle="line-numbers"]');
    var syncScrollToggleBtn = editorEl.querySelector('[data-te-toggle="sync-scroll"]');
    var fullscreenToggleBtn = editorEl.querySelector('[data-te-toggle="fullscreen"]');
    var fsDraftBtn = editorEl.querySelector('[data-te-fs-action="save-draft"]');
    var fsPublishBtn = editorEl.querySelector('[data-te-fs-action="publish"]');

    textarea.value = initialVal;

    // 隐藏镜像层，用于精确测量折行行高
    var mirrorEl = document.createElement('div');
    mirrorEl.className = 'te-gutter-mirror';
    mirrorEl.setAttribute('aria-hidden', 'true');
    mirrorEl.style.position = 'absolute';
    mirrorEl.style.top = '0';
    mirrorEl.style.left = '0';
    mirrorEl.style.visibility = 'hidden';
    mirrorEl.style.pointerEvents = 'none';
    mirrorEl.style.zIndex = '-1';
    mirrorEl.style.overflow = 'hidden';
    mirrorEl.style.whiteSpace = 'pre-wrap';
    mirrorEl.style.wordWrap = 'break-word';
    mirrorEl.style.overflowWrap = 'break-word';
    mirrorEl.style.boxSizing = 'border-box';
    mirrorEl.style.paddingTop = '0';
    mirrorEl.style.paddingBottom = '0';
    mirrorEl.style.borderTopWidth = '0';
    mirrorEl.style.borderBottomWidth = '0';
    mirrorEl.style.borderLeftWidth = '0';
    mirrorEl.style.borderRightWidth = '0';
    writePaneEl.appendChild(mirrorEl);

    function announce(msg) {
      if (!statusEl || state.destroyed) return;
      statusEl.textContent = '';
      window.requestAnimationFrame(function () {
        if (!state.destroyed && statusEl) {
          statusEl.textContent = msg;
        }
      });
    }

    function updateHistoryButtons() {
      var canUndo = historyIndex > 0;
      var canRedo = historyIndex < history.length - 1;
      undoBtn.setAttribute('aria-disabled', canUndo ? 'false' : 'true');
      redoBtn.setAttribute('aria-disabled', canRedo ? 'false' : 'true');
    }

    function syncPreEditSelection() {
      var cur = history[historyIndex];
      if (cur && cur.value === textarea.value) {
        cur.selStart = textarea.selectionStart;
        cur.selEnd = textarea.selectionEnd;
      }
    }

    function pushActionSnapshot(type) {
      var val = textarea.value;
      var cur = history[historyIndex];
      if (cur && cur.value === val) {
        cur.selStart = textarea.selectionStart;
        cur.selEnd = textarea.selectionEnd;
        updateHistoryButtons();
        return;
      }
      if (historyIndex < history.length - 1) {
        history.length = historyIndex + 1;
      }
      history.push({
        value: val,
        selStart: textarea.selectionStart,
        selEnd: textarea.selectionEnd
      });
      if (history.length > MAX_HISTORY) {
        history.shift();
      }
      historyIndex = history.length - 1;
      lastActionType = type || 'action';
      lastTypingTime = Date.now();
      updateHistoryButtons();
    }

    function recordTypingSnapshot(inputType) {
      var now = Date.now();
      var val = textarea.value;
      var cur = history[historyIndex];
      if (cur && cur.value === val) return;

      var nonMergeType = inputType === 'insertFromPaste' ||
        inputType === 'insertFromDrop' ||
        inputType === 'deleteByCut';

      if (historyIndex < history.length - 1) {
        history.length = historyIndex + 1;
      }

      var canMerge = !nonMergeType &&
        lastActionType === 'typing' &&
        (now - lastTypingTime) <= TYPING_MERGE_MS &&
        history.length > 0 &&
        Math.abs(val.length - cur.value.length) <= 8;

      if (canMerge) {
        history[historyIndex] = {
          value: val,
          selStart: textarea.selectionStart,
          selEnd: textarea.selectionEnd
        };
      } else {
        history.push({
          value: val,
          selStart: textarea.selectionStart,
          selEnd: textarea.selectionEnd
        });
        if (history.length > MAX_HISTORY) {
          history.shift();
        }
        historyIndex = history.length - 1;
      }
      lastActionType = nonMergeType ? 'action' : 'typing';
      lastTypingTime = now;
      updateHistoryButtons();
    }

    function emitChange() {
      if (typeof opts.onChange === 'function') {
        opts.onChange(textarea.value);
      }
    }

    function updateStats() {
      var val = textarea.value;
      var cursorPos = textarea.selectionStart || 0;
      var stats = getCursorStats(val, cursorPos);
      statCharsEl.textContent = stats.chars + ' 字符 · ' + stats.totalLines + ' 行';
      statCursorEl.textContent = '行 ' + stats.line + ', 列 ' + stats.col;
      statWordsEl.textContent = '约 ' + state.lastWordCount + ' 字 · 预计阅读 ' + state.lastReadingTime + ' 分钟';
    }

    function syncGutterScroll() {
      if (!gutterTrackEl) return;
      gutterTrackEl.style.transform = 'translate3d(0,' + (-textarea.scrollTop) + 'px,0)';
    }

    // 同步隐藏镜像样式并测量折行行高
    function measureGutterNow() {
      state.gutterRaf = null;
      if (state.destroyed || !state.lineNumbers || state.mode === 'preview') return;

      var width = textarea.clientWidth;
      if (width <= 0) return;

      var val = textarea.value;
      var lines = val.split('\n');
      var activeLine = countNewlinesBefore(val, textarea.selectionStart || 0);
      var cs = window.getComputedStyle(textarea);

      gutterTrackEl.style.paddingTop = cs.paddingTop;
      gutterTrackEl.style.paddingBottom = cs.paddingBottom;
      gutterTrackEl.style.lineHeight = cs.lineHeight;

      var cacheKey = width + '|' + cs.fontSize + '|' + cs.lineHeight + '|' + val;
      var needsRemeasure = cacheKey !== state.lastGutterKey;

      if (needsRemeasure) {
        state.lastGutterKey = cacheKey;
        var lineCount = lines.length;

        if (lineCount > GUTTER_DEGRADE_LINES) {
          var singleH = parseFloat(cs.lineHeight);
          if (!isFinite(singleH) || singleH <= 0) {
            singleH = (parseFloat(cs.fontSize) || 14) * 1.75;
          }
          var uniformStr = singleH.toFixed(2) + 'px';
          var lhStyle = 'height:' + uniformStr + ';line-height:' + uniformStr + ';';
          var htmlParts = new Array(lineCount);
          for (var u = 0; u < lineCount; u++) {
            htmlParts[u] = '<div class="te-gutter-line' + (u === activeLine ? ' is-active' : '') +
              '" style="' + lhStyle + '">' + (u + 1) + '</div>';
          }
          gutterTrackEl.innerHTML = htmlParts.join('');
          state.lastLineHeights = null;
        } else {
          mirrorEl.style.fontFamily = cs.fontFamily;
          mirrorEl.style.fontSize = cs.fontSize;
          mirrorEl.style.fontWeight = cs.fontWeight;
          mirrorEl.style.fontStyle = cs.fontStyle;
          mirrorEl.style.letterSpacing = cs.letterSpacing;
          mirrorEl.style.lineHeight = cs.lineHeight;
          mirrorEl.style.tabSize = cs.tabSize || '4';
          mirrorEl.style.paddingLeft = cs.paddingLeft;
          mirrorEl.style.paddingRight = cs.paddingRight;
          mirrorEl.style.width = width + 'px';

          var frag = document.createDocumentFragment();
          for (var i = 0; i < lineCount; i++) {
            var mLine = document.createElement('div');
            mLine.textContent = lines[i] || '\u200b';
            frag.appendChild(mLine);
          }
          mirrorEl.innerHTML = '';
          mirrorEl.appendChild(frag);

          var heights = new Array(lineCount);
          var children = mirrorEl.children;
          for (var j = 0; j < lineCount; j++) {
            heights[j] = children[j].getBoundingClientRect().height;
          }
          state.lastLineHeights = heights;

          var gutterFrag = document.createDocumentFragment();
          for (var k = 0; k < lineCount; k++) {
            var gLine = document.createElement('div');
            gLine.className = k === activeLine ? 'te-gutter-line is-active' : 'te-gutter-line';
            gLine.style.height = heights[k].toFixed(2) + 'px';
            gLine.style.lineHeight = cs.lineHeight;
            gLine.textContent = String(k + 1);
            gutterFrag.appendChild(gLine);
          }
          gutterTrackEl.innerHTML = '';
          gutterTrackEl.appendChild(gutterFrag);
        }
      } else {
        var prevActive = gutterTrackEl.querySelector('.te-gutter-line.is-active');
        if (prevActive) prevActive.classList.remove('is-active');
        var nextActive = gutterTrackEl.children[activeLine];
        if (nextActive) nextActive.classList.add('is-active');
      }

      syncGutterScroll();
    }

    function scheduleGutterUpdate() {
      if (state.destroyed || !state.lineNumbers || state.mode === 'preview') return;
      if (state.gutterRaf !== null) return;
      state.gutterRaf = window.requestAnimationFrame(measureGutterNow);
    }

    function bindPreviewCodeCopy() {
      var btns = previewContentEl.querySelectorAll('.code-copy');
      for (var i = 0; i < btns.length; i++) {
        (function (btn) {
          var timer = null;
          btn.addEventListener('click', function () {
            var block = btn.closest('.code-block') || btn.closest('pre');
            var codeEl = block ? (block.querySelector('pre code') || block.querySelector('code') || block.querySelector('pre')) : null;
            var codeText = codeEl ? codeEl.textContent : '';
            API.copyText(codeText, '代码已复制');
            btn.classList.add('is-copied');
            btn.textContent = '已复制';
            clearTimeout(timer);
            timer = setTimeout(function () {
              if (state.destroyed) return;
              btn.classList.remove('is-copied');
              btn.textContent = btn.getAttribute('data-copy-label') || '复制';
            }, 1800);
          });
        })(btns[i]);
      }
    }

    function renderSafePreviewHTML(container, rawHTML) {
      if (!container) return;
      if (!rawHTML) {
        container.textContent = '';
        return;
      }
      if (typeof DOMParser === 'undefined') {
        container.textContent = String(rawHTML);
        return;
      }
      var doc = new DOMParser().parseFromString(String(rawHTML), 'text/html');
      if (!doc || !doc.body) {
        container.textContent = String(rawHTML);
        return;
      }
      doc.body.querySelectorAll('script,iframe,object,embed,form,style,base,meta,link,svg,math').forEach(function (el) {
        el.remove();
      });
      var idPrefix = 'zblog-md-preview-';
      var uriAttrs = { href: true, src: true, 'xlink:href': true, formaction: true, action: true, poster: true };
      doc.body.querySelectorAll('*').forEach(function (el) {
        if (el.attributes) {
          for (var i = el.attributes.length - 1; i >= 0; i--) {
            var attrName = el.attributes[i].name.toLowerCase();
            if (attrName.indexOf('on') === 0 || attrName === 'name') {
              el.removeAttribute(el.attributes[i].name);
              continue;
            }
            if (uriAttrs[attrName]) {
              var cleanedVal = String(el.attributes[i].value || '').replace(/[\u0000-\u0020]+/g, '').toLowerCase();
              if (cleanedVal.indexOf('javascript:') === 0 || cleanedVal.indexOf('vbscript:') === 0 || cleanedVal.indexOf('data:') === 0) {
                el.removeAttribute(el.attributes[i].name);
              }
            }
          }
        }
        var oldID = el.getAttribute('id');
        if (oldID) {
          el.setAttribute('id', idPrefix + oldID);
        }
        if (el.tagName === 'A') {
          var href = el.getAttribute('href') || '';
          if (href.length > 1 && href.charAt(0) === '#') {
            el.setAttribute('href', '#' + idPrefix + href.slice(1));
          }
        }
      });
      var frag = document.createDocumentFragment();
      while (doc.body.firstChild) {
        frag.appendChild(document.importNode(doc.body.firstChild, true));
        doc.body.removeChild(doc.body.firstChild);
      }
      container.replaceChildren(frag);
    }

    async function triggerPreviewNow() {
      if (state.destroyed) return;
      clearTimeout(state.previewTimer);
      state.previewTimer = null;

      if (state.previewAbort) {
        state.previewAbort.abort();
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      state.previewAbort = controller;
      var mySeq = ++state.previewReqSeq;

      try {
        var res = await API.post(
          '/api/markdown/preview',
          { content_md: textarea.value },
          controller ? { signal: controller.signal } : undefined
        );
        if (state.destroyed || mySeq !== state.previewReqSeq) return;

        state.lastWordCount = Number(res.word_count || 0);
        state.lastReadingTime = Math.max(1, Number(res.reading_time || 1));
        updateStats();

        if (res.html) {
          renderSafePreviewHTML(previewContentEl, res.html);
          bindPreviewCodeCopy();
        } else {
          previewContentEl.innerHTML = '<p style="color:var(--text-muted);">预览区将在此实时渲染正文内容...</p>';
        }

        if (typeof opts.onPreviewRendered === 'function') {
          opts.onPreviewRendered(res);
        }
      } catch (err) {
        if (err && err.name === 'AbortError') return;
        if (state.destroyed || mySeq !== state.previewReqSeq) return;
        previewContentEl.innerHTML = '<p style="color:var(--color-danger);">预览渲染失败：' + esc(err && err.message ? err.message : '未知错误') + '</p>';
      }
    }

    function schedulePreview() {
      clearTimeout(state.previewTimer);
      state.previewTimer = setTimeout(triggerPreviewNow, PREVIEW_DEBOUNCE_MS);
    }

    function onContentMutated(skipPreview) {
      updateStats();
      scheduleGutterUpdate();
      if (!findbarEl.hidden) {
        updateFindMatches(false);
      }
      emitChange();
      if (!skipPreview) {
        schedulePreview();
      }
    }

    function applyHistorySnapshot(snap) {
      textarea.value = snap.value;
      textarea.focus();
      textarea.setSelectionRange(snap.selStart, snap.selEnd);
      lastActionType = 'action';
      updateHistoryButtons();
      onContentMutated(false);
    }

    function undo() {
      if (historyIndex <= 0) return;
      historyIndex--;
      applyHistorySnapshot(history[historyIndex]);
      announce('已撤销');
    }

    function redo() {
      if (historyIndex >= history.length - 1) return;
      historyIndex++;
      applyHistorySnapshot(history[historyIndex]);
      announce('已重做');
    }

    function replaceTextareaRange(start, end, replacement, selStart, selEnd) {
      syncPreEditSelection();
      var val = textarea.value;
      textarea.value = val.slice(0, start) + replacement + val.slice(end);
      textarea.focus();
      var s1 = typeof selStart === 'number' ? selStart : start + replacement.length;
      var s2 = typeof selEnd === 'number' ? selEnd : s1;
      textarea.setSelectionRange(s1, s2);
      pushActionSnapshot('action');
      onContentMutated(false);
    }

    // 智能行内格式切换（加粗/斜体/删除线/行内代码/对称或成对标签）
    function toggleInlineWrap(openMarker, placeholder, closeMarker) {
      syncPreEditSelection();
      var endMarker = closeMarker || openMarker;
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var val = textarea.value;
      var oLen = openMarker.length;
      var cLen = endMarker.length;
      var selected = val.slice(start, end);

      function hasOuterMarker() {
        if (start < oLen || val.length - end < cLen) return false;
        if (val.slice(start - oLen, start) !== openMarker) return false;
        if (val.slice(end, end + cLen) !== endMarker) return false;
        if (openMarker === '*' && endMarker === '*') {
          var leftStars = 0;
          while (val.charAt(start - 1 - leftStars) === '*') leftStars++;
          var rightStars = 0;
          while (val.charAt(end + rightStars) === '*') rightStars++;
          if (leftStars % 2 === 0 || rightStars % 2 === 0) return false;
        }
        return true;
      }

      function hasInnerMarker() {
        if (selected.length < oLen + cLen) return false;
        if (selected.slice(0, oLen) !== openMarker || selected.slice(-cLen) !== endMarker) return false;
        if (openMarker === '*' && endMarker === '*' && selected.slice(0, 2) === '**' && selected.slice(-2) === '**' && selected.slice(0, 3) !== '***') {
          return false;
        }
        return true;
      }

      if (start !== end && hasInnerMarker()) {
        var unwrapped = selected.slice(oLen, selected.length - cLen);
        replaceTextareaRange(start, end, unwrapped, start, start + unwrapped.length);
        return;
      }
      if (hasOuterMarker()) {
        var nextVal = val.slice(0, start - oLen) + selected + val.slice(end + cLen);
        syncPreEditSelection();
        textarea.value = nextVal;
        textarea.focus();
        textarea.setSelectionRange(start - oLen, end - oLen);
        pushActionSnapshot('action');
        onContentMutated(false);
        return;
      }
      if (start === end) {
        replaceTextareaRange(
          start,
          end,
          openMarker + placeholder + endMarker,
          start + oLen,
          start + oLen + placeholder.length
        );
        return;
      }
      replaceTextareaRange(
        start,
        end,
        openMarker + selected + endMarker,
        start + oLen,
        end + oLen
      );
    }

    function applyHeading(level) {
      var val = textarea.value;
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var bounds = getLineBounds(val, start, end);
      var line = val.slice(bounds.start, bounds.end);
      var prefix = new Array(level + 1).join('#') + ' ';
      var stripped = line.replace(/^\s*#{1,6}\s*/, '');

      if (line.trim() === '') {
        var placeholder = level + '级标题';
        replaceTextareaRange(
          bounds.start,
          bounds.end,
          prefix + placeholder,
          bounds.start + prefix.length,
          bounds.start + prefix.length + placeholder.length
        );
        return;
      }

      var replacement = line.indexOf(prefix) === 0 ? stripped : (prefix + stripped);
      replaceTextareaRange(
        bounds.start,
        bounds.end,
        replacement,
        bounds.start + replacement.length,
        bounds.start + replacement.length
      );
    }

    function toggleBlockPrefix(kind) {
      var val = textarea.value;
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var bounds = getLineBounds(val, start, end);
      var block = val.slice(bounds.start, bounds.end);
      var lines = block.split('\n');

      if (lines.length === 1 && lines[0].trim() === '') {
        var singlePrefix = kind === 'quote' ? '> ' : (kind === 'ul' ? '- ' : (kind === 'ol' ? '1. ' : '- [ ] '));
        var ph = kind === 'quote' ? '引用内容' : (kind === 'task' ? '待办事项' : '列表项');
        replaceTextareaRange(
          bounds.start,
          bounds.end,
          singlePrefix + ph,
          bounds.start + singlePrefix.length,
          bounds.start + singlePrefix.length + ph.length
        );
        return;
      }

      var checkRe;
      if (kind === 'quote') checkRe = /^\s*>\s?/;
      else if (kind === 'task') checkRe = /^\s*[-*+]\s+\[[ xX]\]\s/;
      else if (kind === 'ul') checkRe = /^\s*[-*+]\s(?!\[[ xX]\]\s)/;
      else checkRe = /^\s*\d+\.\s/;

      var nonEmpty = lines.filter(function (l) { return l.trim() !== ''; });
      var allMatch = nonEmpty.length > 0 && nonEmpty.every(function (l) { return checkRe.test(l); });

      var nextLines = lines.map(function (line, idx) {
        if (allMatch) {
          return line.replace(checkRe, '');
        }
        var indentMatch = line.match(/^(\s*)(.*)$/);
        var indent = indentMatch ? indentMatch[1] : '';
        var rest = indentMatch ? indentMatch[2] : line;
        if (kind === 'quote') {
          return indent + '> ' + rest;
        }
        rest = rest.replace(/^(?:[-*+]\s+\[[ xX]\]\s+|[-*+]\s+|\d+\.\s+)/, '');
        if (kind === 'ul') return indent + '- ' + rest;
        if (kind === 'ol') return indent + (idx + 1) + '. ' + rest;
        return indent + '- [ ] ' + rest;
      });

      var nextBlock = nextLines.join('\n');
      replaceTextareaRange(bounds.start, bounds.end, nextBlock, bounds.start, bounds.start + nextBlock.length);
    }

    function insertHorizontalRule() {
      var val = textarea.value;
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var prefix = start > 0 && val.charAt(start - 1) !== '\n' ? '\n\n' : (start > 1 && val.charAt(start - 2) !== '\n' ? '\n' : '');
      var snippet = prefix + '---\n\n';
      replaceTextareaRange(start, end, snippet, start + snippet.length, start + snippet.length);
    }

    function insertFootnote() {
      var val = textarea.value;
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var maxNum = 0;
      var re = /\[\^(\d+)\]/g;
      var m;
      while ((m = re.exec(val)) !== null) {
        var n = parseInt(m[1], 10);
        if (n > maxNum) maxNum = n;
      }
      var nextNum = maxNum + 1;
      var ref = '[^' + nextNum + ']';
      var noteDef = '\n\n[^' + nextNum + ']: 脚注说明';

      syncPreEditSelection();
      var updated = val.slice(0, start) + ref + val.slice(end);
      if (updated.slice(-1) !== '\n') {
        updated += noteDef;
      } else {
        updated += '\n[^' + nextNum + ']: 脚注说明';
      }
      textarea.value = updated;
      textarea.focus();
      textarea.setSelectionRange(start + ref.length, start + ref.length);
      pushActionSnapshot('action');
      onContentMutated(false);
    }

    function exportMarkdownFile() {
      var rawTitle = typeof opts.getDownloadTitle === 'function' ? opts.getDownloadTitle() : '';
      var filename = sanitizeFilename(rawTitle) + '.md';
      var blob = new Blob([textarea.value], { type: 'text/markdown;charset=utf-8' });
      var url = URL.createObjectURL(blob);
      var a = document.createElement('a');
      a.href = url;
      a.download = filename;
      a.style.display = 'none';
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(function () {
        URL.revokeObjectURL(url);
      }, 1000);
      API.toast('已导出 ' + filename, 'success');
      announce('已导出 Markdown 文件');
    }

    // 结构化弹窗：插入链接
    function openLinkModal() {
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var selected = textarea.value.slice(start, end).replace(/\r?\n/g, ' ').trim();

      var overlay = API.openModal({
        title: '插入链接',
        body:
          '<div class="form-group">' +
            '<label class="form-label" for="te-modal-link-text">链接文本</label>' +
            '<input type="text" id="te-modal-link-text" class="input" placeholder="显示文本" value="' + esc(selected) + '">' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="te-modal-link-url">链接地址</label>' +
            '<input type="url" id="te-modal-link-url" class="input" placeholder="https://example.com" value="https://">' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="te-modal-link-title">悬停提示（可选）</label>' +
            '<input type="text" id="te-modal-link-title" class="input" placeholder="链接 title 说明">' +
          '</div>',
        footer:
          '<button type="button" class="btn" data-modal-close>取消</button>' +
          '<button type="button" class="btn btn-primary" id="te-modal-link-ok">插入链接</button>',
        onClose: function () {
          textarea.focus();
        }
      });
      if (!overlay) return;

      var textInput = overlay.querySelector('#te-modal-link-text');
      var urlInput = overlay.querySelector('#te-modal-link-url');
      var titleInput = overlay.querySelector('#te-modal-link-title');
      var okBtn = overlay.querySelector('#te-modal-link-ok');

      function submitLink() {
        var urlVal = urlInput.value.trim();
        if (!urlVal || urlVal === 'https://' || urlVal === 'http://') {
          API.toast('请输入有效的链接地址', 'warning');
          urlInput.focus();
          return;
        }
        var labelVal = textInput.value.trim() || urlVal;
        var titleVal = titleInput.value.trim().replace(/"/g, '\\"');
        var md = titleVal
          ? '[' + labelVal + '](' + urlVal + ' "' + titleVal + '")'
          : '[' + labelVal + '](' + urlVal + ')';
        API.closeModal();
        replaceTextareaRange(start, end, md, start + md.length, start + md.length);
      }

      okBtn.addEventListener('click', submitLink);
      [textInput, urlInput, titleInput].forEach(function (inp) {
        inp.addEventListener('keydown', function (e) {
          if (isIMEEvent(e)) return;
          if (e.key === 'Enter') {
            e.preventDefault();
            submitLink();
          }
        });
      });

      if (selected) {
        urlInput.focus();
        urlInput.setSelectionRange(urlInput.value.length, urlInput.value.length);
      } else {
        textInput.focus();
      }
    }

    // 结构化弹窗：插入图片（3 模式切换）
    function openImageModal() {
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var activeTab = 'library';
      var page = 1;
      var loadSeq = 0;

      var pickerHintHTML = typeof opts.onOpenMediaPicker === 'function'
        ? '<div style="display:flex;justify-content:flex-end;margin-bottom:10px;">' +
            '<button type="button" class="btn btn-sm btn-ghost" data-te-open-ext-picker>' + ICONS.svg('image') + '<span>打开经典媒体库弹窗</span></button>' +
          '</div>'
        : '';

      var overlay = API.openModal({
        title: '插入图片',
        large: true,
        body:
          '<div class="tabs" role="tablist" aria-label="图片来源切换" style="margin-bottom:14px;">' +
            '<button type="button" class="tab-btn active" role="tab" aria-selected="true" data-img-tab="library">从媒体库选择</button>' +
            '<button type="button" class="tab-btn" role="tab" aria-selected="false" data-img-tab="upload">本地直传</button>' +
            '<button type="button" class="tab-btn" role="tab" aria-selected="false" data-img-tab="url">填写外链</button>' +
          '</div>' +
          '<div data-img-panel="library">' +
            pickerHintHTML +
            '<div data-img-grid class="media-grid"><div class="boot-loading" style="min-height:140px;grid-column:1/-1;"><span class="spinner"></span><span>加载媒体库...</span></div></div>' +
            '<div data-img-pager style="display:flex;justify-content:flex-end;gap:8px;margin-top:14px;"></div>' +
          '</div>' +
          '<div data-img-panel="upload" hidden>' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-img-upload-alt">图片说明（alt，可选）</label>' +
              '<input type="text" id="te-img-upload-alt" class="input" placeholder="简述图片内容，便于无障碍与 SEO">' +
            '</div>' +
            '<div class="upload-dropzone" data-img-dropzone>' +
              '<p style="margin:0 0 10px;color:var(--text-primary);font-weight:500;">拖拽图片到此处或点击下方按钮选择文件</p>' +
              '<label class="btn btn-primary">' + ICONS.svg('upload') + '<span>选择图片并上传</span>' +
                '<input type="file" id="te-img-upload-file" accept="image/jpeg,image/png,image/webp,image/gif" hidden>' +
              '</label>' +
              '<div class="form-hint">支持 JPEG / PNG / WebP / GIF 格式（单文件上限 ' + API.getMaxUploadMB() + ' MB）</div>' +
            '</div>' +
            '<div class="upload-progress-box" data-img-progress-box hidden>' +
              '<div class="upload-progress-head">' +
                '<span class="upload-progress-name" data-img-progress-name>准备上传...</span>' +
                '<span class="upload-progress-stats" data-img-progress-pct>0%</span>' +
              '</div>' +
              '<progress class="z-progress" data-img-progress-bar max="100" value="0" aria-label="图片上传进度"></progress>' +
            '</div>' +
          '</div>' +
          '<div data-img-panel="url" hidden>' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-img-ext-url">图片地址</label>' +
              '<input type="url" id="te-img-ext-url" class="input" placeholder="https://example.com/image.webp 或 /uploads/...">' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-img-ext-alt">替代文本（alt）</label>' +
              '<input type="text" id="te-img-ext-alt" class="input" placeholder="简述图片内容">' +
            '</div>' +
            '<div style="display:flex;justify-content:flex-end;gap:8px;margin-top:16px;">' +
              '<button type="button" class="btn" data-modal-close>取消</button>' +
              '<button type="button" class="btn btn-primary" id="te-img-ext-ok">插入图片</button>' +
            '</div>' +
          '</div>',
        onClose: function () {
          textarea.focus();
        }
      });
      if (!overlay) return;

      var tabBtns = overlay.querySelectorAll('[data-img-tab]');
      var panels = overlay.querySelectorAll('[data-img-panel]');
      var gridEl = overlay.querySelector('[data-img-grid]');
      var pagerEl = overlay.querySelector('[data-img-pager]');
      var uploadAltInput = overlay.querySelector('#te-img-upload-alt');
      var uploadFileInput = overlay.querySelector('#te-img-upload-file');
      var uploadDropzone = overlay.querySelector('[data-img-dropzone]');
      var imgProgressBox = overlay.querySelector('[data-img-progress-box]');
      var imgProgressName = overlay.querySelector('[data-img-progress-name]');
      var imgProgressPct = overlay.querySelector('[data-img-progress-pct]');
      var imgProgressBar = overlay.querySelector('[data-img-progress-bar]');
      var extUrlInput = overlay.querySelector('#te-img-ext-url');
      var extAltInput = overlay.querySelector('#te-img-ext-alt');
      var extOkBtn = overlay.querySelector('#te-img-ext-ok');
      var extPickerBtn = overlay.querySelector('[data-te-open-ext-picker]');

      function finishWithMedia(media) {
        API.closeModal();
        textarea.focus();
        textarea.setSelectionRange(start, end);
        controller.insertImage(media);
      }

      if (extPickerBtn && typeof opts.onOpenMediaPicker === 'function') {
        extPickerBtn.addEventListener('click', function () {
          API.closeModal();
          opts.onOpenMediaPicker(function (m) {
            textarea.focus();
            textarea.setSelectionRange(start, end);
            controller.insertImage(m);
          });
        });
      }

      async function loadMediaPage() {
        var seq = ++loadSeq;
        API.setContainerLoading(gridEl, true, '加载媒体库...');
        try {
          var res = await API.get('/api/media?type=image&page=' + page + '&page_size=12');
          if (seq !== loadSeq || !document.body.contains(gridEl)) return;
          API.setContainerLoading(gridEl, false);
          var items = res.items || [];
          if (items.length === 0) {
            gridEl.innerHTML = '<div class="empty-state" style="grid-column:1/-1;">' + ICONS.svg('image', 'icon-xl') + '<div class="empty-state-title">暂无图片资源</div><div>可切换至「本地直传」上传图片</div></div>';
            API.animateEnter(gridEl);
            pagerEl.innerHTML = '';
            return;
          }
          gridEl.innerHTML = items.map(function (m) {
            return '<div class="media-card" style="cursor:pointer;" data-te-pick-media="' + m.id + '">' +
              API.renderMediaThumbHTML(m, 'card') +
              '<div class="media-body">' +
                '<div class="media-name" title="' + esc(m.filename) + '">' + esc(m.filename) + '</div>' +
                '<div class="media-meta">' + esc(API.formatMediaMeta(m)) + '</div>' +
              '</div>' +
            '</div>';
          }).join('');
          API.animateEnter(gridEl);

          var cards = gridEl.querySelectorAll('[data-te-pick-media]');
          for (var i = 0; i < cards.length; i++) {
            (function (card) {
              card.addEventListener('click', function () {
                var id = Number(card.getAttribute('data-te-pick-media'));
                var found = items.find(function (x) { return x.id === id; });
                if (found) finishWithMedia(found);
              });
            })(cards[i]);
          }

          var totalPages = Math.max(1, res.total_pages || 1);
          pagerEl.innerHTML =
            '<button type="button" class="btn btn-sm" data-te-mp-prev' + (page <= 1 ? ' disabled' : '') + '>上一页</button>' +
            '<span style="align-self:center;font-size:12px;color:var(--text-muted);">第 ' + page + ' / ' + totalPages + ' 页</span>' +
            '<button type="button" class="btn btn-sm" data-te-mp-next' + (page >= totalPages ? ' disabled' : '') + '>下一页</button>';

          var prevBtn = pagerEl.querySelector('[data-te-mp-prev]');
          var nextBtn = pagerEl.querySelector('[data-te-mp-next]');
          if (prevBtn) prevBtn.addEventListener('click', function () { if (page > 1) { page--; loadMediaPage(); } });
          if (nextBtn) nextBtn.addEventListener('click', function () { if (page < totalPages) { page++; loadMediaPage(); } });
        } catch (err) {
          if (seq !== loadSeq || !document.body.contains(gridEl)) return;
          API.setContainerLoading(gridEl, false);
          gridEl.innerHTML = '<div class="empty-state" style="grid-column:1/-1;">加载失败：' + esc(err.message) + '</div>';
        }
      }

      async function handleModalUpload(file) {
        if (!file || !file.type || !file.type.startsWith('image/')) {
          API.toast('仅支持上传 JPEG/PNG/WebP/GIF 图片', 'warning');
          return;
        }
        imgProgressBox.hidden = false;
        imgProgressName.textContent = file.name;
        imgProgressPct.textContent = '0%';
        imgProgressBar.max = 100;
        imgProgressBar.value = 0;
        try {
          var media = await API.uploadMediaFile(file, uploadAltInput.value.trim(), function (p) {
            if (!document.body.contains(imgProgressBox)) return;
            if (p.processing) {
              imgProgressBar.removeAttribute('value');
              imgProgressPct.textContent = '服务端处理中...';
            } else if (p.determinate) {
              imgProgressBar.max = 100;
              imgProgressBar.value = p.percent;
              imgProgressPct.textContent = p.percent + '%';
            } else {
              imgProgressBar.removeAttribute('value');
              imgProgressPct.textContent = API.formatBytes(p.loaded);
            }
          });
          if (typeof opts.onMediaUploaded === 'function') {
            opts.onMediaUploaded(media);
          }
          API.toast('上传成功', 'success');
          finishWithMedia(media);
        } catch (err) {
          imgProgressBox.hidden = true;
          API.toast(err.message || '上传失败', 'error');
        }
      }

      tabBtns.forEach(function (btn) {
        btn.addEventListener('click', function () {
          activeTab = btn.getAttribute('data-img-tab');
          tabBtns.forEach(function (b) {
            var sel = b === btn;
            b.classList.toggle('active', sel);
            b.setAttribute('aria-selected', sel ? 'true' : 'false');
          });
          panels.forEach(function (p) {
            p.hidden = p.getAttribute('data-img-panel') !== activeTab;
          });
          if (activeTab === 'url') {
            extUrlInput.focus();
          }
        });
      });

      uploadFileInput.addEventListener('change', function () {
        var f = uploadFileInput.files && uploadFileInput.files[0];
        uploadFileInput.value = '';
        if (f) handleModalUpload(f);
      });

      uploadDropzone.addEventListener('dragover', function (e) {
        e.preventDefault();
        uploadDropzone.classList.add('drag-over');
      });
      uploadDropzone.addEventListener('dragleave', function () {
        uploadDropzone.classList.remove('drag-over');
      });
      uploadDropzone.addEventListener('drop', function (e) {
        e.preventDefault();
        uploadDropzone.classList.remove('drag-over');
        var f = e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files[0];
        if (f) handleModalUpload(f);
      });

      function submitExtUrl() {
        var u = extUrlInput.value.trim();
        if (!u) {
          API.toast('请输入图片地址', 'warning');
          extUrlInput.focus();
          return;
        }
        finishWithMedia({ url: u, alt_text: extAltInput.value.trim() });
      }

      extOkBtn.addEventListener('click', submitExtUrl);
      [extUrlInput, extAltInput].forEach(function (inp) {
        inp.addEventListener('keydown', function (e) {
          if (isIMEEvent(e)) return;
          if (e.key === 'Enter') {
            e.preventDefault();
            submitExtUrl();
          }
        });
      });

      loadMediaPage();
    }

    // 结构化弹窗：插入视频（从视频库选择 / 上传视频 / 填写外链）
    function openVideoModal() {
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var activeTab = 'library';
      var page = 1;
      var filterQuery = '';
      var uploading = false;
      var loadSeq = 0;

      var overlay = API.openModal({
        title: '插入视频',
        large: true,
        body:
          '<div class="tabs" role="tablist" aria-label="视频来源切换" style="margin-bottom:14px;">' +
            '<button type="button" class="tab-btn active" role="tab" aria-selected="true" data-vid-tab="library">从视频库选择</button>' +
            '<button type="button" class="tab-btn" role="tab" aria-selected="false" data-vid-tab="upload">本地直传</button>' +
            '<button type="button" class="tab-btn" role="tab" aria-selected="false" data-vid-tab="url">填写外链</button>' +
          '</div>' +
          '<div data-vid-panel="library">' +
            '<div class="media-filter-bar">' +
              '<input type="search" id="te-vid-search" class="input media-search-input" placeholder="按视频文件名搜索...">' +
            '</div>' +
            '<div data-vid-grid class="media-grid"><div class="boot-loading" style="min-height:140px;grid-column:1/-1;"><span class="spinner"></span><span>加载视频库...</span></div></div>' +
            '<div data-vid-pager style="display:flex;justify-content:flex-end;gap:8px;margin-top:14px;"></div>' +
          '</div>' +
          '<div data-vid-panel="upload" hidden>' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-vid-upload-alt">视频备注或标题（可选）</label>' +
              '<input type="text" id="te-vid-upload-alt" class="input" placeholder="例如：产品功能演示视频">' +
            '</div>' +
            '<div class="upload-dropzone" data-vid-dropzone>' +
              '<p style="margin:0 0 10px;color:var(--text-primary);font-weight:500;">拖拽视频文件到此处或点击下方按钮上传并插入正文</p>' +
              '<label class="btn btn-primary">' + ICONS.svg('upload') + '<span>选择视频并上传</span>' +
                '<input type="file" id="te-vid-upload-file" accept="video/mp4,video/webm,video/ogg,video/quicktime,video/x-m4v,.mp4,.webm,.ogv,.mov,.m4v" hidden>' +
              '</label>' +
              '<div class="form-hint">支持 MP4 / WebM / OGV / MOV / M4V 格式（单文件上限 ' + API.getMaxUploadMB() + ' MB），上传后自动生成原生 &lt;video&gt; 播放器标签</div>' +
            '</div>' +
            '<div class="upload-progress-box" data-vid-progress-box hidden>' +
              '<div class="upload-progress-head">' +
                '<span class="upload-progress-name" data-vid-progress-name>准备上传...</span>' +
                '<span class="upload-progress-stats" data-vid-progress-stats>0%</span>' +
              '</div>' +
              '<progress class="z-progress" data-vid-progress-bar max="100" value="0" aria-label="视频上传进度"></progress>' +
            '</div>' +
          '</div>' +
          '<div data-vid-panel="url" hidden>' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-vid-ext-url">视频地址 *</label>' +
              '<input type="url" id="te-vid-ext-url" class="input" placeholder="https://cdn.example.com/demo.mp4 或 /uploads/...">' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-vid-ext-poster">封面图地址（poster，可选）</label>' +
              '<input type="url" id="te-vid-ext-poster" class="input" placeholder="https://cdn.example.com/poster.jpg 或 /uploads/...">' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-vid-ext-title">视频标题说明（title，可选）</label>' +
              '<input type="text" id="te-vid-ext-title" class="input" placeholder="用于悬停提示与无障碍说明">' +
            '</div>' +
            '<div class="te-video-flags-row">' +
              '<label class="te-video-check"><input type="checkbox" id="te-vid-ext-muted"><span>默认静音（muted）</span></label>' +
              '<label class="te-video-check"><input type="checkbox" id="te-vid-ext-loop"><span>循环播放（loop）</span></label>' +
            '</div>' +
            '<div class="form-hint" style="margin-bottom:14px;">插入原生响应式 &lt;video controls preload=&quot;metadata&quot; playsinline&gt; 标签（仅支持 http(s):// 或站内 / 开头地址）。</div>' +
            '<div style="display:flex;justify-content:flex-end;gap:8px;margin-top:16px;">' +
              '<button type="button" class="btn" data-modal-close>取消</button>' +
              '<button type="button" class="btn btn-primary" id="te-vid-ext-ok">' + ICONS.svg('video') + '<span>插入视频</span></button>' +
            '</div>' +
          '</div>',
        onClose: function () {
          textarea.focus();
        }
      });
      if (!overlay) return;

      var tabBtns = overlay.querySelectorAll('[data-vid-tab]');
      var panels = overlay.querySelectorAll('[data-vid-panel]');
      var searchInput = overlay.querySelector('#te-vid-search');
      var gridEl = overlay.querySelector('[data-vid-grid]');
      var pagerEl = overlay.querySelector('[data-vid-pager]');
      var uploadAltInput = overlay.querySelector('#te-vid-upload-alt');
      var uploadFileInput = overlay.querySelector('#te-vid-upload-file');
      var uploadDropzone = overlay.querySelector('[data-vid-dropzone]');
      var progressBox = overlay.querySelector('[data-vid-progress-box]');
      var progressName = overlay.querySelector('[data-vid-progress-name]');
      var progressStats = overlay.querySelector('[data-vid-progress-stats]');
      var progressBar = overlay.querySelector('[data-vid-progress-bar]');
      var extUrlInput = overlay.querySelector('#te-vid-ext-url');
      var extPosterInput = overlay.querySelector('#te-vid-ext-poster');
      var extTitleInput = overlay.querySelector('#te-vid-ext-title');
      var extMutedInput = overlay.querySelector('#te-vid-ext-muted');
      var extLoopInput = overlay.querySelector('#te-vid-ext-loop');
      var extOkBtn = overlay.querySelector('#te-vid-ext-ok');

      function finishWithVideo(videoOpts) {
        API.closeModal();
        textarea.focus();
        textarea.setSelectionRange(start, end);
        controller.insertVideo(videoOpts);
      }

      async function loadVideoPage() {
        var seq = ++loadSeq;
        API.setContainerLoading(gridEl, true, '加载视频库...');
        try {
          var qs = '/api/media?type=video&page=' + page + '&page_size=12';
          if (filterQuery) qs += '&q=' + encodeURIComponent(filterQuery);
          var res = await API.get(qs);
          if (seq !== loadSeq || !document.body.contains(gridEl)) return;
          API.setContainerLoading(gridEl, false);
          var items = res.items || [];
          if (items.length === 0) {
            gridEl.innerHTML = '<div class="empty-state" style="grid-column:1/-1;">' + ICONS.svg('video', 'icon-xl') + '<div class="empty-state-title">暂无视频资源</div><div>可切换至「本地直传」上传视频，或在「填写外链」中嵌入外链视频</div></div>';
            API.animateEnter(gridEl);
            pagerEl.innerHTML = '';
            return;
          }
          gridEl.innerHTML = items.map(function (m) {
            return '<div class="media-card" style="cursor:pointer;" data-te-pick-vid="' + m.id + '">' +
              API.renderMediaThumbHTML(m, 'card') +
              '<div class="media-body">' +
                '<div class="media-name" title="' + esc(m.filename) + '">' + esc(m.filename) + '</div>' +
                '<div class="media-meta">' + esc(API.formatMediaMeta(m)) + '</div>' +
              '</div>' +
            '</div>';
          }).join('');
          API.animateEnter(gridEl);

          gridEl.querySelectorAll('[data-te-pick-vid]').forEach(function (card) {
            card.addEventListener('click', function () {
              var id = Number(card.getAttribute('data-te-pick-vid'));
              var found = items.find(function (x) { return x.id === id; });
              if (found) {
                finishWithVideo({
                  url: found.url,
                  filename: found.filename,
                  title: found.alt_text || ''
                });
              }
            });
          });

          var totalPages = Math.max(1, res.total_pages || 1);
          pagerEl.innerHTML =
            '<button type="button" class="btn btn-sm" data-te-vp-prev' + (page <= 1 ? ' disabled' : '') + '>上一页</button>' +
            '<span style="align-self:center;font-size:12px;color:var(--text-muted);">第 ' + page + ' / ' + totalPages + ' 页</span>' +
            '<button type="button" class="btn btn-sm" data-te-vp-next' + (page >= totalPages ? ' disabled' : '') + '>下一页</button>';

          var prevBtn = pagerEl.querySelector('[data-te-vp-prev]');
          var nextBtn = pagerEl.querySelector('[data-te-vp-next]');
          if (prevBtn) prevBtn.addEventListener('click', function () { if (page > 1) { page--; loadVideoPage(); } });
          if (nextBtn) nextBtn.addEventListener('click', function () { if (page < totalPages) { page++; loadVideoPage(); } });
        } catch (err) {
          if (seq !== loadSeq || !document.body.contains(gridEl)) return;
          API.setContainerLoading(gridEl, false);
          gridEl.innerHTML = '<div class="empty-state" style="grid-column:1/-1;">加载失败：' + esc(err.message) + '</div>';
        }
      }

      async function handleVideoUpload(file) {
        if (!file || uploading) return;
        if (!API.isPlayableVideoMedia({ filename: file.name, mime_type: file.type })) {
          API.toast('仅支持上传 MP4 / WebM / OGV / MOV / M4V 视频文件', 'warning');
          return;
        }
        uploading = true;
        progressBox.hidden = false;
        progressName.textContent = file.name + ' (' + API.formatBytes(file.size) + ')';
        progressStats.textContent = '0%';
        progressBar.max = 100;
        progressBar.value = 0;

        try {
          var media = await API.uploadMediaFile(file, uploadAltInput.value.trim(), function (p) {
            if (!document.body.contains(progressBox)) return;
            if (p.processing) {
              progressBar.removeAttribute('value');
              progressStats.textContent = '服务端校验存储中...';
            } else if (p.determinate) {
              progressBar.max = 100;
              progressBar.value = p.percent;
              progressStats.textContent = API.formatBytes(p.loaded) + ' / ' + API.formatBytes(p.total) + ' (' + p.percent + '%)';
            } else {
              progressBar.removeAttribute('value');
              progressStats.textContent = API.formatBytes(p.loaded);
            }
          });
          if (typeof opts.onMediaUploaded === 'function') {
            opts.onMediaUploaded(media);
          }
          API.toast('视频上传成功并已插入正文', 'success');
          finishWithVideo({
            url: media.url,
            filename: media.filename,
            title: media.alt_text || ''
          });
        } catch (err) {
          progressBox.hidden = true;
          API.toast(err.message || '视频上传失败', 'error');
        } finally {
          uploading = false;
        }
      }

      tabBtns.forEach(function (btn) {
        btn.addEventListener('click', function () {
          activeTab = btn.getAttribute('data-vid-tab');
          tabBtns.forEach(function (b) {
            var sel = b === btn;
            b.classList.toggle('active', sel);
            b.setAttribute('aria-selected', sel ? 'true' : 'false');
          });
          panels.forEach(function (p) {
            p.hidden = p.getAttribute('data-vid-panel') !== activeTab;
          });
          if (activeTab === 'url') {
            extUrlInput.focus();
          }
        });
      });

      var searchTimer = null;
      searchInput.addEventListener('input', function () {
        clearTimeout(searchTimer);
        searchTimer = setTimeout(function () {
          filterQuery = searchInput.value.trim();
          page = 1;
          loadVideoPage();
        }, 250);
      });

      uploadFileInput.addEventListener('change', function () {
        var f = uploadFileInput.files && uploadFileInput.files[0];
        uploadFileInput.value = '';
        if (f) handleVideoUpload(f);
      });
      uploadDropzone.addEventListener('dragover', function (e) {
        e.preventDefault();
        uploadDropzone.classList.add('drag-over');
      });
      uploadDropzone.addEventListener('dragleave', function () {
        uploadDropzone.classList.remove('drag-over');
      });
      uploadDropzone.addEventListener('drop', function (e) {
        e.preventDefault();
        uploadDropzone.classList.remove('drag-over');
        var f = e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files[0];
        if (f) handleVideoUpload(f);
      });

      function isSafeMediaURL(raw) {
        return /^https?:\/\/\S+/i.test(raw) || /^\/(?!\/)/.test(raw);
      }

      function submitExtVideoUrl() {
        var u = extUrlInput.value.trim();
        if (!u) {
          API.toast('请输入视频地址', 'warning');
          extUrlInput.focus();
          return;
        }
        if (!isSafeMediaURL(u)) {
          API.toast('视频地址须以 http://、https:// 或 / 开头', 'warning');
          extUrlInput.focus();
          return;
        }
        var poster = extPosterInput.value.trim();
        if (poster && !isSafeMediaURL(poster)) {
          API.toast('封面图地址须以 http://、https:// 或 / 开头', 'warning');
          extPosterInput.focus();
          return;
        }
        finishWithVideo({
          url: u,
          poster: poster,
          title: extTitleInput.value.trim(),
          muted: Boolean(extMutedInput && extMutedInput.checked),
          loop: Boolean(extLoopInput && extLoopInput.checked)
        });
      }

      extOkBtn.addEventListener('click', submitExtVideoUrl);
      [extUrlInput, extPosterInput, extTitleInput].forEach(function (inp) {
        inp.addEventListener('keydown', function (e) {
          if (isIMEEvent(e)) return;
          if (e.key === 'Enter') {
            e.preventDefault();
            submitExtVideoUrl();
          }
        });
      });

      loadVideoPage();
    }

    // 结构化弹窗：插入文件 / 附件（压缩包、软件包、视频、音频、文档及其他格式，上限 500MB）
    function openAttachmentModal() {
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var activeTab = 'library';
      var page = 1;
      var loadSeq = 0;
      var filterKind = '';
      var filterQuery = '';
      var uploading = false;

      var overlay = API.openModal({
        title: '插入文件 / 附件',
        large: true,
        body:
          '<div class="tabs" role="tablist" aria-label="附件来源切换" style="margin-bottom:14px;">' +
            '<button type="button" class="tab-btn active" role="tab" aria-selected="true" data-att-tab="library">从附件库选择</button>' +
            '<button type="button" class="tab-btn" role="tab" aria-selected="false" data-att-tab="upload">上传新文件</button>' +
          '</div>' +
          '<div data-att-panel="library">' +
            '<div class="media-filter-bar">' +
              '<select id="te-att-kind" class="select" style="width:140px;height:32px;font-size:13px;" aria-label="按类型筛选">' +
                '<option value="">全部类型</option>' +
                '<option value="archive">压缩包</option>' +
                '<option value="package">软件包</option>' +
                '<option value="video">视频</option>' +
                '<option value="audio">音频</option>' +
                '<option value="document">文档</option>' +
                '<option value="image">图片</option>' +
                '<option value="other">其他</option>' +
              '</select>' +
              '<input type="search" id="te-att-search" class="input media-search-input" placeholder="按文件名搜索...">' +
            '</div>' +
            '<div data-att-grid class="media-grid"><div class="boot-loading" style="min-height:140px;grid-column:1/-1;"><span class="spinner"></span><span>加载附件库...</span></div></div>' +
            '<div data-att-pager style="display:flex;justify-content:flex-end;gap:8px;margin-top:14px;"></div>' +
          '</div>' +
          '<div data-att-panel="upload" hidden>' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-att-upload-alt">文件备注说明（可选）</label>' +
              '<input type="text" id="te-att-upload-alt" class="input" placeholder="例如：Android v2.0 正式版安装包">' +
            '</div>' +
            '<div class="upload-dropzone" data-att-dropzone>' +
              '<p style="margin:0 0 10px;color:var(--text-primary);font-weight:500;">拖拽文件到此处或点击下方按钮上传并插入正文</p>' +
              '<label class="btn btn-primary">' + ICONS.svg('upload') + '<span>选择文件并上传</span>' +
                '<input type="file" id="te-att-upload-file" hidden>' +
              '</label>' +
              '<div class="form-hint">支持压缩包 / 软件包（APK/EXE/DMG/DEB 等）/ 视频 / 音频 / 图片 / 文档及其他常见格式（单文件上限 ' + API.getMaxUploadMB() + ' MB）</div>' +
            '</div>' +
            '<div class="upload-progress-box" data-att-progress-box hidden>' +
              '<div class="upload-progress-head">' +
                '<span class="upload-progress-name" data-att-progress-name>准备上传...</span>' +
                '<span class="upload-progress-stats" data-att-progress-stats>0%</span>' +
              '</div>' +
              '<progress class="z-progress" data-att-progress-bar max="100" value="0" aria-label="附件上传进度"></progress>' +
            '</div>' +
          '</div>',
        onClose: function () {
          textarea.focus();
        }
      });
      if (!overlay) return;

      var tabBtns = overlay.querySelectorAll('[data-att-tab]');
      var panels = overlay.querySelectorAll('[data-att-panel]');
      var kindSelect = overlay.querySelector('#te-att-kind');
      var searchInput = overlay.querySelector('#te-att-search');
      var gridEl = overlay.querySelector('[data-att-grid]');
      var pagerEl = overlay.querySelector('[data-att-pager]');
      var uploadAltInput = overlay.querySelector('#te-att-upload-alt');
      var uploadFileInput = overlay.querySelector('#te-att-upload-file');
      var uploadDropzone = overlay.querySelector('[data-att-dropzone]');
      var progressBox = overlay.querySelector('[data-att-progress-box]');
      var progressName = overlay.querySelector('[data-att-progress-name]');
      var progressStats = overlay.querySelector('[data-att-progress-stats]');
      var progressBar = overlay.querySelector('[data-att-progress-bar]');

      function finishWithAttachment(media, insertOpts) {
        API.closeModal();
        textarea.focus();
        textarea.setSelectionRange(start, end);
        controller.insertMedia(media, insertOpts);
      }

      async function loadAttachmentPage() {
        var seq = ++loadSeq;
        API.setContainerLoading(gridEl, true, '加载附件库...');
        try {
          var qs = '/api/media?page=' + page + '&page_size=12';
          if (filterKind) qs += '&type=' + encodeURIComponent(filterKind);
          if (filterQuery) qs += '&q=' + encodeURIComponent(filterQuery);
          var res = await API.get(qs);
          if (seq !== loadSeq || !document.body.contains(gridEl)) return;
          API.setContainerLoading(gridEl, false);
          var items = res.items || [];
          if (items.length === 0) {
            gridEl.innerHTML = '<div class="empty-state" style="grid-column:1/-1;">' + ICONS.svg('paperclip', 'icon-xl') + '<div class="empty-state-title">没有匹配的附件</div><div>可切换至「上传新文件」上传最高 ' + API.getMaxUploadMB() + ' MB 的任意支持格式</div></div>';
            API.animateEnter(gridEl);
            pagerEl.innerHTML = '';
            return;
          }
          gridEl.innerHTML = items.map(function (m) {
            var linkBtn = (API.isPlayableVideoMedia(m) || API.isPlayableAudioMedia(m))
              ? '<div class="media-actions" style="justify-content:flex-end;">' +
                  '<button type="button" class="btn btn-sm btn-ghost" data-att-as-link="' + m.id + '">仅插入下载链接</button>' +
                '</div>'
              : '';
            return '<div class="media-card" style="cursor:pointer;" data-te-pick-att="' + m.id + '">' +
              API.renderMediaThumbHTML(m, 'card') +
              '<div class="media-body">' +
                '<div class="media-name" title="' + esc(m.filename) + '">' + esc(m.filename) + '</div>' +
                '<div class="media-meta">' + esc(API.formatMediaMeta(m)) + '</div>' +
                linkBtn +
              '</div>' +
            '</div>';
          }).join('');
          API.animateEnter(gridEl);

          gridEl.querySelectorAll('[data-te-pick-att]').forEach(function (card) {
            card.addEventListener('click', function () {
              var id = Number(card.getAttribute('data-te-pick-att'));
              var found = items.find(function (x) { return x.id === id; });
              if (found) finishWithAttachment(found);
            });
          });
          gridEl.querySelectorAll('[data-att-as-link]').forEach(function (btn) {
            btn.addEventListener('click', function (e) {
              e.stopPropagation();
              var id = Number(btn.getAttribute('data-att-as-link'));
              var found = items.find(function (x) { return x.id === id; });
              if (found) finishWithAttachment(found, { asLink: true });
            });
          });

          var totalPages = Math.max(1, res.total_pages || 1);
          pagerEl.innerHTML =
            '<button type="button" class="btn btn-sm" data-te-ap-prev' + (page <= 1 ? ' disabled' : '') + '>上一页</button>' +
            '<span style="align-self:center;font-size:12px;color:var(--text-muted);">第 ' + page + ' / ' + totalPages + ' 页</span>' +
            '<button type="button" class="btn btn-sm" data-te-ap-next' + (page >= totalPages ? ' disabled' : '') + '>下一页</button>';

          var prevBtn = pagerEl.querySelector('[data-te-ap-prev]');
          var nextBtn = pagerEl.querySelector('[data-te-ap-next]');
          if (prevBtn) prevBtn.addEventListener('click', function () { if (page > 1) { page--; loadAttachmentPage(); } });
          if (nextBtn) nextBtn.addEventListener('click', function () { if (page < totalPages) { page++; loadAttachmentPage(); } });
        } catch (err) {
          if (seq !== loadSeq || !document.body.contains(gridEl)) return;
          API.setContainerLoading(gridEl, false);
          gridEl.innerHTML = '<div class="empty-state" style="grid-column:1/-1;">加载失败：' + esc(err.message) + '</div>';
        }
      }

      async function handleAttachmentUpload(file) {
        if (!file || uploading) return;
        uploading = true;
        progressBox.hidden = false;
        progressName.textContent = file.name + ' (' + API.formatBytes(file.size) + ')';
        progressStats.textContent = '0%';
        progressBar.max = 100;
        progressBar.value = 0;

        try {
          var media = await API.uploadMediaFile(file, uploadAltInput.value.trim(), function (p) {
            if (!document.body.contains(progressBox)) return;
            if (p.processing) {
              progressBar.removeAttribute('value');
              progressStats.textContent = '服务端校验存储中...';
            } else if (p.determinate) {
              progressBar.max = 100;
              progressBar.value = p.percent;
              progressStats.textContent = API.formatBytes(p.loaded) + ' / ' + API.formatBytes(p.total) + ' (' + p.percent + '%)';
            } else {
              progressBar.removeAttribute('value');
              progressStats.textContent = API.formatBytes(p.loaded);
            }
          });
          if (typeof opts.onMediaUploaded === 'function') {
            opts.onMediaUploaded(media);
          }
          API.toast('文件上传成功并已插入正文', 'success');
          finishWithAttachment(media);
        } catch (err) {
          progressBox.hidden = true;
          API.toast(err.message || '文件上传失败', 'error');
        } finally {
          uploading = false;
        }
      }

      tabBtns.forEach(function (btn) {
        btn.addEventListener('click', function () {
          activeTab = btn.getAttribute('data-att-tab');
          tabBtns.forEach(function (b) {
            var sel = b === btn;
            b.classList.toggle('active', sel);
            b.setAttribute('aria-selected', sel ? 'true' : 'false');
          });
          panels.forEach(function (p) {
            p.hidden = p.getAttribute('data-att-panel') !== activeTab;
          });
        });
      });

      kindSelect.addEventListener('change', function () {
        filterKind = kindSelect.value;
        page = 1;
        loadAttachmentPage();
      });

      var searchTimer = null;
      searchInput.addEventListener('input', function () {
        clearTimeout(searchTimer);
        searchTimer = setTimeout(function () {
          filterQuery = searchInput.value.trim();
          page = 1;
          loadAttachmentPage();
        }, 250);
      });

      uploadFileInput.addEventListener('change', function () {
        var f = uploadFileInput.files && uploadFileInput.files[0];
        uploadFileInput.value = '';
        if (f) handleAttachmentUpload(f);
      });
      uploadDropzone.addEventListener('dragover', function (e) {
        e.preventDefault();
        uploadDropzone.classList.add('drag-over');
      });
      uploadDropzone.addEventListener('dragleave', function () {
        uploadDropzone.classList.remove('drag-over');
      });
      uploadDropzone.addEventListener('drop', function (e) {
        e.preventDefault();
        uploadDropzone.classList.remove('drag-over');
        var f = e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files[0];
        if (f) handleAttachmentUpload(f);
      });

      loadAttachmentPage();
    }

    // 结构化弹窗：插入代码块
    function openCodeBlockModal() {
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      var selected = textarea.value.slice(start, end);
      var lastLang = safeStorageGet(sessionStorage, SESSION_LAST_LANG) || 'go';

      var langOptionsHTML = CODE_LANGUAGES.map(function (lang) {
        var sel = lang.value === lastLang ? ' selected' : '';
        return '<option value="' + esc(lang.value) + '"' + sel + '>' + esc(lang.label) + '</option>';
      }).join('');

      var overlay = API.openModal({
        title: '插入代码块',
        body:
          '<div class="form-group">' +
            '<label class="form-label" for="te-modal-code-lang">编程语言</label>' +
            '<select id="te-modal-code-lang" class="select">' + langOptionsHTML + '</select>' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="te-modal-code-body">代码内容（可选）</label>' +
            '<textarea id="te-modal-code-body" class="textarea" rows="7" placeholder="留空将插入代码块并定位光标" style="font-family:ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;">' + esc(selected) + '</textarea>' +
          '</div>',
        footer:
          '<button type="button" class="btn" data-modal-close>取消</button>' +
          '<button type="button" class="btn btn-primary" id="te-modal-code-ok">插入代码块</button>',
        onClose: function () {
          textarea.focus();
        }
      });
      if (!overlay) return;

      var langSelect = overlay.querySelector('#te-modal-code-lang');
      var codeInput = overlay.querySelector('#te-modal-code-body');
      var okBtn = overlay.querySelector('#te-modal-code-ok');

      function submitCodeBlock() {
        var lang = langSelect.value || 'text';
        safeStorageSet(sessionStorage, SESSION_LAST_LANG, lang);
        var code = codeInput.value;
        var fence = code.indexOf('```') !== -1 ? '````' : '```';
        var val = textarea.value;
        var lead = start > 0 && val.charAt(start - 1) !== '\n' ? '\n' : '';
        var openFence = lead + fence + lang + '\n';
        var closeFence = '\n' + fence + '\n';

        API.closeModal();
        if (code === '') {
          var blockEmpty = openFence + closeFence;
          var cursorInside = start + openFence.length;
          replaceTextareaRange(start, end, blockEmpty, cursorInside, cursorInside);
        } else {
          var blockWithCode = openFence + code + closeFence;
          replaceTextareaRange(start, end, blockWithCode, start + blockWithCode.length, start + blockWithCode.length);
        }
      }

      okBtn.addEventListener('click', submitCodeBlock);
      langSelect.addEventListener('keydown', function (e) {
        if (isIMEEvent(e)) return;
        if (e.key === 'Enter') {
          e.preventDefault();
          submitCodeBlock();
        }
      });
      codeInput.addEventListener('keydown', function (e) {
        if (isIMEEvent(e)) return;
        if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
          e.preventDefault();
          submitCodeBlock();
        }
      });

      codeInput.focus();
    }

    // 结构化弹窗：插入表格
    function openTableModal() {
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;

      var overlay = API.openModal({
        title: '插入 Markdown 表格',
        body:
          '<div class="form-grid-2">' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-modal-tbl-rows">数据行数 (1-20)</label>' +
              '<input type="number" id="te-modal-tbl-rows" class="input" min="1" max="20" value="3">' +
            '</div>' +
            '<div class="form-group">' +
              '<label class="form-label" for="te-modal-tbl-cols">列数 (1-10)</label>' +
              '<input type="number" id="te-modal-tbl-cols" class="input" min="1" max="10" value="3">' +
            '</div>' +
          '</div>' +
          '<div class="form-group">' +
            '<label class="form-label" for="te-modal-tbl-align">列对齐方式</label>' +
            '<select id="te-modal-tbl-align" class="select">' +
              '<option value="left">左对齐 (left)</option>' +
              '<option value="center">居中对齐 (center)</option>' +
              '<option value="right">右对齐 (right)</option>' +
            '</select>' +
          '</div>',
        footer:
          '<button type="button" class="btn" data-modal-close>取消</button>' +
          '<button type="button" class="btn btn-primary" id="te-modal-tbl-ok">插入表格</button>',
        onClose: function () {
          textarea.focus();
        }
      });
      if (!overlay) return;

      var rowsInput = overlay.querySelector('#te-modal-tbl-rows');
      var colsInput = overlay.querySelector('#te-modal-tbl-cols');
      var alignSelect = overlay.querySelector('#te-modal-tbl-align');
      var okBtn = overlay.querySelector('#te-modal-tbl-ok');

      function submitTable() {
        var rows = parseInt(rowsInput.value, 10);
        var cols = parseInt(colsInput.value, 10);
        if (!isFinite(rows) || rows < 1 || rows > 20) {
          API.toast('行数须在 1 到 20 之间', 'warning');
          rowsInput.focus();
          return;
        }
        if (!isFinite(cols) || cols < 1 || cols > 10) {
          API.toast('列数须在 1 到 10 之间', 'warning');
          colsInput.focus();
          return;
        }
        var align = alignSelect.value;
        var sepToken = align === 'center' ? ':---:' : (align === 'right' ? '---:' : ':---');

        var headerCells = [];
        var sepCells = [];
        var emptyCells = [];
        for (var c = 1; c <= cols; c++) {
          headerCells.push('列 ' + c);
          sepCells.push(sepToken);
          emptyCells.push('    ');
        }
        var lines = [
          '| ' + headerCells.join(' | ') + ' |',
          '| ' + sepCells.join(' | ') + ' |'
        ];
        for (var r = 0; r < rows; r++) {
          lines.push('| ' + emptyCells.join(' | ') + ' |');
        }

        var val = textarea.value;
        var lead = start > 0 && val.charAt(start - 1) !== '\n' ? '\n\n' : '';
        var md = lead + lines.join('\n') + '\n';
        API.closeModal();
        replaceTextareaRange(start, end, md, start + lead.length + 2, start + lead.length + 2 + headerCells[0].length);
      }

      okBtn.addEventListener('click', submitTable);
      [rowsInput, colsInput, alignSelect].forEach(function (inp) {
        inp.addEventListener('keydown', function (e) {
          if (isIMEEvent(e)) return;
          if (e.key === 'Enter') {
            e.preventDefault();
            submitTable();
          }
        });
      });

      rowsInput.focus();
    }

    // Popover 定位与回退显隐
    var popoverPairs = [
      { key: 'heading', trigger: headingTrigger, popover: headingPopover },
      { key: 'more', trigger: moreTrigger, popover: morePopover },
      { key: 'owo', trigger: owoTrigger, popover: owoPopover }
    ];

    function positionPopoverRelativeToTrigger(trigger, popover) {
      var btnRect = trigger.getBoundingClientRect();
      var popRect = popover.getBoundingClientRect();
      var vw = window.innerWidth;
      var vh = window.innerHeight;
      var gap = 6;
      var margin = 8;

      var top = btnRect.bottom + gap;
      if (top + popRect.height > vh - margin && btnRect.top - gap - popRect.height >= margin) {
        top = btnRect.top - gap - popRect.height;
      } else {
        top = Math.min(top, Math.max(margin, vh - popRect.height - margin));
      }

      var left = btnRect.left;
      if (left + popRect.width > vw - margin) {
        left = Math.max(margin, vw - popRect.width - margin);
      }
      left = Math.max(margin, left);

      popover.style.top = Math.round(top) + 'px';
      popover.style.left = Math.round(left) + 'px';
    }

    function closePopover(pair) {
      if (supportsPopover) {
        try {
          if (pair.popover.matches(':popover-open')) {
            pair.popover.hidePopover();
          }
        } catch (_) {}
      } else {
        pair.popover.removeAttribute('data-popover-open');
        pair.popover.style.top = '';
        pair.popover.style.left = '';
        pair.trigger.setAttribute('aria-expanded', 'false');
      }
    }

    function closeAllPopovers(exceptKey) {
      popoverPairs.forEach(function (pair) {
        if (pair.key !== exceptKey) closePopover(pair);
      });
    }

    popoverPairs.forEach(function (pair) {
      if (supportsPopover) {
        addListener(pair.popover, 'toggle', function (e) {
          var isOpen = e.newState === 'open';
          pair.trigger.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
          if (isOpen && !supportsPositionArea) {
            positionPopoverRelativeToTrigger(pair.trigger, pair.popover);
          } else if (!isOpen) {
            pair.popover.style.top = '';
            pair.popover.style.left = '';
          }
        });
      } else {
        pair.trigger.removeAttribute('popovertarget');
        pair.popover.removeAttribute('popover');
        addListener(pair.trigger, 'click', function (e) {
          e.stopPropagation();
          var wasOpen = pair.popover.getAttribute('data-popover-open') === 'true';
          closeAllPopovers();
          if (!wasOpen) {
            pair.popover.setAttribute('data-popover-open', 'true');
            pair.trigger.setAttribute('aria-expanded', 'true');
            positionPopoverRelativeToTrigger(pair.trigger, pair.popover);
          }
        });
      }
    });

    if (!supportsPopover) {
      addListener(document, 'click', function (e) {
        if (!e.target.closest('.te-popover') && !e.target.closest('[data-te-popover-trigger]')) {
          closeAllPopovers();
        }
      });
    }

    // 工具栏点击分发
    addListener(toolbarEl, 'click', function (e) {
      var btn = e.target.closest('button');
      if (!btn) return;

      var cmd = btn.getAttribute('data-te-cmd');
      if (cmd) {
        if (btn.getAttribute('aria-disabled') === 'true') return;
        switch (cmd) {
          case 'undo': undo(); break;
          case 'redo': redo(); break;
          case 'bold': toggleInlineWrap('**', '加粗文本'); break;
          case 'italic': toggleInlineWrap('*', '斜体文本'); break;
          case 'strike': toggleInlineWrap('~~', '删除线文本'); break;
          case 'inline-code': toggleInlineWrap('`', 'code'); break;
          case 'quote': toggleBlockPrefix('quote'); break;
          case 'ul': toggleBlockPrefix('ul'); break;
          case 'ol': toggleBlockPrefix('ol'); break;
          case 'task': toggleBlockPrefix('task'); break;
          case 'hr': insertHorizontalRule(); break;
          case 'link': openLinkModal(); break;
          case 'image': openImageModal(); break;
          case 'video': openVideoModal(); break;
          case 'attachment': openAttachmentModal(); break;
          case 'codeblock': openCodeBlockModal(); break;
          case 'table': openTableModal(); break;
        }
        return;
      }

      var toggleName = btn.getAttribute('data-te-toggle');
      if (toggleName) {
        if (toggleName === 'find') {
          if (findbarEl.hidden) openFindBar();
          else closeFindBar();
        } else if (toggleName === 'line-numbers') {
          setLineNumbers(!state.lineNumbers);
        } else if (toggleName === 'sync-scroll') {
          setSyncScroll(!state.syncScroll);
        } else if (toggleName === 'fullscreen') {
          controller.setFullscreen(!state.fullscreen);
        }
        return;
      }

      var modeVal = btn.getAttribute('data-te-mode');
      if (modeVal) {
        setViewMode(modeVal);
        return;
      }

      var fsAct = btn.getAttribute('data-te-fs-action');
      if (fsAct === 'save-draft' && typeof opts.onRequestSaveDraft === 'function') {
        opts.onRequestSaveDraft();
      } else if (fsAct === 'publish' && typeof opts.onRequestPublish === 'function') {
        opts.onRequestPublish();
      }
    });

    addListener(headingPopover, 'click', function (e) {
      var item = e.target.closest('[data-te-heading]');
      if (!item) return;
      var lv = parseInt(item.getAttribute('data-te-heading'), 10);
      closeAllPopovers();
      if (lv >= 2 && lv <= 6) {
        applyHeading(lv);
      }
    });

    addListener(morePopover, 'click', function (e) {
      var item = e.target.closest('[data-te-more]');
      if (!item) return;
      var act = item.getAttribute('data-te-more');
      closeAllPopovers();
      switch (act) {
        case 'details':
          controller.insertText('\n<details>\n<summary>折叠标题</summary>\n\n详细内容\n\n</details>\n');
          break;
        case 'footnote':
          insertFootnote();
          break;
        case 'kbd':
          toggleInlineWrap('<kbd>', 'Ctrl', '</kbd>');
          break;
        case 'mark':
          toggleInlineWrap('<mark>', '高亮', '</mark>');
          break;
        case 'datetime':
          controller.insertText(formatCurrentDateTime());
          break;
        case 'export':
          exportMarkdownFile();
          break;
      }
    });

    var owoLoaded = false;
    var owoLoading = false;
    function renderOwoPopover(groups) {
      if (!owoPopover) return;
      if (!Array.isArray(groups) || !groups.length) {
        owoPopover.innerHTML = '<div class="te-owo-status">暂无可用表情</div>';
        return;
      }
      var tabsHTML = '<div class="te-owo-tabs" role="tablist">';
      for (var gi = 0; gi < groups.length; gi++) {
        tabsHTML += '<button type="button" class="te-owo-tab' + (gi === 0 ? ' is-active' : '') + '" role="tab" data-owo-tab="' + gi + '">' + esc(groups[gi].name || groups[gi].key) + '</button>';
      }
      tabsHTML += '</div><div class="te-owo-grid" data-owo-grid></div>';
      owoPopover.innerHTML = tabsHTML;

      var gridEl = owoPopover.querySelector('[data-owo-grid]');
      function showOwoGroup(idx) {
        var tabBtns = owoPopover.querySelectorAll('[data-owo-tab]');
        for (var ti = 0; ti < tabBtns.length; ti++) {
          tabBtns[ti].classList.toggle('is-active', ti === idx);
        }
        var items = (groups[idx] && groups[idx].items) || [];
        var itemsHTML = '';
        for (var ii = 0; ii < items.length; ii++) {
          var it = items[ii];
          itemsHTML += '<button type="button" class="te-owo-item" data-owo-code="' + esc(it.code) + '" title="' + esc(it.label) + '" aria-label="' + esc(it.label) + '"><img src="' + esc(it.icon) + '" alt="' + esc(it.label) + '" width="24" height="24" loading="lazy"></button>';
        }
        gridEl.innerHTML = itemsHTML;
      }
      showOwoGroup(0);

      owoPopover._showOwoGroup = showOwoGroup;
    }

    function ensureOwoPopoverLoaded() {
      if (owoLoaded || owoLoading || !owoPopover) return;
      owoLoading = true;
      owoPopover.innerHTML = '<div class="te-owo-status">正在加载表情...</div>';
      fetch('/assets/owo/owo.json', { credentials: 'same-origin' })
        .then(function (r) {
          if (!r.ok) throw new Error('HTTP ' + r.status);
          return r.json();
        })
        .then(function (groups) {
          owoLoaded = true;
          renderOwoPopover(groups);
          if (!supportsPositionArea && owoTrigger) {
            positionPopoverRelativeToTrigger(owoTrigger, owoPopover);
          }
        })
        .catch(function () {
          owoPopover.innerHTML = '<div class="te-owo-status">表情加载失败，请重试</div>';
        })
        .finally(function () {
          owoLoading = false;
        });
    }

    if (owoPopover) {
      addListener(owoTrigger, 'click', ensureOwoPopoverLoaded);
      if (supportsPopover) {
        addListener(owoPopover, 'toggle', function (e) {
          if (e.newState === 'open') ensureOwoPopoverLoaded();
        });
      }
      addListener(owoPopover, 'click', function (e) {
        var tabBtn = e.target.closest('[data-owo-tab]');
        if (tabBtn && typeof owoPopover._showOwoGroup === 'function') {
          owoPopover._showOwoGroup(parseInt(tabBtn.getAttribute('data-owo-tab') || '0', 10));
          return;
        }
        var itemBtn = e.target.closest('[data-owo-code]');
        if (itemBtn) {
          var code = itemBtn.getAttribute('data-owo-code') || '';
          closeAllPopovers();
          if (code) controller.insertText(code);
        }
      });
    }

    // Roving-tabindex 回退：仅在浏览器原生不支持 focusGroup 时启用
    if (!supportsFocusGroup) {
      var initBtns = toolbarEl.querySelectorAll('.te-tool-btn');
      for (var bi = 0; bi < initBtns.length; bi++) {
        initBtns[bi].tabIndex = bi === 0 ? 0 : -1;
      }

      addListener(toolbarEl, 'focusin', function (e) {
        var focusedBtn = e.target.closest('.te-tool-btn');
        if (!focusedBtn) return;
        var allBtns = toolbarEl.querySelectorAll('.te-tool-btn');
        for (var i = 0; i < allBtns.length; i++) {
          allBtns[i].tabIndex = allBtns[i] === focusedBtn ? 0 : -1;
        }
      });

      addListener(toolbarEl, 'keydown', function (e) {
        var current = e.target.closest('.te-tool-btn');
        if (!current) return;
        var key = e.key;
        if (key !== 'ArrowLeft' && key !== 'ArrowRight' && key !== 'Home' && key !== 'End') {
          return;
        }
        var visibleBtns = Array.prototype.filter.call(
          toolbarEl.querySelectorAll('.te-tool-btn'),
          function (b) { return b.offsetParent !== null; }
        );
        if (visibleBtns.length === 0) return;
        var idx = visibleBtns.indexOf(current);
        if (idx === -1) idx = 0;
        var nextIdx = idx;
        if (key === 'ArrowRight') nextIdx = (idx + 1) % visibleBtns.length;
        else if (key === 'ArrowLeft') nextIdx = (idx - 1 + visibleBtns.length) % visibleBtns.length;
        else if (key === 'Home') nextIdx = 0;
        else if (key === 'End') nextIdx = visibleBtns.length - 1;

        e.preventDefault();
        visibleBtns.forEach(function (b, i) {
          b.tabIndex = i === nextIdx ? 0 : -1;
        });
        visibleBtns[nextIdx].focus();
      });
    }

    // 视图模式、行号与同步滚动切换
    function setViewMode(mode) {
      if (!isValidMode(mode)) return;
      state.mode = mode;
      safeStorageSet(localStorage, STORAGE_VIEW_MODE, mode);
      bodyEl.className = 'te-body mode-' + mode;
      var modeBtns = toolbarEl.querySelectorAll('[data-te-mode]');
      for (var i = 0; i < modeBtns.length; i++) {
        var isActive = modeBtns[i].getAttribute('data-te-mode') === mode;
        modeBtns[i].setAttribute('aria-pressed', isActive ? 'true' : 'false');
      }
      if (mode !== 'edit') {
        triggerPreviewNow();
      }
      if (mode !== 'preview') {
        scheduleGutterUpdate();
      }
      var modeLabel = mode === 'edit' ? '仅编辑' : (mode === 'split' ? '分栏' : '仅预览');
      announce('已切换至' + modeLabel + '视图');
    }

    function setLineNumbers(enabled) {
      state.lineNumbers = Boolean(enabled);
      safeStorageSet(localStorage, STORAGE_LINE_NUMBERS, state.lineNumbers ? 'true' : 'false');
      gutterEl.classList.toggle('is-hidden', !state.lineNumbers);
      lineNumToggleBtn.setAttribute('aria-pressed', state.lineNumbers ? 'true' : 'false');
      if (state.lineNumbers) {
        state.lastGutterKey = '';
        scheduleGutterUpdate();
      }
      announce(state.lineNumbers ? '已显示行号' : '已隐藏行号');
    }

    function setSyncScroll(enabled) {
      state.syncScroll = Boolean(enabled);
      safeStorageSet(localStorage, STORAGE_SYNC_SCROLL, state.syncScroll ? 'true' : 'false');
      syncScrollToggleBtn.setAttribute('aria-pressed', state.syncScroll ? 'true' : 'false');
      announce(state.syncScroll ? '已开启同步滚动' : '已关闭同步滚动');
    }

    // 滚动到指定 0-based 行
    function scrollTextareaToLine(lineIndex) {
      var y = 0;
      if (state.lineNumbers && state.lastLineHeights && lineIndex < state.lastLineHeights.length) {
        for (var i = 0; i < lineIndex; i++) {
          y += state.lastLineHeights[i];
        }
      } else {
        var cs = window.getComputedStyle(textarea);
        var lh = parseFloat(cs.lineHeight) || (parseFloat(cs.fontSize) || 14) * 1.75;
        y = lineIndex * lh;
      }
      textarea.scrollTop = Math.max(0, y - 40);
      syncGutterScroll();
    }

    // 查找与替换逻辑
    function updateFindMatches(moveToFirst) {
      var query = findInput.value;
      state.findMatches = [];
      if (!query) {
        state.findIndex = -1;
        findCountEl.textContent = '0 / 0';
        return;
      }

      var haystack = state.caseSensitive ? textarea.value : textarea.value.toLowerCase();
      var needle = state.caseSensitive ? query : query.toLowerCase();
      var pos = 0;
      while ((pos = haystack.indexOf(needle, pos)) !== -1) {
        state.findMatches.push({ start: pos, end: pos + query.length });
        pos += Math.max(1, query.length);
      }

      if (state.findMatches.length === 0) {
        state.findIndex = -1;
        findCountEl.textContent = '0 / 0';
        return;
      }

      if (moveToFirst || state.findIndex < 0 || state.findIndex >= state.findMatches.length) {
        var cursor = textarea.selectionStart || 0;
        var foundIdx = 0;
        for (var i = 0; i < state.findMatches.length; i++) {
          if (state.findMatches[i].start >= cursor) {
            foundIdx = i;
            break;
          }
        }
        state.findIndex = foundIdx;
      }
      selectActiveFindMatch(false);
    }

    function selectActiveFindMatch(stealFocus) {
      var total = state.findMatches.length;
      if (total === 0 || state.findIndex < 0 || state.findIndex >= total) {
        findCountEl.textContent = '0 / 0';
        return;
      }
      var match = state.findMatches[state.findIndex];
      findCountEl.textContent = (state.findIndex + 1) + ' / ' + total;
      textarea.setSelectionRange(match.start, match.end);
      var lineIdx = countNewlinesBefore(textarea.value, match.start);
      scrollTextareaToLine(lineIdx);
      updateStats();
      scheduleGutterUpdate();
      if (stealFocus) {
        textarea.focus({ preventScroll: true });
      }
    }

    function findNext() {
      if (state.findMatches.length === 0) {
        updateFindMatches(true);
        return;
      }
      state.findIndex = (state.findIndex + 1) % state.findMatches.length;
      selectActiveFindMatch(false);
    }

    function findPrev() {
      if (state.findMatches.length === 0) {
        updateFindMatches(true);
        return;
      }
      state.findIndex = (state.findIndex - 1 + state.findMatches.length) % state.findMatches.length;
      selectActiveFindMatch(false);
    }

    function replaceCurrent() {
      if (state.findMatches.length === 0) {
        updateFindMatches(true);
        if (state.findMatches.length === 0) return;
      }
      var match = state.findMatches[state.findIndex];
      if (!match) return;
      var replacement = replaceInput.value;
      syncPreEditSelection();
      var val = textarea.value;
      textarea.value = val.slice(0, match.start) + replacement + val.slice(match.end);
      var newCursor = match.start + replacement.length;
      textarea.setSelectionRange(newCursor, newCursor);
      pushActionSnapshot('action');
      onContentMutated(false);
      updateFindMatches(true);
      announce('已替换 1 处');
    }

    function replaceAll() {
      var query = findInput.value;
      if (!query) return;
      updateFindMatches(false);
      var count = state.findMatches.length;
      if (count === 0) {
        API.toast('未找到可替换的内容', 'info');
        return;
      }

      var replacement = replaceInput.value;
      syncPreEditSelection();
      var val = textarea.value;
      var out = [];
      var cursor = 0;
      for (var i = 0; i < state.findMatches.length; i++) {
        var m = state.findMatches[i];
        out.push(val.slice(cursor, m.start));
        out.push(replacement);
        cursor = m.end;
      }
      out.push(val.slice(cursor));

      textarea.value = out.join('');
      textarea.setSelectionRange(0, 0);
      pushActionSnapshot('action');
      onContentMutated(false);
      updateFindMatches(false);
      API.toast('已全部替换 ' + count + ' 处', 'success');
      announce('已全部替换 ' + count + ' 处');
    }

    function openFindBar() {
      if (state.mode === 'preview') {
        setViewMode('split');
      }
      findbarEl.hidden = false;
      findToggleBtn.setAttribute('aria-pressed', 'true');
      var selected = textarea.value.slice(textarea.selectionStart, textarea.selectionEnd);
      if (selected && selected.indexOf('\n') === -1) {
        findInput.value = selected;
      }
      findInput.focus();
      findInput.select();
      updateFindMatches(true);
    }

    function closeFindBar() {
      if (findbarEl.hidden) return;
      findbarEl.hidden = true;
      findToggleBtn.setAttribute('aria-pressed', 'false');
      textarea.focus({ preventScroll: true });
    }

    addListener(findInput, 'input', function () {
      updateFindMatches(true);
    });

    addListener(findInput, 'keydown', function (e) {
      if (isIMEEvent(e)) return;
      if (e.key === 'Enter') {
        e.preventDefault();
        if (e.shiftKey) findPrev();
        else findNext();
      } else if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        closeFindBar();
      }
    });

    addListener(replaceInput, 'keydown', function (e) {
      if (isIMEEvent(e)) return;
      if (e.key === 'Enter') {
        e.preventDefault();
        replaceCurrent();
      } else if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        closeFindBar();
      }
    });

    addListener(findCaseBtn, 'click', function () {
      state.caseSensitive = !state.caseSensitive;
      findCaseBtn.setAttribute('aria-pressed', state.caseSensitive ? 'true' : 'false');
      updateFindMatches(true);
    });
    addListener(findbarEl.querySelector('[data-te-find-prev]'), 'click', findPrev);
    addListener(findbarEl.querySelector('[data-te-find-next]'), 'click', findNext);
    addListener(findbarEl.querySelector('[data-te-find-close]'), 'click', closeFindBar);
    addListener(findbarEl.querySelector('[data-te-replace-one]'), 'click', replaceCurrent);
    addListener(findbarEl.querySelector('[data-te-replace-all]'), 'click', replaceAll);

    // 可拖动分屏手柄（PointerEvent + 键盘 + 双击重置）
    function applySplitRatio(pct) {
      var clamped = clamp(pct, 25, 75);
      state.splitRatio = clamped;
      bodyEl.style.setProperty('--te-split-left', clamped.toFixed(2) + '%');
      resizerEl.setAttribute('aria-valuenow', String(Math.round(clamped)));
      safeStorageSet(localStorage, STORAGE_SPLIT_RATIO, clamped.toFixed(2));
      scheduleGutterUpdate();
    }

    var draggingPointerId = null;

    addListener(resizerEl, 'pointerdown', function (e) {
      if (e.button !== 0 && e.pointerType === 'mouse') return;
      e.preventDefault();
      draggingPointerId = e.pointerId;
      resizerEl.classList.add('is-dragging');
      if (typeof resizerEl.setPointerCapture === 'function') {
        try {
          resizerEl.setPointerCapture(e.pointerId);
        } catch (_) {}
      }
    });

    addListener(resizerEl, 'pointermove', function (e) {
      if (draggingPointerId === null || e.pointerId !== draggingPointerId) return;
      var rect = bodyEl.getBoundingClientRect();
      if (rect.width <= 0) return;
      var pct = ((e.clientX - rect.left) / rect.width) * 100;
      applySplitRatio(pct);
    });

    function stopResize(e) {
      if (draggingPointerId === null || (e && e.pointerId !== draggingPointerId)) return;
      if (typeof resizerEl.releasePointerCapture === 'function') {
        try {
          resizerEl.releasePointerCapture(draggingPointerId);
        } catch (_) {}
      }
      draggingPointerId = null;
      resizerEl.classList.remove('is-dragging');
    }

    addListener(resizerEl, 'pointerup', stopResize);
    addListener(resizerEl, 'pointercancel', stopResize);

    addListener(resizerEl, 'dblclick', function () {
      applySplitRatio(50);
      announce('已重置分屏比例为 50%');
    });

    addListener(resizerEl, 'keydown', function (e) {
      var step = e.shiftKey ? 5 : 2;
      if (e.key === 'ArrowLeft') {
        e.preventDefault();
        applySplitRatio(state.splitRatio - step);
      } else if (e.key === 'ArrowRight') {
        e.preventDefault();
        applySplitRatio(state.splitRatio + step);
      } else if (e.key === 'Home') {
        e.preventDefault();
        applySplitRatio(25);
      } else if (e.key === 'End') {
        e.preventDefault();
        applySplitRatio(75);
      }
    });

    // 双向同步滚动与行号槽跟随
    function releaseSyncLockSoon() {
      clearTimeout(state.syncLockTimer);
      state.syncLockTimer = setTimeout(function () {
        state.syncLock = null;
      }, 60);
    }

    addListener(textarea, 'scroll', function () {
      syncGutterScroll();
      if (!state.syncScroll || state.mode !== 'split') return;
      if (state.syncLock === 'preview') return;

      var srcMax = textarea.scrollHeight - textarea.clientHeight;
      var dstMax = previewPaneEl.scrollHeight - previewPaneEl.clientHeight;
      if (srcMax <= 0 || dstMax <= 0) return;

      state.syncLock = 'editor';
      previewPaneEl.scrollTop = (textarea.scrollTop / srcMax) * dstMax;
      releaseSyncLockSoon();
    }, { passive: true });

    addListener(previewPaneEl, 'scroll', function () {
      if (!state.syncScroll || state.mode !== 'split') return;
      if (state.syncLock === 'editor') return;

      var srcMax = previewPaneEl.scrollHeight - previewPaneEl.clientHeight;
      var dstMax = textarea.scrollHeight - textarea.clientHeight;
      if (srcMax <= 0 || dstMax <= 0) return;

      state.syncLock = 'preview';
      textarea.scrollTop = (previewPaneEl.scrollTop / srcMax) * dstMax;
      syncGutterScroll();
      releaseSyncLockSoon();
    }, { passive: true });

    // 拦截预览区锚点与链接点击，防止修改 window.location.hash 误触管理后台 SPA 路由离开编辑器。
    addListener(previewContentEl, 'click', function (e) {
      var link = e.target && e.target.closest ? e.target.closest('a[href]') : null;
      if (!link) return;
      var href = link.getAttribute('href') || '';
      if (!href) return;
      if (href.charAt(0) === '#') {
        e.preventDefault();
        var rawTarget = href.slice(1);
        if (!rawTarget) return;
        var decodedTarget = rawTarget;
        try {
          decodedTarget = decodeURIComponent(rawTarget);
        } catch (err) {}
        var anchored = previewContentEl.querySelectorAll('[id]');
        var targetEl = null;
        for (var k = 0; k < anchored.length; k++) {
          var candId = anchored[k].id;
          if (candId === rawTarget || candId === decodedTarget ||
              candId === 'zblog-md-preview-' + rawTarget || candId === 'zblog-md-preview-' + decodedTarget) {
            targetEl = anchored[k];
            break;
          }
        }
        if (targetEl) {
          var paneRect = previewPaneEl.getBoundingClientRect();
          var elRect = targetEl.getBoundingClientRect();
          var targetTop = previewPaneEl.scrollTop + (elRect.top - paneRect.top) - 12;
          previewPaneEl.scrollTo({
            top: Math.max(0, targetTop),
            behavior: prefersReducedMotion() ? 'auto' : 'smooth'
          });
        }
        return;
      }
      e.preventDefault();
      var safeTarget = API.safeURL ? API.safeURL(href) : '';
      if (safeTarget) {
        window.open(safeTarget, '_blank', 'noopener,noreferrer');
      }
    });

    // 智能输入、IME 处理、缩进、成对包裹、智能回车与快捷键
    addListener(textarea, 'compositionstart', function () {
      state.isComposing = true;
    });

    addListener(textarea, 'compositionend', function () {
      state.isComposing = false;
      recordTypingSnapshot('insertCompositionText');
      onContentMutated(false);
    });

    addListener(textarea, 'input', function (e) {
      if (state.isComposing || (e && e.isComposing)) {
        updateStats();
        scheduleGutterUpdate();
        return;
      }
      recordTypingSnapshot(e ? e.inputType : '');
      onContentMutated(false);
    });

    addListener(textarea, 'click', function () {
      updateStats();
      scheduleGutterUpdate();
    });

    addListener(textarea, 'keyup', function (e) {
      if (isIMEEvent(e)) return;
      updateStats();
      scheduleGutterUpdate();
    });

    function handleSmartEnter(e) {
      if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return false;
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;
      if (start !== end) return false;

      var val = textarea.value;
      var lineStart = val.lastIndexOf('\n', start - 1) + 1;
      var nextNl = val.indexOf('\n', start);
      var lineEnd = nextNl === -1 ? val.length : nextNl;
      var beforeCursor = val.slice(lineStart, start);
      var afterCursor = val.slice(start, lineEnd);

      // 1) 任务列表（优先于无序列表）
      var taskEmpty = beforeCursor.match(/^(\s*)([-*+])\s+\[[ xX]\]\s*$/) && afterCursor.trim() === '';
      if (taskEmpty) {
        e.preventDefault();
        replaceTextareaRange(lineStart, lineEnd, '', lineStart, lineStart);
        return true;
      }
      var taskItem = beforeCursor.match(/^(\s*)([-*+])\s+\[[ xX]\]\s+.*$/);
      if (taskItem) {
        e.preventDefault();
        var taskCont = '\n' + taskItem[1] + taskItem[2] + ' [ ] ';
        replaceTextareaRange(start, end, taskCont, start + taskCont.length, start + taskCont.length);
        return true;
      }

      // 2) 无序列表
      var ulEmpty = beforeCursor.match(/^(\s*)([-*+])\s+$/) && afterCursor.trim() === '';
      if (ulEmpty) {
        e.preventDefault();
        replaceTextareaRange(lineStart, lineEnd, '', lineStart, lineStart);
        return true;
      }
      var ulItem = beforeCursor.match(/^(\s*)([-*+])\s+.*$/);
      if (ulItem) {
        e.preventDefault();
        var ulCont = '\n' + ulItem[1] + ulItem[2] + ' ';
        replaceTextareaRange(start, end, ulCont, start + ulCont.length, start + ulCont.length);
        return true;
      }

      // 3) 有序列表（序号自动递增）
      var olEmpty = beforeCursor.match(/^(\s*)(\d+)\.\s+$/) && afterCursor.trim() === '';
      if (olEmpty) {
        e.preventDefault();
        replaceTextareaRange(lineStart, lineEnd, '', lineStart, lineStart);
        return true;
      }
      var olItem = beforeCursor.match(/^(\s*)(\d+)\.\s+.*$/);
      if (olItem) {
        e.preventDefault();
        var nextNum = parseInt(olItem[2], 10) + 1;
        var olCont = '\n' + olItem[1] + nextNum + '. ';
        replaceTextareaRange(start, end, olCont, start + olCont.length, start + olCont.length);
        return true;
      }

      // 4) 引用块
      var quoteEmpty = beforeCursor.match(/^(\s*(?:>\s*)+)$/) && afterCursor.trim() === '';
      if (quoteEmpty) {
        e.preventDefault();
        replaceTextareaRange(lineStart, lineEnd, '', lineStart, lineStart);
        return true;
      }
      var quoteLine = beforeCursor.match(/^(\s*(?:>\s*)+).*$/);
      if (quoteLine) {
        e.preventDefault();
        var qPrefix = quoteLine[1].replace(/\s*$/, '') + ' ';
        var qCont = '\n' + qPrefix;
        replaceTextareaRange(start, end, qCont, start + qCont.length, start + qCont.length);
        return true;
      }

      return false;
    }

    function handleTabIndent(e) {
      e.preventDefault();
      var val = textarea.value;
      var start = textarea.selectionStart;
      var end = textarea.selectionEnd;

      if (start === end && !e.shiftKey) {
        replaceTextareaRange(start, end, '  ', start + 2, start + 2);
        return;
      }

      var bounds = getLineBounds(val, start, end);
      var block = val.slice(bounds.start, bounds.end);
      var lines = block.split('\n');
      var firstDelta = 0;
      var totalDelta = 0;

      var nextLines = lines.map(function (line, idx) {
        if (!e.shiftKey) {
          if (idx === 0) firstDelta = 2;
          totalDelta += 2;
          return '  ' + line;
        }
        var removedMatch = line.match(/^(?: {1,2}|\t)/);
        var removed = removedMatch ? removedMatch[0].length : 0;
        if (idx === 0) firstDelta = -removed;
        totalDelta -= removed;
        return line.slice(removed);
      });

      var nextBlock = nextLines.join('\n');
      var newStart = Math.max(bounds.start, start + firstDelta);
      var newEnd = Math.max(newStart, end + totalDelta);
      if (start === end) newStart = newEnd;
      replaceTextareaRange(bounds.start, bounds.end, nextBlock, newStart, newEnd);
    }

    addListener(textarea, 'keydown', function (e) {
      if (isIMEEvent(e)) return;

      var mod = (e.metaKey || e.ctrlKey) && !e.altKey;
      var key = String(e.key || '').toLowerCase();

      if (mod) {
        if (!e.shiftKey && key === 'z') {
          e.preventDefault();
          undo();
          return;
        }
        if ((e.shiftKey && key === 'z') || (e.ctrlKey && !e.metaKey && !e.shiftKey && key === 'y')) {
          e.preventDefault();
          redo();
          return;
        }
        if (!e.shiftKey && key === 'b') {
          e.preventDefault();
          toggleInlineWrap('**', '加粗文本');
          return;
        }
        if (!e.shiftKey && key === 'i') {
          e.preventDefault();
          toggleInlineWrap('*', '斜体文本');
          return;
        }
        if (!e.shiftKey && key === 'k') {
          e.preventDefault();
          openLinkModal();
          return;
        }
        if (!e.shiftKey && key === 'e') {
          e.preventDefault();
          toggleInlineWrap('`', 'code');
          return;
        }
        if (e.shiftKey && key === 'x') {
          e.preventDefault();
          toggleInlineWrap('~~', '删除线文本');
          return;
        }
        if (e.shiftKey && key === 'c') {
          e.preventDefault();
          openCodeBlockModal();
          return;
        }
      }

      if (e.key === 'Tab') {
        handleTabIndent(e);
        return;
      }

      if (e.key === 'Enter') {
        handleSmartEnter(e);
        return;
      }

      if (!e.ctrlKey && !e.metaKey && !e.altKey &&
        textarea.selectionStart !== textarea.selectionEnd &&
        Object.prototype.hasOwnProperty.call(PAIR_WRAP_MAP, e.key)) {
        e.preventDefault();
        var pair = PAIR_WRAP_MAP[e.key];
        var s = textarea.selectionStart;
        var en = textarea.selectionEnd;
        var sel = textarea.value.slice(s, en);
        replaceTextareaRange(s, en, pair[0] + sel + pair[1], s + pair[0].length, en + pair[0].length);
      }
    });

    // 全局与编辑器内快捷键：Cmd/Ctrl+F、Cmd/Ctrl+S、Cmd/Ctrl+Enter、Esc
    addListener(document, 'keydown', function (e) {
      if (state.destroyed || isIMEEvent(e)) return;

      var modalRoot = document.getElementById('modal-root');
      var modalOpen = Boolean(modalRoot && modalRoot.children.length > 0);
      if (modalOpen) return;

      var targetInEditor = editorEl.contains(e.target) || editorEl.contains(document.activeElement);
      var mod = (e.metaKey || e.ctrlKey) && !e.altKey;
      var key = String(e.key || '').toLowerCase();

      if (mod && !e.shiftKey && key === 'f' && (targetInEditor || state.fullscreen)) {
        e.preventDefault();
        openFindBar();
        return;
      }
      if (mod && !e.shiftKey && key === 's') {
        e.preventDefault();
        if (typeof opts.onRequestSaveDraft === 'function') {
          opts.onRequestSaveDraft();
        }
        return;
      }
      if (mod && !e.shiftKey && key === 'enter' && (targetInEditor || state.fullscreen)) {
        e.preventDefault();
        if (typeof opts.onRequestPublish === 'function') {
          opts.onRequestPublish();
        }
        return;
      }

      if (e.key === 'Escape') {
        var fallbackOpen = editorEl.querySelector('.te-popover[data-popover-open="true"]');
        if (fallbackOpen) {
          e.preventDefault();
          closeAllPopovers();
          return;
        }
        if (supportsPopover) {
          try {
            if (editorEl.querySelector('.te-popover:popover-open')) {
              return;
            }
          } catch (_) {}
        }
        if (!findbarEl.hidden && (targetInEditor || state.fullscreen)) {
          e.preventDefault();
          closeFindBar();
          return;
        }
        if (state.fullscreen) {
          e.preventDefault();
          controller.setFullscreen(false);
        }
      }
    });

    // 粘贴文件与拖拽多格式附件上传
    function setUploadProgress(active, pct, indeterminate) {
      clearTimeout(state.uploadBarTimer);
      if (active) {
        uploadProgressEl.classList.add('is-active');
        uploadProgressEl.removeAttribute('aria-hidden');
        if (indeterminate) {
          uploadBarEl.removeAttribute('value');
        } else {
          uploadBarEl.max = 100;
          uploadBarEl.value = clamp(pct, 0, 100);
        }
      } else {
        uploadBarEl.max = 100;
        uploadBarEl.value = 100;
        state.uploadBarTimer = setTimeout(function () {
          if (state.destroyed) return;
          uploadProgressEl.classList.remove('is-active');
          uploadProgressEl.setAttribute('aria-hidden', 'true');
          uploadBarEl.value = 0;
        }, 260);
      }
    }

    async function uploadAndInsertFile(file) {
      if (!file) return;
      if (file.size === 0 && !file.name) return;
      var isImg = Boolean(file.type && file.type.startsWith('image/'));
      var safeName = (file.name || (isImg ? 'image' : 'file')).replace(/[\[\]\r\n]/g, '');
      var marker = isImg ? ('![正在上传 ' + safeName + '...]()') : ('[正在上传 ' + safeName + '...]()');
      var pos = textarea.selectionStart;
      var end = textarea.selectionEnd;
      syncPreEditSelection();
      var val = textarea.value;
      textarea.value = val.slice(0, pos) + marker + val.slice(end);
      textarea.setSelectionRange(pos + marker.length, pos + marker.length);
      onContentMutated(true);
      setUploadProgress(true, 0, false);

      try {
        var media = await API.uploadMediaFile(file, '', function (p) {
          if (state.destroyed) return;
          if (p.processing) {
            setUploadProgress(true, 100, true);
          } else {
            setUploadProgress(true, p.percent, !p.determinate);
          }
        });
        if (state.destroyed) return;
        setUploadProgress(false, 100, false);

        var md = API.buildMediaInsertMarkdown(media);
        var curVal = textarea.value;
        var idx = curVal.indexOf(marker);
        if (idx !== -1) {
          textarea.value = curVal.slice(0, idx) + md + curVal.slice(idx + marker.length);
          textarea.setSelectionRange(idx + md.length, idx + md.length);
        } else {
          textarea.value = curVal + '\n' + md;
        }
        pushActionSnapshot('action');
        onContentMutated(false);
        if (typeof opts.onMediaUploaded === 'function') {
          opts.onMediaUploaded(media);
        }
        var okMsg = API.isImageMedia(media) ? '图片上传完成并已插入' : '文件上传完成并已插入正文';
        API.toast(okMsg, 'success');
        announce(okMsg);
      } catch (err) {
        if (state.destroyed) return;
        setUploadProgress(false, 0, false);
        textarea.value = textarea.value.replace(marker, '');
        onContentMutated(false);
        API.toast((err && err.message) || '文件上传失败', 'error');
      }
    }

    async function uploadQueueFiles(fileList) {
      var list = Array.prototype.slice.call(fileList || []);
      for (var i = 0; i < list.length; i++) {
        if (state.destroyed) break;
        if (i > 0) {
          controller.insertText('\n');
        }
        await uploadAndInsertFile(list[i]);
      }
    }

    addListener(textarea, 'paste', function (e) {
      var cb = e.clipboardData;
      if (!cb) return;
      var pastedFiles = [];
      var items = cb.items;
      if (items) {
        for (var i = 0; i < items.length; i++) {
          if (items[i].kind === 'file') {
            var file = items[i].getAsFile();
            if (file) pastedFiles.push(file);
          }
        }
      }
      if (pastedFiles.length === 0 && cb.files && cb.files.length > 0) {
        pastedFiles = Array.prototype.slice.call(cb.files);
      }
      if (pastedFiles.length > 0) {
        e.preventDefault();
        uploadQueueFiles(pastedFiles);
      }
    });

    function hasDraggedFiles(e) {
      var types = e.dataTransfer && e.dataTransfer.types;
      if (!types) return false;
      for (var i = 0; i < types.length; i++) {
        if (types[i] === 'Files') return true;
      }
      return false;
    }

    addListener(writePaneEl, 'dragenter', function (e) {
      if (!hasDraggedFiles(e)) return;
      e.preventDefault();
      state.dragDepth++;
      writePaneEl.classList.add('drag-over');
    });

    addListener(writePaneEl, 'dragover', function (e) {
      if (!hasDraggedFiles(e)) return;
      e.preventDefault();
      writePaneEl.classList.add('drag-over');
    });

    addListener(writePaneEl, 'dragleave', function (e) {
      if (!hasDraggedFiles(e)) return;
      state.dragDepth = Math.max(0, state.dragDepth - 1);
      if (state.dragDepth === 0 || !writePaneEl.contains(e.relatedTarget)) {
        state.dragDepth = 0;
        writePaneEl.classList.remove('drag-over');
      }
    });

    addListener(writePaneEl, 'drop', function (e) {
      if (!hasDraggedFiles(e)) return;
      e.preventDefault();
      state.dragDepth = 0;
      writePaneEl.classList.remove('drag-over');
      var files = e.dataTransfer && e.dataTransfer.files;
      if (!files || files.length === 0) return;
      uploadQueueFiles(files);
    });

    // ResizeObserver 监听文本域尺寸变化并节流重算折行行号
    var resizeObserver = null;
    if (typeof ResizeObserver !== 'undefined') {
      resizeObserver = new ResizeObserver(function () {
        scheduleGutterUpdate();
      });
      resizeObserver.observe(textarea);
    } else {
      addListener(window, 'resize', scheduleGutterUpdate);
    }

    // 公开控制器实例
    var controller = {
      getValue: function () {
        return textarea.value;
      },

      setValue: function (str, setOpts) {
        var o = setOpts || {};
        var nextStr = String(str == null ? '' : str);
        textarea.value = nextStr;
        if (o.resetHistory) {
          history = [{ value: nextStr, selStart: 0, selEnd: 0 }];
          historyIndex = 0;
          lastActionType = 'init';
          updateHistoryButtons();
        } else {
          pushActionSnapshot('action');
        }
        updateStats();
        state.lastGutterKey = '';
        scheduleGutterUpdate();
        if (!o.silent) {
          emitChange();
        }
        if (state.mode !== 'edit') {
          triggerPreviewNow();
        }
      },

      insertText: function (str) {
        var text = String(str == null ? '' : str);
        var start = textarea.selectionStart;
        var end = textarea.selectionEnd;
        replaceTextareaRange(start, end, text, start + text.length, start + text.length);
      },

      insertImage: function (media) {
        if (!media || !media.url) return;
        var rawAlt = media.alt_text || media.alt ||
          (media.filename ? String(media.filename).replace(/\.[^.]+$/, '') : '') || '图片';
        var alt = String(rawAlt).replace(/[\[\]]/g, '');
        var md = '![' + alt + '](' + media.url + ')';
        controller.insertText(md);
      },

      insertVideo: function (videoOpts) {
        var md = API.buildVideoInsertMarkdown(videoOpts);
        if (!md) return;
        controller.insertText(md);
      },

      insertMedia: function (media, insertOpts) {
        var md = API.buildMediaInsertMarkdown(media, insertOpts);
        if (!md) return;
        controller.insertText(md);
      },

      focus: function () {
        textarea.focus();
      },

      jumpToHeading: function (headingText, headingId, occurrenceIndex) {
        // 预览区平滑滚动至对应锚点
        if (headingId) {
          var headingsInPreview = previewContentEl.querySelectorAll('h2[id], h3[id], h4[id], h5[id], h6[id]');
          var targetPreviewEl = null;
          for (var p = 0; p < headingsInPreview.length; p++) {
            var previewID = headingsInPreview[p].id;
            if (previewID === headingId || previewID === 'zblog-md-preview-' + headingId) {
              targetPreviewEl = headingsInPreview[p];
              break;
            }
          }
          if (targetPreviewEl && state.mode !== 'edit') {
            var paneRect = previewPaneEl.getBoundingClientRect();
            var elRect = targetPreviewEl.getBoundingClientRect();
            var targetTop = previewPaneEl.scrollTop + (elRect.top - paneRect.top) - 12;
            previewPaneEl.scrollTo({
              top: Math.max(0, targetTop),
              behavior: prefersReducedMotion() ? 'auto' : 'smooth'
            });
          }
        }

        // 源码区跳过代码围栏匹配 Markdown 标题行并滚动聚焦
        var allHeadings = parseMarkdownHeadings(textarea.value);
        if (allHeadings.length === 0) return;

        var targetNorm = normalizeHeadingText(headingText || '');
        var tocHeadings = allHeadings.filter(function (h) { return h.level >= 1 && h.level <= 4; });
        var sameTextHeadings = tocHeadings.filter(function (h) {
          return normalizeHeadingText(h.plainText) === targetNorm;
        });
        if (sameTextHeadings.length === 0) {
          sameTextHeadings = allHeadings.filter(function (h) {
            return normalizeHeadingText(h.plainText) === targetNorm;
          });
        }

        var matched = null;
        if (typeof occurrenceIndex === 'number' && occurrenceIndex >= 0) {
          if (sameTextHeadings[occurrenceIndex]) {
            matched = sameTextHeadings[occurrenceIndex];
          } else {
            var byTocIdx = tocHeadings[occurrenceIndex];
            if (byTocIdx && (!targetNorm || normalizeHeadingText(byTocIdx.plainText) === targetNorm)) {
              matched = byTocIdx;
            }
          }
        }
        if (!matched && sameTextHeadings.length > 0) {
          matched = sameTextHeadings[0];
        }
        if (!matched && typeof occurrenceIndex === 'number' && allHeadings[occurrenceIndex]) {
          matched = allHeadings[occurrenceIndex];
        }
        if (!matched) return;

        if (state.mode === 'preview') {
          setViewMode('split');
        }
        textarea.focus({ preventScroll: true });
        textarea.setSelectionRange(matched.startOffset, matched.endOffset);
        scrollTextareaToLine(matched.lineIndex);
        updateStats();
        scheduleGutterUpdate();
      },

      triggerPreviewNow: triggerPreviewNow,

      setFullscreen: function (bool) {
        var next = Boolean(bool);
        if (state.fullscreen === next) return;
        state.fullscreen = next;
        editorEl.classList.toggle('is-fullscreen', next);
        fullscreenToggleBtn.setAttribute('aria-pressed', next ? 'true' : 'false');
        fullscreenToggleBtn.innerHTML = ICONS.svg(next ? 'minimize-2' : 'maximize-2');
        fullscreenToggleBtn.title = next ? '退出全屏 (Esc)' : '全屏写作';
        fullscreenToggleBtn.setAttribute('aria-label', next ? '退出全屏' : '全屏写作');

        if (next) {
          state.prevBodyOverflow = document.body.style.overflow;
          document.body.style.overflow = 'hidden';
        } else {
          document.body.style.overflow = state.prevBodyOverflow || '';
        }

        state.lastGutterKey = '';
        scheduleGutterUpdate();
        announce(next ? '已进入全屏写作模式' : '已退出全屏写作模式');
      },

      isFullscreen: function () {
        return state.fullscreen;
      },

      setSavingState: function (bool) {
        state.saving = Boolean(bool);
        if (fsDraftBtn) fsDraftBtn.disabled = state.saving;
        if (fsPublishBtn) fsPublishBtn.disabled = state.saving;
      },

      setPublishLabel: function (label) {
        state.publishLabel = String(label || '发布');
        if (fsPublishBtn) {
          fsPublishBtn.innerHTML = ICONS.svg('check') + '<span>' + esc(state.publishLabel) + '</span>';
        }
      },

      destroy: function () {
        if (state.destroyed) return;
        if (state.fullscreen) {
          controller.setFullscreen(false);
        }
        state.destroyed = true;
        clearTimeout(state.previewTimer);
        clearTimeout(state.syncLockTimer);
        clearTimeout(state.uploadBarTimer);
        if (state.gutterRaf !== null) {
          window.cancelAnimationFrame(state.gutterRaf);
          state.gutterRaf = null;
        }
        if (state.previewAbort) {
          state.previewAbort.abort();
          state.previewAbort = null;
        }
        if (resizeObserver) {
          resizeObserver.disconnect();
          resizeObserver = null;
        }
        closeAllPopovers();
        for (var i = 0; i < cleanupFns.length; i++) {
          cleanupFns[i]();
        }
        cleanupFns = [];
        mountEl.innerHTML = '';
      }
    };

    // 初始化状态与首次渲染
    updateHistoryButtons();
    updateStats();
    scheduleGutterUpdate();
    triggerPreviewNow();

    return controller;
  }

  window.ZBlogMdEditor = {
    create: create
  };
})();
