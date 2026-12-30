(function () {
  'use strict';

  const $ = (id) => document.getElementById(id);

  function showError(el, msg) {
    if (!msg) {
      el.classList.add('hidden');
      el.textContent = '';
      return;
    }
    el.textContent = msg;
    el.className = 'banner banner-error';
    el.classList.remove('hidden');
  }

  function parsePorts(raw) {
    return (raw || '').split(',').map(s => parseInt(s.trim(), 10)).filter(n => n > 0);
  }

  function escapeHTML(str) {
    return String(str == null ? '' : str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  async function apiFetch(url, options) {
    const res = await fetch(url, options);
    if (res.status === 401 && location.pathname !== '/login.html') {
      location.href = '/login.html';
      throw new Error('unauthorized');
    }
    const contentType = res.headers.get('Content-Type') || '';
    if (!res.ok) {
      let errMsg = res.status + ' ' + res.statusText;
      if (contentType.includes('application/json')) {
        try {
          const data = await res.json();
          if (data && data.error) errMsg = data.error;
        } catch (_) {}
      } else {
        try {
          const txt = await res.text();
          if (txt) errMsg = txt;
        } catch (_) {}
      }
      throw new Error(errMsg);
    }
    if (contentType.includes('application/json')) {
      return res.json();
    }
    return res.text();
  }

  function formatBytes(bytes) {
    if (bytes == null || isNaN(bytes)) return '';
    if (bytes < 1024) return bytes + ' B';
    const units = ['KB', 'MB', 'GB', 'TB'];
    let val = bytes / 1024;
    let idx = 0;
    while (val >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx++;
    }
    return val.toFixed(val >= 100 ? 0 : 1) + ' ' + units[idx];
  }

  function formatTime(iso) {
    return iso ? new Date(iso).toLocaleString() : '';
  }

  function displayState(status) {
    return status === 'running' ? 'running' : 'stopped';
  }

  function stateBadgeClass(status) {
    return status === 'running' ? 'badge badge-ok' : 'badge badge-err';
  }

  function svg(paths) {
    return `<svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${paths}</svg>`;
  }

  const icons = {
    play: svg('<polygon points="6 4 20 12 6 20 6 4"/>'),
    stop: svg('<rect x="5" y="5" width="14" height="14" rx="1"/>'),
    kill: svg('<polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2"/>'),
    restart: svg('<path d="M21 12a9 9 0 1 1-2.64-6.36"/><polyline points="21 3 21 9 15 9"/>'),
    trash: svg('<polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/><path d="M10 11v6"/><path d="M14 11v6"/><path d="M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2"/>'),
    download: svg('<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" y1="15" x2="12" y2="3"/>'),
    upload: svg('<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="17 8 12 3 7 8"/><line x1="12" y1="3" x2="12" y2="15"/>'),
    folderUpload: svg('<path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/><polyline points="15 13 12 10 9 13"/><line x1="12" y1="10" x2="12" y2="17"/>'),
    folder: svg('<path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/>'),
    file: svg('<path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/>'),
    unzip: svg('<path d="M21 8v13H3V8"/><path d="M1 3h22v5H1z"/><path d="M10 12h4"/>'),
    arrowUp: svg('<line x1="12" y1="19" x2="12" y2="5"/><polyline points="5 12 12 5 19 12"/>'),
    refresh: svg('<polyline points="23 4 23 10 17 10"/><path d="M20.49 15a9 9 0 1 1-2.12-9.36L23 10"/>'),
    plus: svg('<line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/>'),
    save: svg('<path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/><polyline points="17 21 17 13 7 13 7 21"/><polyline points="7 3 7 8 15 8"/>'),
    edit: svg('<path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/><path d="M18.5 2.5a2.121 2.121 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z"/>'),
    close: svg('<line x1="18" y1="6" x2="6" y2="18"/><line x1="6" y1="6" x2="18" y2="18"/>'),
    send: svg('<line x1="22" y1="2" x2="11" y2="13"/><polygon points="22 2 15 22 11 13 2 9 22 2"/>'),
    chevronRight: svg('<polyline points="9 18 15 12 9 6"/>'),
    logout: svg('<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><polyline points="16 17 21 12 16 7"/><line x1="21" y1="12" x2="9" y2="12"/>')
  };

  if (location.pathname !== '/login.html') {
    const hdr = document.querySelector('header');
    if (hdr) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'btn-icon';
      btn.title = 'Sign out';
      btn.setAttribute('aria-label', 'Sign out');
      btn.innerHTML = icons.logout;
      btn.addEventListener('click', async () => {
        await fetch('/api/auth/logout', { method: 'POST' });
        location.href = '/login.html';
      });
      hdr.appendChild(btn);
    }
  }

  window.Hatchery = {
    $,
    showError,
    parsePorts,
    escapeHTML,
    apiFetch,
    formatBytes,
    formatTime,
    displayState,
    stateBadgeClass,
    icons
  };
})();
