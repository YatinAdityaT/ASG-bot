(function (root, factory) {
  const api = factory();
  root.MMMeetRoster = api;
  if (typeof module === 'object' && module.exports) module.exports = api;
})(typeof globalThis === 'object' ? globalThis : this, () => {
  const openRosterSelectors = [
    'button[aria-label*="Show everyone" i]',
    '[role="button"][aria-label*="Show everyone" i]',
    'button[aria-label="People" i]',
    '[role="button"][aria-label="People" i]',
    'button[aria-label*="Show participants" i]',
    '[role="button"][aria-label*="Show participants" i]',
    'button[aria-label*="Participants" i]',
    '[role="button"][aria-label*="Participants" i]'
  ];

  const firstMatch = (document, selectors) => {
    for (const selector of selectors) {
      const element = document.querySelector(selector);
      if (element) return element;
    }
    return null;
  };

  function openRoster(document) {
    const button = firstMatch(document, openRosterSelectors);
    if (!button) return false;
    const expanded = button.getAttribute?.('aria-expanded') === 'true' ||
      button.getAttribute?.('aria-pressed') === 'true';
    if (!expanded) button.click();
    return true;
  }

  function mergeCachedRoster(observed, cached) {
    const merged = new Map(cached || []);
    for (const [id, participant] of observed || []) {
      merged.set(id, participant);
    }
    return merged;
  }

  return { openRoster, mergeCachedRoster };
});
