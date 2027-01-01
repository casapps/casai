(() => {
  const syncCSRFFields = () => {
    const token = (document.cookie.match(/(?:^|; )csrf_token=([^;]*)/) || [])[1] || '';
    if (!token) return;
    document.querySelectorAll('input[type="hidden"][name="csrf_token"]').forEach((input) => {
      input.value = token;
    });
  };
  syncCSRFFields();
  window.addEventListener('pageshow', syncCSRFFields);
  document.addEventListener('submit', syncCSRFFields, true);

  const networkBanner = document.querySelector('[data-js-network]');
  const updateNetworkState = () => {
    if (!networkBanner) return;
    const online = navigator.onLine;
    networkBanner.hidden = online;
    networkBanner.textContent = online ? networkBanner.dataset.online : networkBanner.dataset.offline;
  };
  updateNetworkState();
  window.addEventListener('online', updateNetworkState);
  window.addEventListener('offline', updateNetworkState);

  document.querySelectorAll('[data-js-copy]').forEach((button) => {
    button.hidden = false;
    button.addEventListener('click', async () => {
      const container = button.closest('.copy-value');
      const source = container?.querySelector('pre code, code');
      const feedback = container?.querySelector('[data-js-copy-feedback]');
      if (!source || !feedback) return;
      try {
        await navigator.clipboard.writeText(source.textContent.trim());
        feedback.textContent = button.dataset.copied;
      } catch {
        feedback.textContent = feedback.dataset.failure;
      }
    });
  });

  const refreshLine = document.querySelector('[data-js-auto-refresh]');
  const pauseRefresh = document.querySelector('[data-js-pause-refresh]');
  let refreshTimer;
  let refreshCountdown = 30;
  if (refreshLine && pauseRefresh) {
    const countdown = refreshLine.querySelector('#countdown');
    let refreshPaused = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    refreshLine.hidden = false;
    pauseRefresh.hidden = false;
    const message = refreshLine.dataset.message || '';
    const [before, after = ''] = message.split('{seconds}');
    refreshLine.replaceChildren(document.createTextNode(before), countdown, document.createTextNode(after));
    const renderRefreshState = () => {
      countdown.textContent = String(refreshCountdown);
      pauseRefresh.setAttribute('aria-pressed', String(refreshPaused));
      pauseRefresh.textContent = refreshPaused ? pauseRefresh.dataset.labelResume : pauseRefresh.dataset.labelPause;
    };
    const startRefreshTimer = () => {
      window.clearInterval(refreshTimer);
      refreshTimer = window.setInterval(() => {
        refreshCountdown -= 1;
        if (refreshCountdown <= 0) window.location.reload();
        else renderRefreshState();
      }, 1000);
    };
    renderRefreshState();
    if (!refreshPaused) startRefreshTimer();
    pauseRefresh.addEventListener('click', () => {
      refreshPaused = !refreshPaused;
      if (refreshPaused) window.clearInterval(refreshTimer);
      else startRefreshTimer();
      renderRefreshState();
    });
  }

  const installButton = document.querySelector('[data-install-action]');
  let installPrompt;
  window.addEventListener('beforeinstallprompt', (event) => {
    if (!installButton) return;
    event.preventDefault();
    installPrompt = event;
    installButton.hidden = false;
  });
  installButton?.addEventListener('click', async () => {
    if (!installPrompt) return;
    await installPrompt.prompt();
    installPrompt = undefined;
    installButton.hidden = true;
  });
  window.addEventListener('appinstalled', () => {
    installPrompt = undefined;
    if (installButton) installButton.hidden = true;
  });

  if ('serviceWorker' in navigator) {
    window.addEventListener('load', async () => {
      const installed = window.matchMedia('(display-mode: standalone)').matches || window.navigator.standalone === true;
      const required = document.querySelector('meta[name="service-worker"][content="required"]');
      if (!installed && !required) {
        const registrations = await navigator.serviceWorker.getRegistrations().catch(() => []);
        await Promise.all(registrations.map((registration) => registration.unregister()));
        const cachesToRemove = (await caches.keys().catch(() => [])).filter((name) => name.startsWith('casai-cache-'));
        await Promise.all(cachesToRemove.map((name) => caches.delete(name)));
        return;
      }
      try {
        const registration = await navigator.serviceWorker.register('/sw.js', { scope: '/', updateViaCache: 'none' });
        const variant = document.querySelector('meta[name="offline-variant"]')?.content;
        const language = document.documentElement.lang;
        const offlineTitle = document.querySelector('meta[name="offline-title"]')?.content;
        const offlineMessage = document.querySelector('meta[name="offline-message"]')?.content;
        const updateOfflinePage = () => {
          if (!variant || !navigator.serviceWorker.controller) return;
          navigator.serviceWorker.controller.postMessage({ type: 'OFFLINE_VARIANT', variant, language, returnTo: `${window.location.pathname}${window.location.search}`, title: offlineTitle, message: offlineMessage });
        };
        let reloadAfterUpdate = false;
        updateOfflinePage();
        navigator.serviceWorker.addEventListener('controllerchange', () => {
          updateOfflinePage();
          if (reloadAfterUpdate) window.location.reload();
        });
        const updateBanner = document.getElementById('update-banner');
        const showUpdate = () => {
          if (updateBanner) updateBanner.hidden = false;
        };
        const updateButton = document.querySelector('[data-js-update]');
        const dismissButton = document.querySelector('[data-js-dismiss]');
        updateButton?.addEventListener('click', async () => {
          reloadAfterUpdate = true;
          if (!registration.waiting) await registration.update().catch(() => {});
          if (registration.waiting) registration.waiting.postMessage({ type: 'SKIP_WAITING' });
          else window.location.reload();
        });
        dismissButton?.addEventListener('click', () => {
          if (updateBanner) updateBanner.hidden = true;
        });
        if (registration.waiting && navigator.serviceWorker.controller) showUpdate();
        const checkForUpdate = () => registration.update().catch(() => {});
        checkForUpdate();
        document.addEventListener('visibilitychange', () => {
          if (document.visibilityState === 'visible') checkForUpdate();
        });
        window.addEventListener('online', checkForUpdate);
        window.setInterval(checkForUpdate, 60 * 60 * 1000);
        registration.addEventListener('updatefound', () => {
          const worker = registration.installing;
          worker?.addEventListener('statechange', () => {
            if (worker.state === 'installed' && navigator.serviceWorker.controller) showUpdate();
          });
        });
      } catch {
        return;
      }
    });
  }

  document.querySelectorAll('[data-copy-target]').forEach((button) => {
    button.addEventListener('click', async () => {
      const field = document.getElementById(button.dataset.copyTarget || '');
      if (!(field instanceof HTMLInputElement || field instanceof HTMLTextAreaElement)) return;
      try {
        await navigator.clipboard.writeText(field.value);
      } catch {
        field.focus();
        field.select();
      }
    });
  });
})();
