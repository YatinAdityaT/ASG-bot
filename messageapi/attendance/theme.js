(() => {
  'use strict';

  const storageKey = 'attendance-theme';
  const media = window.matchMedia('(prefers-color-scheme: dark)');
  const allowedThemes = new Set(['auto', 'light', 'dark']);
  const themeOrder = ['auto', 'light', 'dark'];
  const themeIcons = { auto: '🖥️', light: '☀️', dark: '🌙' };
  const themeNames = { auto: 'System', light: 'Light', dark: 'Dark' };
  let preference = 'auto';
  try {
    preference = localStorage.getItem(storageKey) || 'auto';
  } catch {
    preference = 'auto';
  }
  if (!allowedThemes.has(preference)) preference = 'auto';

  const resolvedTheme = () =>
    preference === 'auto' ? (media.matches ? 'dark' : 'light') : preference;

  const updateFavicon = theme => {
    let favicon = document.querySelector('link[data-theme-favicon]');
    if (!favicon) {
      favicon = document.createElement('link');
      favicon.rel = 'icon';
      favicon.type = 'image/svg+xml';
      favicon.dataset.themeFavicon = '';
      document.head.append(favicon);
    }
    const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">` +
      `<text x="32" y="34" text-anchor="middle" dominant-baseline="central" ` +
      `font-size="52">🧠</text></svg>`;
    favicon.href = `data:image/svg+xml,${encodeURIComponent(svg)}`;
  };

  const applyTheme = () => {
    if (preference === 'auto') {
      document.documentElement.removeAttribute('data-theme');
    } else {
      document.documentElement.dataset.theme = preference;
    }
    document.documentElement.dataset.resolvedTheme = resolvedTheme();
    const themeColor = document.querySelector('meta[name="theme-color"]');
    if (themeColor) {
      themeColor.content = resolvedTheme() === 'dark' ? '#0b1220' : '#f4f7fb';
    }
    updateFavicon(resolvedTheme());
    document.querySelectorAll('[data-theme-toggle]').forEach(button => {
      button.querySelector('span').textContent = themeIcons[preference];
      button.setAttribute('aria-label', `Theme: ${themeNames[preference]}`);
    });
  };

  applyTheme();

  document.addEventListener('DOMContentLoaded', () => {
    applyTheme();
    document.querySelectorAll('[data-theme-toggle]').forEach(button => {
      button.addEventListener('click', () => {
        const current = themeOrder.indexOf(preference);
        preference = themeOrder[(current + 1) % themeOrder.length];
        try {
          localStorage.setItem(storageKey, preference);
        } catch {
          // The theme still applies when browser storage is unavailable.
        }
        applyTheme();
      });
    });
  });

  const syncAutomaticTheme = () => {
    if (preference === 'auto') applyTheme();
  };
  if (media.addEventListener) media.addEventListener('change', syncAutomaticTheme);
  else media.addListener(syncAutomaticTheme);
})();
