(function () {
  'use strict';

  const { $, showError, parsePorts, escapeHTML, apiFetch, icons } = window.Hatchery;

  let eggs = [];
  let selectedEgg = null;
  let dirManuallyEdited = false;

  const createError = $('create-error');
  const stepEgg = $('step-egg');
  const stepConfig = $('step-config');
  const eggList = $('egg-list');
  const autoFillSection = $('autofill-section');
  const autoFillLabel = $('autofill-label');
  const autoFillInput = $('autofill-input');
  const autoFillBtn = $('autofill-btn');
  const autoFillStatus = $('autofill-status');
  const createId = $('create-id');
  const createName = $('create-name');
  const createDir = $('create-dir');
  const createImage = $('create-image');
  const createMemory = $('create-memory');
  const createPorts = $('create-ports');
  const createVarsSection = $('create-vars-section');
  const createVars = $('create-vars');
  const createSubmit = $('create-submit');
  const createBusy = $('create-busy');

  function syncDirFromId() {
    const id = createId.value.trim();
    createDir.placeholder = id ? `/srv/games/${id}` : '/srv/games/atm10';
    if (!dirManuallyEdited) createDir.value = id ? `/srv/games/${id}` : '';
  }

  createId.addEventListener('input', syncDirFromId);
  createDir.addEventListener('input', () => {
    dirManuallyEdited = createDir.value.trim() !== '';
  });

  async function loadEggs(preselectId) {
    try {
      eggs = await apiFetch('/api/eggs');
      renderEggList();
      if (preselectId) {
        const match = eggs.find(e => e.id === preselectId);
        if (match) selectEgg(match);
      }
    } catch (err) {
      showError(createError, 'Failed to load eggs: ' + err.message);
    }
  }

  function renderEggList() {
    if (!eggs.length) {
      eggList.innerHTML = '<tr><td colspan="3" class="empty-cell"><div class="empty-state-title">No eggs available</div><div class="empty-state-sub">Open <a href="/?tab=eggs" class="accent-link">Manage Eggs</a> to upload an egg first.</div></td></tr>';
      return;
    }
    eggList.innerHTML = eggs.map(egg => `
      <tr class="clickable-row" tabindex="0" data-egg-id="${escapeHTML(egg.id)}">
        <td>
          <div><strong>${escapeHTML(egg.name || egg.id)}</strong></div>
          <div class="mono muted text-sm">${escapeHTML(egg.id)}.json</div>
        </td>
        <td class="muted">${escapeHTML(egg.description || '—')}</td>
        <td class="row-chevron" aria-hidden="true">${icons.chevronRight}</td>
      </tr>
    `).join('');
  }

  function selectEgg(egg) {
    selectedEgg = egg;
    showError(createError, '');

    $('selected-egg-name').textContent = egg.name || egg.id;
    $('selected-egg-id').textContent = egg.id;
    $('selected-egg-desc').textContent = egg.description || '';

    createImage.innerHTML = '';
    const entries = Object.entries(egg.docker_images || {});
    if (!entries.length) {
      createImage.innerHTML = '<option value="">No docker images configured</option>';
    } else {
      for (const [label, image] of entries) {
        const opt = document.createElement('option');
        opt.value = image;
        opt.textContent = `${label} — ${image}`;
        createImage.appendChild(opt);
      }
    }

    const af = egg.auto_fill && egg.auto_fill.pattern ? egg.auto_fill : null;
    autoFillSection.classList.toggle('hidden', !af);
    if (af) {
      autoFillLabel.textContent = af.label || 'Link Auto-Fill';
      autoFillInput.placeholder = af.placeholder || 'Paste link...';
      autoFillInput.value = '';
      autoFillStatus.textContent = '';
    }

    createVars.innerHTML = '';
    const vars = Array.isArray(egg.variables) ? egg.variables : [];
    createVarsSection.classList.toggle('hidden', !vars.length);
    for (const v of vars) {
      const field = document.createElement('div');
      field.className = 'field';
      const inputId = 'var-' + v.env_variable;
      field.innerHTML = `
        <label for="${escapeHTML(inputId)}">${escapeHTML(v.name || v.env_variable)} <code class="muted">${escapeHTML(v.env_variable)}</code></label>
        <input type="text" id="${escapeHTML(inputId)}" data-env-var="${escapeHTML(v.env_variable)}">
        <span class="help">${escapeHTML(v.description || '')}</span>
      `;
      field.querySelector('input').value = v.default_value != null ? v.default_value : '';
      createVars.appendChild(field);
    }

    stepEgg.classList.add('hidden');
    stepConfig.classList.remove('hidden');
  }

  function handleEggPick(evt) {
    if (evt.type === 'keydown' && evt.key !== 'Enter' && evt.key !== ' ') return;
    const row = evt.target.closest('tr[data-egg-id]');
    if (!row) return;
    if (evt.type === 'keydown') evt.preventDefault();
    const egg = eggs.find(e => e.id === row.dataset.eggId);
    if (egg) selectEgg(egg);
  }

  eggList.addEventListener('click', handleEggPick);
  eggList.addEventListener('keydown', handleEggPick);
  $('change-egg-btn').addEventListener('click', () => {
    stepConfig.classList.add('hidden');
    stepEgg.classList.remove('hidden');
  });

  async function runAutoFill() {
    if (!selectedEgg) return;
    const raw = autoFillInput.value.trim();
    if (!raw) return;
    showError(createError, '');
    autoFillBtn.disabled = true;
    autoFillStatus.textContent = 'Resolving...';
    try {
      const info = await apiFetch(`/api/eggs/${encodeURIComponent(selectedEgg.id)}/autofill`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ input: raw })
      });

      if (info.vars) {
        for (const [k, v] of Object.entries(info.vars)) {
          const input = createVars.querySelector(`input[data-env-var="${CSS.escape(k)}"]`);
          if (input && v) input.value = v;
        }
      }
      if (info.image_match) {
        const needle = info.image_match.toLowerCase();
        for (const opt of createImage.options) {
          const val = (opt.value || '').toLowerCase();
          const txt = (opt.textContent || '').toLowerCase();
          if (val.endsWith(':' + needle) || val.includes(needle) || txt.includes(needle)) {
            createImage.value = opt.value;
            break;
          }
        }
      }
      if (info.memory_mb > 0) createMemory.value = String(info.memory_mb);
      if (!createName.value.trim() && info.name) createName.value = info.name;
      if (!createId.value.trim() && info.name) {
        const slug = info.name.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 32);
        if (slug) {
          createId.value = slug;
          syncDirFromId();
        }
      }
      autoFillStatus.textContent = info.summary ? 'Auto-filled: ' + info.summary : 'Auto-filled.';
    } catch (err) {
      autoFillStatus.textContent = '';
      showError(createError, 'Auto-fill failed: ' + err.message);
    } finally {
      autoFillBtn.disabled = false;
    }
  }

  autoFillBtn.addEventListener('click', runAutoFill);
  autoFillInput.addEventListener('keydown', (evt) => {
    if (evt.key === 'Enter') {
      evt.preventDefault();
      runAutoFill();
    }
  });

  $('create-form').addEventListener('submit', async (evt) => {
    evt.preventDefault();
    if (!selectedEgg) return showError(createError, 'Please select an egg first.');
    showError(createError, '');

    const vars = {};
    for (const input of createVars.querySelectorAll('input[data-env-var]')) {
      vars[input.dataset.envVar] = input.value;
    }

    const mem = parseInt(createMemory.value, 10);
    const payload = {
      id: createId.value.trim(),
      name: createName.value.trim(),
      egg: selectedEgg.id,
      image: createImage.value,
      dir: createDir.value.trim(),
      memory_mb: Number.isNaN(mem) ? 4096 : mem,
      ports: parsePorts(createPorts.value),
      vars
    };

    createSubmit.disabled = true;
    createBusy.classList.remove('hidden');
    try {
      const created = await apiFetch('/api/servers', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload)
      });
      location.href = `/server.html?id=${encodeURIComponent(created.id)}`;
    } catch (err) {
      showError(createError, err.message);
    } finally {
      createSubmit.disabled = false;
      createBusy.classList.add('hidden');
    }
  });

  const params = new URLSearchParams(location.search);
  loadEggs(params.get('egg') || '');
})();
