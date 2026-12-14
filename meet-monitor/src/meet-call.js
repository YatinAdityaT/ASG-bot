(function (root, factory) {
  const api = factory();
  root.MMMeetCall = api;
  if (typeof module === 'object' && module.exports) module.exports = api;
})(typeof globalThis === 'object' ? globalThis : this, () => {
  const leaveSelectors = [
    'button[aria-label*="Leave call" i]',
    '[role="button"][aria-label*="Leave call" i]'
  ];

  const defaultWait = milliseconds =>
    new Promise(resolve => setTimeout(resolve, milliseconds));

  function firstMatch(document, selectors) {
    for (const selector of selectors) {
      const element = document.querySelector(selector);
      if (element) return element;
    }
    return null;
  }

  function namedButton(document, names) {
    const wanted = names.map(name => name.toLowerCase());
    for (const element of document.querySelectorAll('button, [role="button"]')) {
      const text = String(element.innerText || element.textContent || '').trim().toLowerCase();
      const label = String(element.getAttribute?.('aria-label') || '').trim().toLowerCase();
      if (wanted.includes(text) || wanted.includes(label)) return element;
    }
    return null;
  }

  function isInCall(document) {
    return Boolean(firstMatch(document, leaveSelectors));
  }

  function leave(document) {
    const button = firstMatch(document, leaveSelectors);
    if (!button) return false;
    button.click();
    return true;
  }

  function mediaControls(document) {
    const result = {
      microphone: 'unknown',
      camera: 'unknown',
      microphoneButton: null,
      cameraButton: null
    };
    for (const element of document.querySelectorAll('button, [role="button"]')) {
      const text = String(element.innerText || element.textContent || '').trim();
      const label = String(element.getAttribute?.('aria-label') || '').trim();
      const value = `${text} ${label}`.toLowerCase();
      if (/turn off[^]*microphone|\bmute[^]*microphone/.test(value)) {
        result.microphone = 'on';
        result.microphoneButton = element;
      } else if (/turn on[^]*microphone|unmute[^]*microphone/.test(value)) {
        result.microphone = 'off';
      }
      if (/turn off[^]*camera|turn off[^]*video/.test(value)) {
        result.camera = 'on';
        result.cameraButton = element;
      } else if (/turn on[^]*camera|turn on[^]*video/.test(value)) {
        result.camera = 'off';
      }
    }
    return result;
  }

  function disableOutgoingMedia(document) {
    const media = mediaControls(document);
    let changed = false;
    for (const button of [media.microphoneButton, media.cameraButton]) {
      if (!button || button.disabled) continue;
      button.click();
      changed = true;
    }
    return {
      changed,
      safe: media.microphone === 'off' && media.camera === 'off'
    };
  }

  async function join(document, options = {}) {
    const wait = options.wait || defaultWait;
    const attempts = options.attempts || 60;
    const handledSteps = new Set();
    for (let attempt = 0; attempt < attempts; attempt++) {
      const permission = namedButton(document, [
        'Allow microphone and camera',
        'Continue without microphone and camera'
      ]);
      if (permission) {
        const key = String(
          permission.innerText ||
          permission.textContent ||
          permission.getAttribute?.('aria-label') ||
          ''
        ).trim().toLowerCase();
        if (!permission.disabled && !handledSteps.has(key)) {
          handledSteps.add(key);
          permission.click();
        }
        await wait(500);
        continue;
      }
      const media = disableOutgoingMedia(document);
      if (media.changed) {
        await wait(500);
        continue;
      }
      if (isInCall(document)) {
        if (media.safe) return true;
        await wait(500);
        continue;
      }
      if (!media.safe) {
        await wait(500);
        continue;
      }
      const button = namedButton(document, ['Rejoin', 'Join now']);
      if (button && !button.disabled) button.click();
      await wait(500);
    }
    return isInCall(document);
  }

  return { disableOutgoingMedia, isInCall, join, leave };
});
