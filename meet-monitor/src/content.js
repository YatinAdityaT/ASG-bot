(() => {
  const S = window.MMSelectors;
  if (!S) return;
  if (typeof window.__mmStop === 'function') window.__mmStop();

  const meeting = S.meetingCode();
  let participantTracker = new window.MMParticipantTracker(2000);
  let roster = participantTracker.roster;
  const events = [];
  let instanceId = `${Date.now()}-${Math.random().toString(36).slice(2)}`;
  let baselineUntil = Date.now() + 8000;
  const seenChats = new Set();
  const recentLeaveAnnouncements = new Map();
  const MAX = 2000;
  const ROSTER_PROBE_INTERVAL_MS = 5_000;
  const ROSTER_PROBE_SETTLE_MS = 1_000;
  let confirmationTimer = null;
  let confirmationGeneration = 0;
  let mutationTimer = null;
  let scanInterval = null;
  let rosterProbeTimer = null;
  let rosterProbeActive = false;
  let rosterProbeStartedAt = 0;
  let nextRosterProbeAt = Date.now();
  let rosterPanelCache = new Map();
  let observer = null;
  let stopped = false;
  let chatOpened = false;
  let wasInCall = false;
  let displayBlackoutEnabled = false;
  let screenWakeLock = null;
  const BLACKOUT_ID = 'meet-monitor-display-blackout';

  const releaseScreenWakeLock = async () => {
    const lock = screenWakeLock;
    screenWakeLock = null;
    if (lock) await lock.release().catch(() => {});
  };

  const requestScreenWakeLock = async () => {
    if (!displayBlackoutEnabled || document.visibilityState !== 'visible' ||
        !navigator.wakeLock?.request) return;
    await releaseScreenWakeLock();
    screenWakeLock = await navigator.wakeLock.request('screen').catch(() => null);
  };

  const setDisplayBlackout = async enabled => {
    displayBlackoutEnabled = enabled === true;
    document.getElementById(BLACKOUT_ID)?.remove();
    if (!displayBlackoutEnabled) {
      await releaseScreenWakeLock();
      return;
    }

    const overlay = document.createElement('div');
    overlay.id = BLACKOUT_ID;
    overlay.title = 'Tap to restore the Meet screen';
    Object.assign(overlay.style, {
      position: 'fixed',
      inset: '0',
      zIndex: 2147483647,
      background: '#000',
      color: '#777',
      display: 'grid',
      placeItems: 'center',
      font: '18px system-ui',
      cursor: 'pointer'
    });
    const hint = document.createElement('span');
    hint.textContent = 'Screen kept awake · tap to restore';
    overlay.append(hint);
    overlay.addEventListener('click', () => setDisplayBlackout(false), {
      once: true
    });
    document.body.append(overlay);
    setTimeout(() => {
      if (displayBlackoutEnabled && overlay.isConnected) hint.remove();
    }, 5000);
    await requestScreenWakeLock();
  };

  const handleVisibilityChange = () => {
    if (displayBlackoutEnabled && document.visibilityState === 'visible') {
      requestScreenWakeLock();
    }
  };
  document.addEventListener('visibilitychange', handleVisibilityChange);

  const isContextInvalidated = error =>
    /extension context invalidated/i.test(error?.message || '');

  const stopStaleWork = () => {
    if (stopped) return;
    stopped = true;
    confirmationGeneration += 1;
    observer?.disconnect();
    observer = null;
    if (mutationTimer !== null) clearTimeout(mutationTimer);
    mutationTimer = null;
    if (confirmationTimer !== null) clearTimeout(confirmationTimer);
    confirmationTimer = null;
    if (scanInterval !== null) clearInterval(scanInterval);
    scanInterval = null;
    if (rosterProbeTimer !== null) clearTimeout(rosterProbeTimer);
    rosterProbeTimer = null;
    document.removeEventListener('visibilitychange', handleVisibilityChange);
    setDisplayBlackout(false);
    if (window.__mmStop === stopStaleWork) window.__mmStop = null;
  };
  window.__mmStop = stopStaleWork;

  const handleContextFailure = error => {
    if (!isContextInvalidated(error)) return false;
    stopStaleWork();
    return true;
  };

  const resetTrackingBaseline = () => {
    confirmationGeneration += 1;
    if (confirmationTimer !== null) clearTimeout(confirmationTimer);
    confirmationTimer = null;
    participantTracker = new window.MMParticipantTracker(2000);
    roster = participantTracker.roster;
    instanceId = `${Date.now()}-${Math.random().toString(36).slice(2)}`;
    baselineUntil = Date.now() + 8000;
    rosterProbeActive = false;
    rosterProbeStartedAt = 0;
    nextRosterProbeAt = Date.now();
    rosterPanelCache = new Map();
    if (rosterProbeTimer !== null) clearTimeout(rosterProbeTimer);
    rosterProbeTimer = null;
  };

  const deliver = message => {
    if (stopped) return;
    let delivery;
    try {
      delivery = chrome.runtime.sendMessage(message);
    } catch (error) {
      if (!handleContextFailure(error)) throw error;
      return;
    }
    Promise.resolve(delivery).catch(error => {
      if (!handleContextFailure(error)) throw error;
    });
  };

  const emit = (type, id, cur) => {
    if (stopped) return;
    const rec = {
      type, id, meeting, ts: new Date().toISOString(),
      name: cur?.name ?? null,
      cam: cur?.cam ?? null,
      mic: cur?.mic ?? null,
      self: cur?.self ?? false,
      host: cur?.host ?? false,
      text: cur?.text ?? null
    };
    events.push(rec);
    if (events.length > MAX) events.splice(0, events.length - MAX);
    deliver({ kind: 'event', rec });
    return rec;
  };

  const scheduleConfirmation = () => {
    if (stopped) return;
    const generation = ++confirmationGeneration;
    if (confirmationTimer !== null) {
      clearTimeout(confirmationTimer);
      confirmationTimer = null;
    }
    const deadline = participantTracker.nextDeadline();
    if (deadline === null) return;
    confirmationTimer = setTimeout(() => {
      if (stopped || generation !== confirmationGeneration) return;
      confirmationTimer = null;
      scan();
    }, Math.max(0, deadline - Date.now()));
  };

  const scan = () => {
    if (stopped) return;
    const inCall = window.MMMeetCall?.isInCall(document) === true;
    if (!inCall) {
      if (wasInCall) resetTrackingBaseline();
      wasInCall = false;
      return;
    }
    if (!wasInCall) {
      resetTrackingBaseline();
      wasInCall = true;
    }
    const scanStartedAt = Date.now();
    if (rosterProbeActive &&
        scanStartedAt - rosterProbeStartedAt < ROSTER_PROBE_SETTLE_MS) {
      if (rosterProbeTimer === null) {
        rosterProbeTimer = setTimeout(() => {
          rosterProbeTimer = null;
          scan();
        }, ROSTER_PROBE_SETTLE_MS - (scanStartedAt - rosterProbeStartedAt));
      }
      return;
    }
    const completingRosterProbe = rosterProbeActive;
    if (!completingRosterProbe) {
      chatOpened = window.MMMeetChat?.openChat(document) || chatOpened;
    }
    const groups = new Map();
    for (const tile of document.querySelectorAll(S.tileSel)) {
      const id = tile.getAttribute(S.idAttr);
      if (!id) continue;
      if (!groups.has(id)) groups.set(id, []);
      groups.get(id).push(tile);
    }

    let now = new Map();
    for (const [id, tiles] of groups) {
      const previous = roster.get(id);
      const name = S.pickName(tiles);
      now.set(id, {
        name,
        cam: tiles.some(t => S.camOf(t)),
        mic: S.micOf(tiles, name) ?? previous?.mic ?? 'muted',
        self: tiles.some(t => S.detectSelf(t)),
        host: tiles.some(t => S.detectHost(t))
      });
    }
    if (completingRosterProbe) {
      rosterPanelCache = new Map(now);
      rosterProbeActive = false;
      nextRosterProbeAt = scanStartedAt + ROSTER_PROBE_INTERVAL_MS;
      if (rosterProbeTimer !== null) clearTimeout(rosterProbeTimer);
      rosterProbeTimer = null;
      chatOpened = window.MMMeetChat?.openChat(document) || chatOpened;
    } else {
      now = window.MMMeetRoster?.mergeCachedRoster(
        now,
        rosterPanelCache
      ) || now;
    }

    const myState = S.selfState();
    for (const [, info] of now) {
      if (!info.self) continue;
      if (myState.mic === 'off') info.mic = 'muted';
      if (myState.mic === 'on') info.mic = 'unmuted';
      if (myState.cam === 'off') info.cam = false;
      if (myState.cam === 'on') info.cam = true;
      break;
    }

    const observedAt = Date.now();
    const baselining = observedAt < baselineUntil;
    const changes = [];
    for (const change of participantTracker.update(
      now,
      observedAt,
      baselining
    )) {
      const rec = emit(change.type, change.id, change.cur);
      if (rec) changes.push(rec);
    }

    if (!baselining) {
      for (const element of document.querySelectorAll(S.announcementSel)) {
        const text = (element.innerText || element.textContent || '').trim();
        const name = window.MMLeftParticipantName(text);
        if (!name || observedAt - (recentLeaveAnnouncements.get(text) || 0) < 10_000) continue;

        for (const [id, info] of roster) {
          if (info.name !== name) continue;
          const change = participantTracker.leave(id);
          if (change) {
            recentLeaveAnnouncements.set(text, observedAt);
            const rec = emit(change.type, change.id, change.cur);
            if (rec) changes.push(rec);
          }
          break;
        }
      }
    }
    for (const [text, timestamp] of recentLeaveAnnouncements) {
      if (observedAt - timestamp >= 60_000) recentLeaveAnnouncements.delete(text);
    }

    deliver({
      kind: 'monitorObservation',
      meeting,
      instanceId,
      baselining,
      observedAt,
      roster: Object.fromEntries(roster),
      rawRoster: Object.fromEntries(now),
      self: S.selfState(),
      changes
    });

    for (const group of document.querySelectorAll(S.chatGroupSel)) {
      const senderEl = group.querySelector(S.chatSenderSel);
      const senderName = senderEl ? senderEl.innerText.trim() : 'You';

      for (const row of group.querySelectorAll(S.chatMsgRowSel)) {
        const msgId = row.getAttribute('data-message-id');
        if (!msgId || seenChats.has(msgId)) continue;

        const textEl = row.querySelector(S.chatTextSel);
        const text = textEl ? textEl.innerText.trim() : '';
        if (!text) continue;
        emit('chat_message', msgId, { name: senderName, text });
        seenChats.add(msgId);
      }
    }

    if (!rosterProbeActive &&
        Date.now() >= nextRosterProbeAt &&
        window.MMMeetRoster?.openRoster(document)) {
      rosterProbeActive = true;
      rosterProbeStartedAt = Date.now();
      rosterProbeTimer = setTimeout(() => {
        rosterProbeTimer = null;
        scan();
      }, ROSTER_PROBE_SETTLE_MS);
    } else if (!rosterProbeActive && Date.now() >= nextRosterProbeAt) {
      nextRosterProbeAt = Date.now() + ROSTER_PROBE_INTERVAL_MS;
    }

    scheduleConfirmation();
  };

  const schedule = () => {
    if (stopped || mutationTimer !== null) return;
    mutationTimer = setTimeout(() => {
      mutationTimer = null;
      scan();
    }, 200);
  };
  observer = new MutationObserver(schedule);
  observer.observe(document.body, {
    childList: true, subtree: true, attributes: true, attributeFilter: ['data-is-muted']
  });
  scanInterval = setInterval(scan, 5_000);
  const meetPolicy = window.MMMeetPolicy;
  if (!meetPolicy) scan();

  chrome.storage.sync.get({
    consentBanner: true,
    monitoredMeetLinks: meetPolicy?.DEFAULT_MEET_CODES || []
  }).then(({ consentBanner, monitoredMeetLinks }) => {
    if (stopped) return;
    if (meetPolicy &&
        !meetPolicy.isMonitoredMeetURL(
          `https://meet.google.com/${meeting}`,
          monitoredMeetLinks
        )) {
      stopStaleWork();
      return;
    }
    if (meetPolicy) scan();
    if (!consentBanner) return;
    const b = document.createElement('div');
    b.textContent = 'This call is being monitored (join/leave, camera, mute, chat).';
    Object.assign(b.style, {
      position: 'fixed', bottom: '8px', left: '8px', zIndex: 2147483647,
      background: '#1a1a1a', color: '#fff', font: '12px system-ui',
      padding: '6px 10px', borderRadius: '6px', opacity: '0.85',
      pointerEvents: 'none'
    });
    document.body.appendChild(b);
  }).catch(error => {
    if (!handleContextFailure(error)) throw error;
  });

  chrome.runtime.onMessage.addListener((msg, _s, sendResponse) => {
    if (msg.kind === 'monitorPing') {
      scan();
      sendResponse({ alive: !stopped, meeting });
      return false;
    }
    if (msg.kind === 'setScheduledPresence') {
      if (msg.present === false) {
        window.MMMeetCall?.leave(document);
        sendResponse({ applied: true });
        return false;
      }
      const wasInCall = window.MMMeetCall?.isInCall(document) === true;
      Promise.resolve(window.MMMeetCall?.join(document) || false)
        .then(joined => {
          if (joined && !wasInCall) {
            resetTrackingBaseline();
            scan();
          }
          if (joined) {
            chatOpened = window.MMMeetChat?.openChat(document) || chatOpened;
          }
          sendResponse({ applied: joined });
        })
        .catch(() => sendResponse({ applied: false }));
      return true;
    }
    if (msg.kind === 'postMeetMessage') {
      window.MMMeetChat.postMessage(document, msg.text)
        .then(sent => sendResponse({ sent }))
        .catch(() => sendResponse({ sent: false }));
      return true;
    }
    if (msg.kind === 'setDisplayBlackout') {
      setDisplayBlackout(msg.enabled)
        .then(() => sendResponse({ applied: true }))
        .catch(() => sendResponse({ applied: false }));
      return true;
    }
    if (msg.kind === 'getState') {
      sendResponse({
        meeting,
        self: S.selfState(),
        roster: Object.fromEntries(roster),
        events: events.slice(-500)
      });
    }
    if (msg.kind === 'getIdentityProbe') {
      sendResponse({
        generatedAt: new Date().toISOString(),
        meeting,
        ...window.MMIdentityProbe.inspect(document, S)
      });
    }
  });
})();
