(function () {
  'use strict';

  const {
    $, showError, parsePorts, escapeHTML, apiFetch,
    formatBytes, formatTime, displayState, stateBadgeClass, icons
  } = window.Hatchery;

  const params = new URLSearchParams(location.search);
  const serverId = (params.get('id') || '').trim();

  let server = null;
  let serverEgg = null;
  let activeTab = 'console';
  let prevState = null;
  let prevStatus = null;

  // Console state
  const LOG_PAGE_SIZE = 200;
  let ws = null;
  let wsGen = 0;
  let wsReconnectTimer = null;
  let decoder = null;
  let rawBuffer = '';
  let ansi = { bold: false, fg: null, bg: null };
  let currentLine = null;
  let oldestLogTs = '';
  let hasMoreLogs = false;
  let loadingOlderLogs = false;
  let historyBanner = null;
  const cmdHistory = [];
  let cmdIdx = -1;
  let cmdDraft = '';

  // Files & install log state
  let currentPath = '';
  let editorPath = null;
  let installLogTimer = null;

  const globalError = $('global-error');
  const serverTitle = $('server-title');
  const serverMeta = $('server-meta');
  const stateBadge = $('server-state-badge');
  const installBtn = $('install-action-btn');
  const tabButtons = document.querySelectorAll('.tab-btn[data-tab]');

  const wsStatus = $('ws-status');
  const consoleOut = $('console-output');
  const consoleInput = $('console-input');

  const filesUpBtn = $('files-up-btn');
  const filesRefreshBtn = $('files-refresh-btn');
  const filesBreadcrumb = $('files-breadcrumb');
  const filesUploadInput = $('files-upload-input');
  const folderUploadInput = $('folder-upload-input');
  const filesUploadBtn = $('files-upload-btn');
  const folderUploadBtn = $('folder-upload-btn');
  const filesTbody = $('files-tbody');
  const fileEditor = $('file-editor');
  const editorPathEl = $('editor-path');
  const editorTextarea = $('editor-textarea');
  const editorSaveBtn = $('editor-save-btn');
  const editorCloseBtn = $('editor-close-btn');

  const setName = $('set-name');
  const setImage = $('set-image');
  const setMemory = $('set-memory');
  const setPorts = $('set-ports');
  const setStop = $('set-stop');
  const setStartup = $('set-startup');
  const setVarsSection = $('set-vars-section');
  const setVars = $('set-vars');
  const setSaveBtn = $('set-save-btn');
  const setSaveRestartBtn = $('set-save-restart-btn');

  const installLogRefreshBtn = $('install-log-refresh-btn');
  const installLogStatus = $('install-log-status');
  const installLogPre = $('install-log-pre');

  const deleteModal = $('delete-modal');
  const deleteModalFiles = $('delete-modal-files');
  const deleteModalConfirm = $('delete-modal-confirm');

  // Wire static icons
  $('btn-start').innerHTML = icons.play;
  $('btn-stop').innerHTML = icons.stop;
  $('btn-restart').innerHTML = icons.restart;
  installBtn.innerHTML = icons.download;
  $('btn-delete').innerHTML = icons.trash;
  $('console-send-btn').innerHTML = icons.send;
  filesUpBtn.innerHTML = icons.arrowUp;
  filesRefreshBtn.innerHTML = icons.refresh;
  filesUploadBtn.innerHTML = icons.upload + ' Files';
  folderUploadBtn.innerHTML = icons.folderUpload + ' Folder';
  editorSaveBtn.innerHTML = icons.save + ' Save';
  editorCloseBtn.innerHTML = icons.close;
  installLogRefreshBtn.innerHTML = icons.refresh;

  if (!serverId) {
    showError(globalError, 'No server ID specified.');
    serverTitle.textContent = 'Invalid Server';
    return;
  }

  document.title = serverId + ' — Hatchery';

  function updateInstallButtonLabel() {
    const label = server && server.state === 'not_installed' ? 'Install' : 'Reinstall';
    installBtn.title = label;
    installBtn.setAttribute('aria-label', label);
  }

  async function loadServer() {
    try {
      server = await apiFetch(`/api/servers/${encodeURIComponent(serverId)}`);
      showError(globalError, '');
      serverTitle.textContent = server.name || server.id;
      document.title = (server.name || server.id) + ' — Hatchery';
      const ports = Array.isArray(server.ports) && server.ports.length ? ' • ports: ' + server.ports.join(', ') : '';
      serverMeta.textContent = `${server.id} • ${server.egg} • ${server.dir}${ports}`;
      stateBadge.textContent = displayState(server.status);
      stateBadge.className = stateBadgeClass(server.status);
      updateInstallButtonLabel();

      if (prevState === 'installing' && server.state !== 'installing') loadInstallLog();
      if (prevStatus && prevStatus !== 'running' && server.status === 'running' && (!ws || ws.readyState !== WebSocket.OPEN)) {
        connectConsole();
      }
      prevState = server.state;
      prevStatus = server.status;
      updateInstallLogPolling();
    } catch (err) {
      showError(globalError, 'Failed to load server: ' + err.message);
    }
  }

  // --- Lifecycle buttons ---
  document.querySelectorAll('button[data-action]').forEach(btn => {
    btn.addEventListener('click', async () => {
      const action = btn.dataset.action;
      if (action === 'delete') {
        $('delete-modal-name').textContent = server ? `${server.name || server.id} (${server.id})` : serverId;
        $('delete-modal-dir').textContent = server ? server.dir : '';
        deleteModalFiles.checked = false;
        deleteModal.classList.remove('hidden');
        return;
      }
      if (action === 'reinstall' && server && server.state !== 'not_installed') {
        if (!confirm(`Reinstall "${serverId}"? This stops the server and re-runs the egg install script.`)) return;
      }
      btn.disabled = true;
      showError(globalError, '');
      try {
        await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/${action}`, { method: 'POST' });
        await loadServer();
        if (action === 'reinstall') switchTab('install-log');
        else if ((action === 'start' || action === 'restart') && activeTab === 'console') connectConsole();
      } catch (err) {
        showError(globalError, `${action} failed: ${err.message}`);
      } finally {
        btn.disabled = false;
      }
    });
  });

  $('delete-modal-cancel').addEventListener('click', () => deleteModal.classList.add('hidden'));
  deleteModal.addEventListener('click', (evt) => {
    if (evt.target === deleteModal) deleteModal.classList.add('hidden');
  });
  deleteModalConfirm.addEventListener('click', async () => {
    deleteModalConfirm.disabled = true;
    try {
      await apiFetch(`/api/servers/${encodeURIComponent(serverId)}?files=${deleteModalFiles.checked}`, { method: 'DELETE' });
      location.href = '/';
    } catch (err) {
      showError(globalError, 'Delete failed: ' + err.message);
      deleteModalConfirm.disabled = false;
    }
  });

  // --- Tabs ---
  function switchTab(tab) {
    activeTab = tab;
    tabButtons.forEach(btn => btn.classList.toggle('active', btn.dataset.tab === tab));
    $('tab-console').classList.toggle('hidden', tab !== 'console');
    $('tab-files').classList.toggle('hidden', tab !== 'files');
    $('tab-settings').classList.toggle('hidden', tab !== 'settings');
    $('tab-install-log').classList.toggle('hidden', tab !== 'install-log');

    if (tab === 'files') loadFiles();
    if (tab === 'settings') loadSettings();
    if (tab === 'install-log') {
      loadInstallLog();
      updateInstallLogPolling();
    }
  }

  tabButtons.forEach(btn => btn.addEventListener('click', () => switchTab(btn.dataset.tab)));

  // --- Console (ANSI SGR -> HTML) ---
  const ANSI_STD = ['#1e1e1e', '#cd3131', '#0dbc79', '#e5e510', '#2472c8', '#bc3fbc', '#11a8cd', '#e5e5e5'];
  const ANSI_BRIGHT = ['#666666', '#f14c4c', '#23d18b', '#f5f543', '#3b8eea', '#d670d6', '#29b8db', '#ffffff'];

  function ansi256(n) {
    if (Number.isNaN(n) || n < 0 || n > 255) return null;
    if (n < 8) return ANSI_STD[n];
    if (n < 16) return ANSI_BRIGHT[n - 8];
    if (n < 232) {
      const idx = n - 16;
      const ch = v => (v === 0 ? 0 : 55 + v * 40);
      return `rgb(${ch(Math.floor(idx / 36))},${ch(Math.floor((idx % 36) / 6))},${ch(idx % 6)})`;
    }
    const g = 8 + (n - 232) * 10;
    return `rgb(${g},${g},${g})`;
  }

  function applySGRState(state, str) {
    const codes = str === '' ? [0] : str.split(';').map(s => (s === '' ? 0 : parseInt(s, 10)));
    for (let i = 0; i < codes.length; i++) {
      const c = codes[i];
      if (Number.isNaN(c)) continue;
      if (c === 0) { state.bold = false; state.fg = null; state.bg = null; }
      else if (c === 1) state.bold = true;
      else if (c === 22) state.bold = false;
      else if (c >= 30 && c <= 37) state.fg = ANSI_STD[c - 30];
      else if (c >= 90 && c <= 97) state.fg = ANSI_BRIGHT[c - 90];
      else if (c === 39) state.fg = null;
      else if (c >= 40 && c <= 47) state.bg = ANSI_STD[c - 40];
      else if (c >= 100 && c <= 107) state.bg = ANSI_BRIGHT[c - 100];
      else if (c === 49) state.bg = null;
      else if (c === 38 || c === 48) {
        const key = c === 38 ? 'fg' : 'bg';
        const mode = codes[i + 1];
        if (mode === 5 && i + 2 < codes.length) {
          state[key] = ansi256(codes[i + 2]);
          i += 2;
        } else if (mode === 2 && i + 4 < codes.length) {
          const clamp = v => Math.max(0, Math.min(255, v || 0));
          state[key] = `rgb(${clamp(codes[i + 2])},${clamp(codes[i + 3])},${clamp(codes[i + 4])})`;
          i += 4;
        }
      }
    }
  }

  function appendStyledTo(lineEl, state, text) {
    if (!text) return;
    const escaped = escapeHTML(text);
    if (!state.bold && !state.fg && !state.bg) {
      lineEl.insertAdjacentHTML('beforeend', escaped);
      return;
    }
    const css = [
      state.bold ? 'font-weight:bold' : '',
      state.fg ? 'color:' + state.fg : '',
      state.bg ? 'background-color:' + state.bg : ''
    ].filter(Boolean).join(';');
    lineEl.insertAdjacentHTML('beforeend', `<span style="${css}">${escaped}</span>`);
  }

  function renderAnsiFragment(text) {
    const frag = document.createDocumentFragment();
    if (!text) return frag;
    const state = { bold: false, fg: null, bg: null };
    let lineEl = null;

    const getLine = () => {
      if (!lineEl) {
        lineEl = document.createElement('div');
        lineEl.className = 'console-line';
        frag.appendChild(lineEl);
      }
      return lineEl;
    };

    const flush = (seg) => {
      let pos = 0;
      while (pos < seg.length) {
        const nl = seg.indexOf('\n', pos);
        if (nl === -1) {
          appendStyledTo(getLine(), state, seg.slice(pos).replace(/\r/g, ''));
          break;
        }
        appendStyledTo(getLine(), state, seg.slice(pos, nl).replace(/\r/g, ''));
        getLine();
        lineEl = null;
        pos = nl + 1;
      }
    };

    let i = 0;
    let start = 0;
    while (i < text.length) {
      if (text.charCodeAt(i) !== 0x1b) { i++; continue; }
      if (i > start) flush(text.slice(start, i));
      if (i + 1 >= text.length) { start = text.length; break; }
      const next = text[i + 1];
      if (next === '[') {
        let j = i + 2;
        while (j < text.length && !(text.charCodeAt(j) >= 0x40 && text.charCodeAt(j) <= 0x7e)) j++;
        if (j >= text.length) { start = text.length; break; }
        if (text[j] === 'm') applySGRState(state, text.slice(i + 2, j));
        i = start = j + 1;
      } else if (next === ']') {
        let j = i + 2;
        while (j < text.length) {
          if (text.charCodeAt(j) === 0x07) { j += 1; break; }
          if (text.charCodeAt(j) === 0x1b && j + 1 < text.length && text[j + 1] === '\\') { j += 2; break; }
          j++;
        }
        i = start = j;
      } else {
        i = start = i + 2;
      }
    }
    if (start < text.length) flush(text.slice(start));
    return frag;
  }

  function ensureLine() {
    if (!currentLine) {
      currentLine = document.createElement('div');
      currentLine.className = 'console-line';
      consoleOut.appendChild(currentLine);
    }
    return currentLine;
  }

  function writeStyled(text) {
    if (!text) return;
    appendStyledTo(ensureLine(), ansi, text);
  }

  function isNearBottom(el) {
    return el.scrollHeight - el.scrollTop - el.clientHeight < 36;
  }

  function appendConsole(chunk) {
    if (!chunk) return;
    const stick = isNearBottom(consoleOut);
    const s = rawBuffer + chunk;
    rawBuffer = '';

    let i = 0;
    let textStart = 0;

    function flush(end) {
      if (end <= textStart) return;
      const seg = s.slice(textStart, end);
      let pos = 0;
      while (pos < seg.length) {
        const nl = seg.indexOf('\n', pos);
        if (nl === -1) {
          writeStyled(seg.slice(pos).replace(/\r/g, ''));
          break;
        }
        writeStyled(seg.slice(pos, nl).replace(/\r/g, ''));
        ensureLine();
        currentLine = null;
        pos = nl + 1;
      }
    }

    while (i < s.length) {
      if (s.charCodeAt(i) !== 0x1b) { i++; continue; }
      flush(i);
      if (i + 1 >= s.length) { rawBuffer = s.slice(i); textStart = s.length; break; }
      const next = s[i + 1];
      if (next === '[') {
        let j = i + 2;
        while (j < s.length && !(s.charCodeAt(j) >= 0x40 && s.charCodeAt(j) <= 0x7e)) j++;
        if (j >= s.length) { rawBuffer = s.slice(i); textStart = s.length; break; }
        if (s[j] === 'm') applySGRState(ansi, s.slice(i + 2, j));
        i = textStart = j + 1;
      } else if (next === ']') {
        let j = i + 2;
        let closed = false;
        while (j < s.length) {
          if (s.charCodeAt(j) === 0x07) { j += 1; closed = true; break; }
          if (s.charCodeAt(j) === 0x1b && j + 1 < s.length && s[j + 1] === '\\') { j += 2; closed = true; break; }
          j++;
        }
        if (!closed) { rawBuffer = s.slice(i); textStart = s.length; break; }
        i = textStart = j;
      } else {
        i = textStart = i + 2;
      }
    }

    if (textStart < s.length) {
      if (s.endsWith('\r')) { flush(s.length - 1); rawBuffer = '\r'; }
      else flush(s.length);
    }
    if (stick) consoleOut.scrollTop = consoleOut.scrollHeight;
  }

  function updateHistoryBanner(text) {
    if (!historyBanner) {
      historyBanner = document.createElement('div');
      historyBanner.className = 'console-history-status hidden';
      consoleOut.prepend(historyBanner);
    }
    if (!text) {
      historyBanner.classList.add('hidden');
      historyBanner.textContent = '';
    } else {
      historyBanner.textContent = text;
      historyBanner.classList.remove('hidden');
    }
  }

  function clearConsole() {
    consoleOut.innerHTML = '';
    historyBanner = null;
    currentLine = null;
    rawBuffer = '';
    oldestLogTs = '';
    hasMoreLogs = false;
    loadingOlderLogs = false;
    ansi = { bold: false, fg: null, bg: null };
  }

  function setWsStatus(text, cls) {
    wsStatus.textContent = text;
    wsStatus.className = 'badge' + (cls ? ' ' + cls : '');
  }

  function disconnectConsole() {
    wsGen++;
    if (wsReconnectTimer) { clearTimeout(wsReconnectTimer); wsReconnectTimer = null; }
    if (ws) {
      const old = ws;
      ws = null;
      old.onopen = old.onmessage = old.onerror = old.onclose = null;
      try { old.close(); } catch (_) {}
    }
    setWsStatus('disconnected', '');
  }

  async function loadOlderLogs() {
    if (!hasMoreLogs || loadingOlderLogs || !oldestLogTs) return;
    const gen = wsGen;
    loadingOlderLogs = true;
    updateHistoryBanner('Loading older logs...');
    try {
      const page = await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/logs?before=${encodeURIComponent(oldestLogTs)}&limit=${LOG_PAGE_SIZE}`);
      if (gen !== wsGen) return;
      if (page && page.raw) {
        const prevHeight = consoleOut.scrollHeight;
        const prevTop = consoleOut.scrollTop;
        const frag = renderAnsiFragment(page.raw);
        if (historyBanner && historyBanner.parentNode === consoleOut) {
          historyBanner.after(frag);
        } else {
          consoleOut.prepend(frag);
        }
        consoleOut.scrollTop = consoleOut.scrollHeight - prevHeight + prevTop;
      }
      oldestLogTs = (page && page.oldest) || '';
      hasMoreLogs = Boolean(page && page.has_more && oldestLogTs);
      updateHistoryBanner(hasMoreLogs ? 'Scroll up to load older logs' : 'Beginning of logs');
    } catch (_) {
      updateHistoryBanner('Failed to load older logs — scroll up to retry');
    } finally {
      loadingOlderLogs = false;
    }
  }

  consoleOut.addEventListener('scroll', () => {
    if (consoleOut.scrollTop <= 24 && hasMoreLogs && !loadingOlderLogs) {
      loadOlderLogs();
    }
  });

  async function connectConsole() {
    disconnectConsole();
    clearConsole();
    const gen = wsGen;
    decoder = new TextDecoder('utf-8');
    setWsStatus('connecting...', 'badge-warn');

    let since = '';
    try {
      const page = await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/logs?limit=${LOG_PAGE_SIZE}`);
      if (gen !== wsGen) return;
      if (page && page.raw) {
        updateHistoryBanner(page.has_more ? 'Scroll up to load older logs' : '');
        consoleOut.appendChild(renderAnsiFragment(page.raw));
        consoleOut.scrollTop = consoleOut.scrollHeight;
      }
      oldestLogTs = (page && page.oldest) || '';
      hasMoreLogs = Boolean(page && page.has_more && oldestLogTs);
      since = (page && page.newest) || '';
    } catch (_) {}

    if (gen !== wsGen) return;
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const qs = since ? `?since=${encodeURIComponent(since)}` : '';
    const sock = new WebSocket(`${proto}//${location.host}/api/servers/${encodeURIComponent(serverId)}/console${qs}`);
    sock.binaryType = 'arraybuffer';
    ws = sock;

    sock.onopen = () => { if (gen === wsGen) setWsStatus('connected', 'badge-ok'); };
    sock.onmessage = (evt) => {
      if (gen !== wsGen) return;
      if (evt.data instanceof ArrayBuffer) appendConsole(decoder.decode(evt.data, { stream: true }));
      else if (typeof evt.data === 'string') appendConsole(evt.data);
    };
    sock.onerror = () => { if (gen === wsGen) setWsStatus('error', 'badge-err'); };
    sock.onclose = (evt) => {
      if (gen !== wsGen) return;
      if (decoder) { const rem = decoder.decode(); if (rem) appendConsole(rem); }
      ws = null;
      if (evt.code === 1000) {
        setWsStatus(evt.reason || 'stopped', '');
        return;
      }
      setWsStatus('reconnecting in 2s...', 'badge-warn');
      wsReconnectTimer = setTimeout(() => { if (gen === wsGen) connectConsole(); }, 2000);
    };
  }

  $('console-form').addEventListener('submit', (evt) => {
    evt.preventDefault();
    const cmd = consoleInput.value;
    if (!cmd.trim()) return;
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      appendConsole('\n[hatchery] console is not connected\n');
      return;
    }
    ws.send(cmd);
    if (cmdHistory[cmdHistory.length - 1] !== cmd) {
      cmdHistory.push(cmd);
      if (cmdHistory.length > 50) cmdHistory.shift();
    }
    cmdIdx = -1;
    cmdDraft = '';
    consoleInput.value = '';
  });

  consoleInput.addEventListener('keydown', (evt) => {
    if (evt.key === 'ArrowUp' && cmdHistory.length) {
      evt.preventDefault();
      if (cmdIdx === -1) { cmdDraft = consoleInput.value; cmdIdx = cmdHistory.length - 1; }
      else if (cmdIdx > 0) cmdIdx--;
      consoleInput.value = cmdHistory[cmdIdx];
    } else if (evt.key === 'ArrowDown' && cmdIdx !== -1) {
      evt.preventDefault();
      if (cmdIdx < cmdHistory.length - 1) consoleInput.value = cmdHistory[++cmdIdx];
      else { cmdIdx = -1; consoleInput.value = cmdDraft; }
    }
  });

  // --- Files ---
  const joinPath = (base, name) => (base ? base + '/' + name : name);

  function renderBreadcrumb() {
    filesBreadcrumb.innerHTML = '';
    const addCrumb = (label, target) => {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.textContent = label;
      btn.addEventListener('click', () => { currentPath = target; loadFiles(); });
      filesBreadcrumb.appendChild(btn);
    };
    addCrumb('/', '');
    let acc = '';
    for (const part of currentPath.split('/').filter(Boolean)) {
      acc = acc ? acc + '/' + part : part;
      const sep = document.createElement('span');
      sep.className = 'muted';
      sep.textContent = '/';
      filesBreadcrumb.appendChild(sep);
      addCrumb(part, acc);
    }
  }

  async function loadFiles() {
    renderBreadcrumb();
    filesUpBtn.disabled = !currentPath;
    try {
      const list = await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/files?path=${encodeURIComponent(currentPath)}`);
      if (!list.length) {
        filesTbody.innerHTML = '<tr><td colspan="4" class="empty-cell">This folder is empty.</td></tr>';
        return;
      }
      filesTbody.innerHTML = list.map(entry => {
        const full = joinPath(currentPath, entry.name);
        const pathAttr = escapeHTML(full);
        const name = escapeHTML(entry.name);
        const isZip = !entry.is_dir && entry.name.toLowerCase().endsWith('.zip');
        const dlHref = `/api/servers/${encodeURIComponent(serverId)}/files/download?path=${encodeURIComponent(full)}`;
        const dlTitle = entry.is_dir ? 'Download folder as .zip' : 'Download file';
        return `
          <tr>
            <td>
              <button type="button" class="file-link ${entry.is_dir ? 'dir-link' : ''}" data-file-action="${entry.is_dir ? 'cd' : 'edit'}" data-path="${pathAttr}" title="${name}">
                ${entry.is_dir ? icons.folder : icons.file}<span>${entry.is_dir ? name + '/' : name}</span>
              </button>
            </td>
            <td class="col-size mono muted">${entry.is_dir ? '—' : escapeHTML(formatBytes(entry.size))}</td>
            <td class="col-mod muted">${escapeHTML(formatTime(entry.mod_time))}</td>
            <td class="col-actions">
              <div class="actions-cell">
                ${isZip ? `<button type="button" class="btn-icon" data-file-action="unzip" data-path="${pathAttr}" title="Unzip" aria-label="Unzip">${icons.unzip}</button>` : ''}
                <a class="btn btn-icon" href="${dlHref}" download title="${dlTitle}" aria-label="${dlTitle}">${icons.download}</a>
                <button type="button" class="btn-icon btn-danger" data-file-action="delete" data-path="${pathAttr}" title="Delete" aria-label="Delete">${icons.trash}</button>
              </div>
            </td>
          </tr>
        `;
      }).join('');
    } catch (err) {
      showError(globalError, 'Failed to load files: ' + err.message);
      filesTbody.innerHTML = '<tr><td colspan="4" class="empty-cell">Unable to load files.</td></tr>';
    }
  }

  filesUpBtn.addEventListener('click', () => {
    const parts = currentPath.split('/').filter(Boolean);
    parts.pop();
    currentPath = parts.join('/');
    loadFiles();
  });

  filesRefreshBtn.addEventListener('click', () => { showError(globalError, ''); loadFiles(); });

  async function uploadList(fileList) {
    if (!fileList || !fileList.length) return;
    const fd = new FormData();
    for (const f of fileList) fd.append('file', f, f.webkitRelativePath || f.name);
    filesUploadBtn.disabled = folderUploadBtn.disabled = true;
    showError(globalError, '');
    try {
      await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/files/upload?path=${encodeURIComponent(currentPath)}`, {
        method: 'POST',
        body: fd
      });
      await loadFiles();
    } catch (err) {
      showError(globalError, 'Upload failed: ' + err.message);
    } finally {
      filesUploadBtn.disabled = folderUploadBtn.disabled = false;
    }
  }

  filesUploadBtn.addEventListener('click', () => { filesUploadInput.value = ''; filesUploadInput.click(); });
  folderUploadBtn.addEventListener('click', () => { folderUploadInput.value = ''; folderUploadInput.click(); });
  filesUploadInput.addEventListener('change', () => uploadList(filesUploadInput.files));
  folderUploadInput.addEventListener('change', () => uploadList(folderUploadInput.files));

  filesTbody.addEventListener('click', async (evt) => {
    const btn = evt.target.closest('button[data-file-action]');
    if (!btn) return;
    const { fileAction: action, path } = btn.dataset;
    if (action === 'cd') {
      currentPath = path;
      showError(globalError, '');
      return loadFiles();
    }
    if (action === 'edit') {
      showError(globalError, '');
      try {
        const content = await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/files/content?path=${encodeURIComponent(path)}`);
        editorPath = path;
        editorPathEl.textContent = '/' + path;
        editorTextarea.value = String(content);
        fileEditor.classList.remove('hidden');
      } catch (err) {
        showError(globalError, 'Failed to open file: ' + err.message);
      }
      return;
    }
    if (action === 'unzip') {
      btn.disabled = true;
      showError(globalError, '');
      try {
        await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/files/unzip?path=${encodeURIComponent(path)}`, { method: 'POST' });
        await loadFiles();
      } catch (err) {
        showError(globalError, 'Unzip failed: ' + err.message);
      } finally {
        btn.disabled = false;
      }
      return;
    }
    if (action === 'delete') {
      if (!confirm(`Delete "${path}"?`)) return;
      btn.disabled = true;
      showError(globalError, '');
      try {
        await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/files?path=${encodeURIComponent(path)}`, { method: 'DELETE' });
        if (editorPath === path) { editorPath = null; fileEditor.classList.add('hidden'); }
        await loadFiles();
      } catch (err) {
        showError(globalError, 'Delete failed: ' + err.message);
      } finally {
        btn.disabled = false;
      }
    }
  });

  editorSaveBtn.addEventListener('click', async () => {
    if (!editorPath) return;
    editorSaveBtn.disabled = true;
    showError(globalError, '');
    try {
      await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/files/content?path=${encodeURIComponent(editorPath)}`, {
        method: 'POST',
        headers: { 'Content-Type': 'text/plain; charset=utf-8' },
        body: editorTextarea.value
      });
      await loadFiles();
    } catch (err) {
      showError(globalError, 'Save failed: ' + err.message);
    } finally {
      editorSaveBtn.disabled = false;
    }
  });

  editorCloseBtn.addEventListener('click', () => {
    editorPath = null;
    fileEditor.classList.add('hidden');
  });

  // --- Settings ---
  async function loadSettings() {
    if (!server) await loadServer();
    if (!server) return;
    showError(globalError, '');

    if (!serverEgg && server.egg) {
      try {
        const list = await apiFetch('/api/eggs');
        if (Array.isArray(list)) serverEgg = list.find(e => e.id === server.egg) || null;
      } catch (_) {}
    }

    setName.value = server.name || '';
    setMemory.value = server.memory_mb != null ? String(server.memory_mb) : '0';
    setPorts.value = Array.isArray(server.ports) ? server.ports.join(', ') : '';
    setStop.value = server.stop_cmd || '';
    setStartup.value = server.startup || '';

    setImage.innerHTML = '';
    const seen = new Set();
    if (serverEgg && serverEgg.docker_images) {
      for (const [label, img] of Object.entries(serverEgg.docker_images)) {
        const opt = document.createElement('option');
        opt.value = img;
        opt.textContent = `${label} — ${img}`;
        setImage.appendChild(opt);
        seen.add(img);
      }
    }
    if (server.image && !seen.has(server.image)) {
      const opt = document.createElement('option');
      opt.value = opt.textContent = server.image;
      setImage.appendChild(opt);
    }
    setImage.value = server.image || '';

    setVars.innerHTML = '';
    const srvVars = server.vars || {};
    const eggVars = serverEgg && Array.isArray(serverEgg.variables) ? serverEgg.variables : [];
    const added = new Set();

    const addVar = (key, title, desc, val) => {
      added.add(key);
      const field = document.createElement('div');
      field.className = 'field';
      const id = 'set-var-' + key;
      field.innerHTML = `
        <label for="${escapeHTML(id)}">${escapeHTML(title || key)} <code class="muted">${escapeHTML(key)}</code></label>
        <input type="text" id="${escapeHTML(id)}" data-env-var="${escapeHTML(key)}">
        ${desc ? `<span class="help">${escapeHTML(desc)}</span>` : ''}
      `;
      field.querySelector('input').value = val != null ? val : '';
      setVars.appendChild(field);
    };

    for (const v of eggVars) {
      const val = Object.prototype.hasOwnProperty.call(srvVars, v.env_variable) ? srvVars[v.env_variable] : v.default_value;
      addVar(v.env_variable, v.name, v.description, val);
    }
    for (const [k, v] of Object.entries(srvVars)) {
      if (!added.has(k)) addVar(k, k, '', v);
    }
    setVarsSection.classList.toggle('hidden', !added.size);
  }

  async function saveSettings(andRestart) {
    showError(globalError, '');
    const vars = {};
    for (const input of setVars.querySelectorAll('input[data-env-var]')) {
      vars[input.dataset.envVar] = input.value;
    }

    const mem = parseInt(setMemory.value, 10);
    const payload = {
      name: setName.value.trim(),
      image: setImage.value,
      memory_mb: Number.isNaN(mem) ? 0 : mem,
      ports: parsePorts(setPorts.value),
      stop_cmd: setStop.value,
      startup: setStartup.value,
      vars
    };

    setSaveBtn.disabled = setSaveRestartBtn.disabled = true;
    try {
      await apiFetch(`/api/servers/${encodeURIComponent(serverId)}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload)
      });
      await loadServer();
      if (andRestart) {
        await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/restart`, { method: 'POST' });
        await loadServer();
        switchTab('console');
        connectConsole();
      }
    } catch (err) {
      showError(globalError, 'Save failed: ' + err.message);
    } finally {
      setSaveBtn.disabled = setSaveRestartBtn.disabled = false;
    }
  }

  $('settings-form').addEventListener('submit', (evt) => { evt.preventDefault(); saveSettings(false); });
  setSaveRestartBtn.addEventListener('click', () => saveSettings(true));

  // --- Install Log ---
  async function loadInstallLog() {
    try {
      const text = await apiFetch(`/api/servers/${encodeURIComponent(serverId)}/install-log`);
      const stick = isNearBottom(installLogPre);
      installLogPre.textContent = text || 'No install log yet.';
      if (stick) installLogPre.scrollTop = installLogPre.scrollHeight;
      installLogStatus.textContent = server && server.state === 'installing'
        ? 'Installing... (polling every 2s)'
        : 'Updated ' + new Date().toLocaleTimeString();
    } catch (err) {
      showError(globalError, 'Failed to load install log: ' + err.message);
    }
  }

  function updateInstallLogPolling() {
    const polling = server && server.state === 'installing';
    if (polling && !installLogTimer) installLogTimer = setInterval(loadInstallLog, 2000);
    else if (!polling && installLogTimer) { clearInterval(installLogTimer); installLogTimer = null; }
  }

  installLogRefreshBtn.addEventListener('click', loadInstallLog);

  // --- Live SSE Updates ---
  function connectEvents() {
    const es = new EventSource('/api/events');
    es.onmessage = (evt) => {
      try {
        const ev = JSON.parse(evt.data);
        if (!ev || ev.id !== serverId) return;
        if (ev.deleted) { location.href = '/'; return; }
        if (!server) return loadServer();

        if (ev.state) {
          server.state = ev.state;
          updateInstallButtonLabel();
          if (prevState === 'installing' && server.state !== 'installing') loadInstallLog();
          prevState = server.state;
          updateInstallLogPolling();
        }
        if (ev.status) {
          const oldStatus = server.status;
          server.status = ev.status;
          stateBadge.textContent = displayState(server.status);
          stateBadge.className = stateBadgeClass(server.status);
          if (oldStatus !== 'running' && server.status === 'running' && (!ws || ws.readyState !== WebSocket.OPEN)) {
            connectConsole();
          }
          prevStatus = server.status;
        }
      } catch (_) {}
    };
    window.addEventListener('beforeunload', () => es.close());
  }

  // --- Init ---
  window.addEventListener('beforeunload', disconnectConsole);
  const initialTab = params.get('tab');
  if (initialTab === 'files' || initialTab === 'settings' || initialTab === 'install-log') {
    switchTab(initialTab);
  }
  loadServer();
  connectConsole();
  connectEvents();
})();
