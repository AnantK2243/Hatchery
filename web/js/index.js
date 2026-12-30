(function () {
  'use strict';

  const { $, showError, escapeHTML, apiFetch, displayState, stateBadgeClass, icons } = window.Hatchery;

  let servers = [];
  let eggs = [];
  let loadServersPromise = null;
  let reloadServersQueued = false;
  let pendingDeleteId = null;

  const globalError = $('global-error');
  const serversTbody = $('servers-tbody');
  const eggsTbody = $('eggs-tbody');
  const eggUploadInput = $('egg-upload-input');
  const eggNewBtn = $('egg-new-btn');
  const eggUploadBtn = $('egg-upload-btn');
  const eggEditor = $('egg-editor');
  const eggEditorTitle = $('egg-editor-title');
  const eggEditorId = $('egg-editor-id');
  const eggEditorJson = $('egg-editor-json');
  const eggEditorSave = $('egg-editor-save');
  const eggEditorClose = $('egg-editor-close');
  const deleteModal = $('delete-modal');
  const deleteModalFiles = $('delete-modal-files');
  const deleteModalConfirm = $('delete-modal-confirm');
  const tabButtons = document.querySelectorAll('.tab-btn[data-tab]');

  let editingEggId = null; // null => creating a new egg

  const DEFAULT_EGG_TEMPLATE = {
    name: 'Custom Server',
    description: 'Custom Docker game server egg.',
    docker_images: {
      'Java 21': 'ghcr.io/pterodactyl/yolks:java_21',
      'Java 17': 'ghcr.io/pterodactyl/yolks:java_17'
    },
    startup: 'java -Xms128M -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}} nogui',
    config: {
      stop: 'stop'
    },
    scripts: {
      installation: {
        container: 'debian:bookworm-slim',
        entrypoint: 'bash',
        script: '#!/bin/bash\ncd /mnt/server\necho "Ready"\n'
      }
    },
    variables: [
      {
        name: 'Server Jar File',
        description: 'Jar file to launch on startup.',
        env_variable: 'SERVER_JARFILE',
        default_value: 'server.jar'
      }
    ]
  };

  $('create-server-btn').innerHTML = icons.plus + ' Create Server';
  eggNewBtn.innerHTML = icons.plus + ' New Egg';
  eggUploadBtn.innerHTML = icons.upload + ' Upload Egg';
  eggEditorSave.innerHTML = icons.save + ' Save';
  eggEditorClose.innerHTML = icons.close;

  function switchTab(tab) {
    tabButtons.forEach(btn => btn.classList.toggle('active', btn.dataset.tab === tab));
    $('tab-servers').classList.toggle('hidden', tab !== 'servers');
    $('tab-eggs').classList.toggle('hidden', tab !== 'eggs');
    if (tab === 'eggs') loadEggs();
    else loadServers();
  }

  tabButtons.forEach(btn => btn.addEventListener('click', () => switchTab(btn.dataset.tab)));

  // --- Servers ---
  function loadServers() {
    if (loadServersPromise) {
      reloadServersQueued = true;
      return loadServersPromise;
    }
    loadServersPromise = (async () => {
      try {
        do {
          reloadServersQueued = false;
          try {
            servers = await apiFetch('/api/servers');
            showError(globalError, '');
            renderServers();
          } catch (err) {
            showError(globalError, 'Failed to load servers: ' + err.message);
          }
        } while (reloadServersQueued);
      } finally {
        reloadServersQueued = false;
        loadServersPromise = null;
      }
    })();
    return loadServersPromise;
  }

  function renderServers() {
    if (!servers.length) {
      serversTbody.innerHTML = '<tr><td colspan="5" class="empty-cell"><div class="empty-state-title">No servers yet</div><div class="empty-state-sub">Click "Create Server" to deploy your first server.</div></td></tr>';
      return;
    }
    serversTbody.innerHTML = servers.map(srv => {
      const id = escapeHTML(srv.id);
      const href = '/server.html?id=' + encodeURIComponent(srv.id);
      const running = srv.status === 'running';
      const installed = srv.state === 'installed';
      const ports = Array.isArray(srv.ports) && srv.ports.length
        ? `<span class="mono">${escapeHTML(srv.ports.join(', '))}</span>`
        : '<span class="muted">—</span>';
      return `
        <tr class="clickable-row" tabindex="0" data-href="${href}">
          <td>
            <div><strong>${escapeHTML(srv.name || srv.id)}</strong></div>
            <div class="mono muted text-sm">${id}</div>
          </td>
          <td class="mono">${escapeHTML(srv.egg)}</td>
          <td>${ports}</td>
          <td><span class="${stateBadgeClass(srv.status)}">${displayState(srv.status)}</span></td>
          <td>
            <div class="actions-cell">
              <button type="button" class="btn-icon ${running ? 'btn-danger' : 'btn-ok'}" data-action="${running ? 'stop' : 'start'}" data-id="${id}" title="${running ? 'Stop' : 'Start'}" aria-label="${running ? 'Stop' : 'Start'}"${!running && !installed ? ' disabled' : ''}>${running ? icons.stop : icons.play}</button>
              <button type="button" class="btn-icon btn-danger" data-action="kill" data-id="${id}" title="Force Stop" aria-label="Force Stop"${running ? '' : ' disabled'}>${icons.kill}</button>
              <button type="button" class="btn-icon" data-action="restart" data-id="${id}" title="Restart" aria-label="Restart"${running ? '' : ' disabled'}>${icons.restart}</button>
              <button type="button" class="btn-icon btn-danger" data-action="delete" data-id="${id}" title="Delete" aria-label="Delete">${icons.trash}</button>
            </div>
          </td>
        </tr>
      `;
    }).join('');
  }

  function handleRowNav(evt) {
    if (evt.type === 'keydown' && evt.key !== 'Enter' && evt.key !== ' ') return;
    if (evt.target.closest('button')) return;
    const target = evt.target.closest('[data-href]');
    if (!target) return;
    if (evt.type === 'keydown') evt.preventDefault();
    location.href = target.dataset.href;
  }

  serversTbody.addEventListener('keydown', handleRowNav);
  serversTbody.addEventListener('click', async (evt) => {
    const btn = evt.target.closest('button[data-action]');
    if (!btn) return handleRowNav(evt);

    const { action, id } = btn.dataset;
    if (action === 'delete') {
      const srv = servers.find(s => s.id === id);
      pendingDeleteId = id;
      $('delete-modal-name').textContent = srv ? `${srv.name || srv.id} (${srv.id})` : id;
      $('delete-modal-dir').textContent = srv ? srv.dir : '';
      deleteModalFiles.checked = false;
      deleteModal.classList.remove('hidden');
      return;
    }

    if (action === 'kill') {
      if (!confirm(`Force stop "${id}"? This kills the process immediately without saving.`)) return;
    }

    btn.disabled = true;
    showError(globalError, '');
    try {
      await apiFetch(`/api/servers/${encodeURIComponent(id)}/${action}`, { method: 'POST' });
      await loadServers();
    } catch (err) {
      showError(globalError, `${action} failed for "${id}": ${err.message}`);
    } finally {
      btn.disabled = false;
    }
  });

  function closeDeleteModal() {
    pendingDeleteId = null;
    deleteModal.classList.add('hidden');
  }

  $('delete-modal-cancel').addEventListener('click', closeDeleteModal);
  deleteModal.addEventListener('click', (evt) => {
    if (evt.target === deleteModal) closeDeleteModal();
  });

  deleteModalConfirm.addEventListener('click', async () => {
    if (!pendingDeleteId) return;
    const id = pendingDeleteId;
    deleteModalConfirm.disabled = true;
    showError(globalError, '');
    try {
      await apiFetch(`/api/servers/${encodeURIComponent(id)}?files=${deleteModalFiles.checked}`, { method: 'DELETE' });
      closeDeleteModal();
      await loadServers();
    } catch (err) {
      showError(globalError, `Delete failed for "${id}": ${err.message}`);
    } finally {
      deleteModalConfirm.disabled = false;
    }
  });

  // --- Eggs ---
  async function loadEggs() {
    try {
      eggs = await apiFetch('/api/eggs');
      showError(globalError, '');
      renderEggs();
    } catch (err) {
      showError(globalError, 'Failed to load eggs: ' + err.message);
    }
  }

  function renderEggs() {
    if (!eggs.length) {
      eggsTbody.innerHTML = '<tr><td colspan="3" class="empty-cell"><div class="empty-state-title">No eggs yet</div><div class="empty-state-sub">Upload a Pterodactyl or Pelican .json egg to get started.</div></td></tr>';
      return;
    }
    eggsTbody.innerHTML = eggs.map(egg => {
      const id = escapeHTML(egg.id);
      const href = '/create.html?egg=' + encodeURIComponent(egg.id);
      return `
        <tr class="clickable-row" tabindex="0" data-href="${href}">
          <td>
            <div><strong>${escapeHTML(egg.name || egg.id)}</strong></div>
            <div class="mono muted text-sm">${id}.json</div>
          </td>
          <td class="muted">${escapeHTML(egg.description || '—')}</td>
          <td>
            <div class="actions-cell">
              <button type="button" class="btn-icon" data-edit-egg="${id}" title="Edit egg" aria-label="Edit egg">${icons.edit}</button>
              <button type="button" class="btn-icon btn-danger" data-delete-egg="${id}" title="Delete egg" aria-label="Delete egg">${icons.trash}</button>
            </div>
          </td>
        </tr>
      `;
    }).join('');
  }

  eggNewBtn.addEventListener('click', () => {
    editingEggId = null;
    eggEditorTitle.textContent = 'New Egg';
    eggEditorId.value = '';
    eggEditorId.classList.remove('hidden');
    eggEditorJson.value = JSON.stringify(DEFAULT_EGG_TEMPLATE, null, 2);
    eggEditor.classList.remove('hidden');
    eggEditor.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  });

  eggEditorClose.addEventListener('click', () => {
    eggEditor.classList.add('hidden');
    editingEggId = null;
  });

  eggEditorSave.addEventListener('click', async () => {
    showError(globalError, '');
    const raw = eggEditorJson.value;
    eggEditorSave.disabled = true;
    try {
      if (editingEggId) {
        await apiFetch(`/api/eggs/${encodeURIComponent(editingEggId)}`, {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: raw
        });
      } else {
        const nameParam = eggEditorId.value.trim();
        const url = nameParam ? `/api/eggs?name=${encodeURIComponent(nameParam)}` : '/api/eggs';
        await apiFetch(url, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: raw
        });
      }
      eggEditor.classList.add('hidden');
      editingEggId = null;
      await loadEggs();
    } catch (err) {
      showError(globalError, 'Save failed: ' + err.message);
    } finally {
      eggEditorSave.disabled = false;
    }
  });

  eggUploadBtn.addEventListener('click', () => {
    eggUploadInput.value = '';
    eggUploadInput.click();
  });

  eggUploadInput.addEventListener('change', async () => {
    const file = eggUploadInput.files && eggUploadInput.files[0];
    if (!file) return;
    showError(globalError, '');
    eggUploadBtn.disabled = true;
    try {
      const fd = new FormData();
      fd.append('file', file);
      await apiFetch('/api/eggs', { method: 'POST', body: fd });
      await loadEggs();
    } catch (err) {
      showError(globalError, 'Upload failed: ' + err.message);
    } finally {
      eggUploadBtn.disabled = false;
    }
  });

  eggsTbody.addEventListener('keydown', handleRowNav);
  eggsTbody.addEventListener('click', async (evt) => {
    const editBtn = evt.target.closest('button[data-edit-egg]');
    if (editBtn) {
      const id = editBtn.dataset.editEgg;
      showError(globalError, '');
      editBtn.disabled = true;
      try {
        const res = await fetch(`/api/eggs/${encodeURIComponent(id)}`);
        if (!res.ok) throw new Error(res.status + ' ' + res.statusText);
        const raw = await res.text();
        let pretty = raw;
        try { pretty = JSON.stringify(JSON.parse(raw), null, 2); } catch (_) {}
        editingEggId = id;
        eggEditorTitle.textContent = `Edit Egg: ${id}.json`;
        eggEditorId.classList.add('hidden');
        eggEditorJson.value = pretty;
        eggEditor.classList.remove('hidden');
        eggEditor.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
      } catch (err) {
        showError(globalError, 'Failed to load egg: ' + err.message);
      } finally {
        editBtn.disabled = false;
      }
      return;
    }

    const btn = evt.target.closest('button[data-delete-egg]');
    if (!btn) return handleRowNav(evt);

    const id = btn.dataset.deleteEgg;
    if (!confirm(`Delete egg "${id}.json"? Existing servers are unaffected.`)) return;

    btn.disabled = true;
    showError(globalError, '');
    try {
      await apiFetch(`/api/eggs/${encodeURIComponent(id)}`, { method: 'DELETE' });
      if (editingEggId === id) {
        eggEditor.classList.add('hidden');
        editingEggId = null;
      }
      await loadEggs();
    } catch (err) {
      showError(globalError, 'Delete failed: ' + err.message);
    } finally {
      btn.disabled = false;
    }
  });

  // --- Live SSE Updates ---
  function connectEvents() {
    let hadError = false;
    const es = new EventSource('/api/events');
    es.onopen = () => {
      if (hadError) {
        hadError = false;
        loadServers();
      }
    };
    es.onmessage = (evt) => {
      try {
        const ev = JSON.parse(evt.data);
        if (!ev || !ev.id) return;
        if (ev.deleted) {
          servers = servers.filter(s => s.id !== ev.id);
          return renderServers();
        }
        const srv = servers.find(s => s.id === ev.id);
        if (!srv) return loadServers();
        if (ev.status) srv.status = ev.status;
        if (ev.state) srv.state = ev.state;
        renderServers();
      } catch (_) {}
    };
    es.onerror = () => { hadError = true; };
    window.addEventListener('beforeunload', () => es.close());
  }

  // --- Init ---
  const params = new URLSearchParams(location.search);
  switchTab(params.get('tab') === 'eggs' ? 'eggs' : 'servers');
  connectEvents();
})();
