(function () {
  'use strict';

  const { $, showError, apiFetch } = window.Hatchery;

  const authError = $('auth-error');
  const authTitle = $('auth-title');
  const authSub = $('auth-sub');
  const authUser = $('auth-user');
  const authPass = $('auth-pass');
  const authConfirmWrap = $('auth-confirm-wrap');
  const authConfirm = $('auth-confirm');
  const authSubmit = $('auth-submit');

  let isSetup = false;

  async function init() {
    try {
      const status = await apiFetch('/api/auth/status');
      if (status.authenticated) {
        location.href = '/';
        return;
      }
      isSetup = Boolean(status.setup);
      if (isSetup) {
        document.title = 'Create Admin — Hatchery';
        authTitle.textContent = 'Create Admin Account';
        authSub.textContent = 'First-time setup. Password must be at least 8 characters.';
        authSub.classList.remove('hidden');
        authPass.autocomplete = 'new-password';
        authConfirmWrap.classList.remove('hidden');
        authConfirm.required = true;
        authSubmit.textContent = 'Create Account';
      }
    } catch (err) {
      showError(authError, 'Failed to check auth status: ' + err.message);
    }
  }

  $('auth-form').addEventListener('submit', async (evt) => {
    evt.preventDefault();
    showError(authError, '');

    const username = authUser.value.trim();
    const password = authPass.value;

    if (isSetup && password !== authConfirm.value) {
      showError(authError, 'Passwords do not match.');
      return;
    }

    authSubmit.disabled = true;
    try {
      const endpoint = isSetup ? '/api/auth/setup' : '/api/auth/login';
      await apiFetch(endpoint, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username, password })
      });
      location.href = '/';
    } catch (err) {
      showError(authError, err.message);
      authSubmit.disabled = false;
    }
  });

  init();
})();
