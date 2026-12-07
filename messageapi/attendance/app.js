(() => {
  'use strict';

  const IST_OFFSET = 330 * 60 * 1000;
  const DAY = 24 * 60 * 60 * 1000;
  const views = ['day', 'week', 'month', 'year'];
  const state = {
    view: localStorage.getItem('attendance-view') || 'week',
    anchor: new Date(),
    spans: [],
    media: [],
    monitorGaps: [],
    generatedAt: new Date(),
    botHeartbeatAt: null,
    monitorHeartbeatAt: null,
    person: ''
  };
  if (!views.includes(state.view)) state.view = 'week';

  const calendar = document.getElementById('calendar');
  const summary = document.getElementById('summary');
  const label = document.getElementById('period-label');
  const status = document.getElementById('refresh-status');
  const personFilter = document.getElementById('person-filter');
  const botHeartbeat = document.getElementById('bot-heartbeat');
  const monitorHeartbeat = document.getElementById('monitor-heartbeat');

  const element = (tag, className, text) => {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  };

  const segmentTooltip = element('div', 'timeline-tooltip');
  segmentTooltip.id = 'timeline-tooltip';
  segmentTooltip.setAttribute('role', 'tooltip');
  segmentTooltip.hidden = true;
  document.body.append(segmentTooltip);

  const istParts = date => {
    const shifted = new Date(date.getTime() + IST_OFFSET);
    return {
      year: shifted.getUTCFullYear(),
      month: shifted.getUTCMonth(),
      day: shifted.getUTCDate(),
      weekday: shifted.getUTCDay()
    };
  };

  const istDate = (year, month, day, hour = 0, minute = 0) =>
    new Date(Date.UTC(year, month, day, hour, minute) - IST_OFFSET);

  const rangeFor = (view, anchor) => {
    const parts = istParts(anchor);
    if (view === 'day') {
      return {
        from: istDate(parts.year, parts.month, parts.day),
        to: istDate(parts.year, parts.month, parts.day + 1)
      };
    }
    if (view === 'week') {
      const mondayDelta = (parts.weekday + 6) % 7;
      const from = istDate(parts.year, parts.month, parts.day - mondayDelta);
      return { from, to: new Date(from.getTime() + 7 * DAY) };
    }
    if (view === 'month') {
      return {
        from: istDate(parts.year, parts.month, 1),
        to: istDate(parts.year, parts.month + 1, 1)
      };
    }
    return {
      from: istDate(parts.year, 0, 1),
      to: istDate(parts.year + 1, 0, 1)
    };
  };

  const dateFormat = options => new Intl.DateTimeFormat('en-IN', {
    timeZone: 'Asia/Kolkata',
    ...options
  });
  const dayLabel = dateFormat({ weekday: 'short', day: 'numeric', month: 'short' });
  const fullDayLabel = dateFormat({ weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' });
  const monthLabel = dateFormat({ month: 'long', year: 'numeric' });
  const monthOnly = dateFormat({ month: 'long' });
  const timeLabel = dateFormat({ hour: 'numeric', minute: '2-digit', hour12: true });
  const updatedTimeLabel = dateFormat({
    hour: 'numeric',
    minute: '2-digit',
    second: '2-digit',
    hour12: true
  });
  const hourLabel = hour => {
    const normalized = hour % 12 || 12;
    return `${normalized} ${hour < 12 ? 'AM' : 'PM'}`;
  };

  const formatDuration = milliseconds => {
    const minutes = Math.max(0, Math.round(milliseconds / 60000));
    if (minutes < 60) return `${minutes}m`;
    const hours = Math.floor(minutes / 60);
    const remainder = minutes % 60;
    return remainder ? `${hours}h ${remainder}m` : `${hours}h`;
  };

  const mediaLabel = (kind, value) => {
    if (value === 'unknown') return `${kind} state unavailable`;
    if (kind === 'Camera') return `Camera ${value}`;
    return value === 'unmuted' ? 'Microphone on' : 'Microphone muted';
  };

  const positionSegmentTooltip = (bar, event) => {
    const rect = bar.getBoundingClientRect();
    const anchorX = event?.clientX || rect.left + rect.width / 2;
    const anchorY = event?.clientY || rect.top;
    const margin = 12;
    const width = segmentTooltip.offsetWidth;
    const height = segmentTooltip.offsetHeight;
    const left = Math.max(
      margin,
      Math.min(window.innerWidth - width - margin, anchorX + margin)
    );
    let top = anchorY - height - margin;
    if (top < margin) top = Math.min(window.innerHeight - height - margin, anchorY + 18);
    segmentTooltip.style.left = `${left}px`;
    segmentTooltip.style.top = `${Math.max(margin, top)}px`;
  };

  const showSegmentTooltip = (bar, name, segment, event) => {
    const stateText = `${mediaLabel('Camera', segment.camera)} · ` +
      mediaLabel('Microphone', segment.microphone);
    segmentTooltip.replaceChildren(
      element('strong', '', name),
      element(
        'span',
        'tooltip-time',
        `${timeLabel.format(segment.start)}–${timeLabel.format(segment.end)} · ` +
          formatDuration(segment.end - segment.start)
      ),
      element('span', 'tooltip-state', `In call · ${stateText}`)
    );
    segmentTooltip.hidden = false;
    bar.classList.add('is-active');
    bar.parentElement.classList.add('has-active-segment');
    positionSegmentTooltip(bar, event);
  };

  const hideSegmentTooltip = bar => {
    if (bar) {
      bar.classList.remove('is-active');
      bar.parentElement?.classList.remove('has-active-segment');
    }
    segmentTooltip.hidden = true;
  };

  const renderHeartbeat = (node, label, heartbeatAt, freshFor) => {
    const timestamp = heartbeatAt ? new Date(heartbeatAt) : null;
    const age = timestamp && Number.isFinite(timestamp.getTime())
      ? Math.max(0, state.generatedAt - timestamp)
      : Number.POSITIVE_INFINITY;
    const heartbeatState = !timestamp
      ? 'unknown'
      : age <= freshFor ? 'healthy' : 'stale';
    node.className = `heartbeat-light ${heartbeatState}`;
    node.querySelector('span').textContent = label;
    node.title = timestamp
      ? `Last heartbeat ${Math.round(age / 1000)}s ago`
      : 'No heartbeat received';
  };

  const renderHeartbeats = () => {
    renderHeartbeat(botHeartbeat, 'Bot', state.botHeartbeatAt, 15_000);
    renderHeartbeat(
      monitorHeartbeat,
      'Meet monitor',
      state.monitorHeartbeatAt,
      45_000
    );
  };

  const spanEnd = span => span.leftAt ? new Date(span.leftAt) : state.generatedAt;

  const clipped = (span, from, to) => {
    const start = new Date(Math.max(new Date(span.joinedAt), from));
    const end = new Date(Math.min(spanEnd(span), to));
    return end > start ? { start, end } : null;
  };

  const filteredSpans = () => state.person
    ? state.spans.filter(span => span.name === state.person)
    : state.spans;

  const mediaEnd = span => span.endedAt ? new Date(span.endedAt) : state.generatedAt;

  const clippedMedia = (span, from, to) => {
    const start = new Date(Math.max(new Date(span.startedAt), from));
    const end = new Date(Math.min(mediaEnd(span), to));
    return end > start ? { start, end } : null;
  };

  const durationFor = (spans, from, to) => spans.reduce((total, span) => {
    const overlap = clipped(span, from, to);
    return total + (overlap ? overlap.end - overlap.start : 0);
  }, 0);

  const mediaDurationFor = (spans, kind, mediaState, from, to) =>
    spans.reduce((total, span) => {
      if (span.kind !== kind || span.state !== mediaState) return total;
      const overlap = clippedMedia(span, from, to);
      return total + (overlap ? overlap.end - overlap.start : 0);
    }, 0);

  const combinedState = (camera, microphone) => {
    if (camera === 'on' && microphone === 'muted') return 'camera-on-mic-muted';
    if (camera === 'on' && microphone === 'unmuted') return 'camera-on-mic-on';
    if (camera === 'off' && microphone === 'muted') return 'camera-off-mic-muted';
    if (camera === 'off' && microphone === 'unmuted') return 'camera-off-mic-on';
    return 'state-unknown';
  };

  const timelineSegments = (attendance, media, from, to) => {
    const segments = [];
    for (const span of attendance) {
      const call = clipped(span, from, to);
      if (!call) continue;
      const relevant = media
        .map(item => ({ item, overlap: clippedMedia(item, from, to) }))
        .filter(({ overlap }) => overlap && overlap.start < call.end && overlap.end > call.start);
      const boundaries = new Set([call.start.getTime(), call.end.getTime()]);
      for (const { overlap } of relevant) {
        boundaries.add(Math.max(call.start, overlap.start));
        boundaries.add(Math.min(call.end, overlap.end));
      }
      const ordered = [...boundaries].sort((left, right) => left - right);
      for (let index = 0; index < ordered.length - 1; index++) {
        const start = new Date(ordered[index]);
        const end = new Date(ordered[index + 1]);
        if (end <= start) continue;
        const midpoint = new Date((start.getTime() + end.getTime()) / 2);
        const stateAt = kind => relevant.find(({ item, overlap }) =>
          item.kind === kind && overlap.start <= midpoint && midpoint < overlap.end
        )?.item.state || 'unknown';
        const camera = stateAt('camera');
        const microphone = stateAt('microphone');
        segments.push({
          start,
          end,
          camera,
          microphone,
          stateClass: combinedState(camera, microphone)
        });
      }
    }
    return segments;
  };

  const groupByName = spans => {
    const groups = new Map();
    for (const span of spans) {
      if (!groups.has(span.name)) groups.set(span.name, []);
      groups.get(span.name).push(span);
    }
    return [...groups.entries()].sort(([left], [right]) => left.localeCompare(right));
  };

  const updatePeriodLabel = range => {
    if (state.view === 'day') label.textContent = fullDayLabel.format(range.from);
    if (state.view === 'week') {
      label.textContent = `${dayLabel.format(range.from)} – ${dayLabel.format(new Date(range.to - 1))}`;
    }
    if (state.view === 'month') label.textContent = monthLabel.format(range.from);
    if (state.view === 'year') label.textContent = String(istParts(range.from).year);
  };

  const updatePersonFilter = () => {
    const names = [...new Set(state.spans.map(span => span.name))].sort();
    const selected = state.person;
    personFilter.replaceChildren(new Option('Everyone', ''));
    for (const name of names) personFilter.add(new Option(name, name));
    if (names.includes(selected)) personFilter.value = selected;
    else state.person = '';
  };

  const activeDayKeys = (spans, from, to) => {
    const keys = new Set();
    for (const span of spans) {
      const overlap = clipped(span, from, to);
      if (!overlap) continue;
      for (let cursor = dayStart(overlap.start); cursor < overlap.end; cursor = new Date(cursor.getTime() + DAY)) {
        keys.add(istKey(cursor));
      }
    }
    return keys;
  };

  const renderSummary = range => {
    const spans = filteredSpans();
    const people = new Set(spans.map(span => span.name));
    const card = element('article', 'summary-card');
    card.append(
      element('div', 'value', String(people.size)),
      element('div', 'label', 'People seen')
    );
    summary.replaceChildren(card);
  };

  const addDayContext = (track, range, showLabels = false) => {
    for (const gap of state.monitorGaps) {
      const start = new Date(Math.max(new Date(gap.startedAt), range.from));
      const end = new Date(Math.min(new Date(gap.endedAt), range.to));
      if (end <= start) continue;
      const overlay = element('div', 'monitor-down');
      overlay.style.left = `${((start - range.from) / DAY) * 100}%`;
      overlay.style.width = `${((end - start) / DAY) * 100}%`;
      overlay.title = `Monitor down · ${timeLabel.format(start)}–${timeLabel.format(end)}`;
      overlay.setAttribute('aria-label', overlay.title);
      if (showLabels) overlay.append(element('span', '', 'Monitor down'));
      track.append(overlay);
    }

  };

  const emptyState = () => {
    calendar.replaceChildren(element('div', 'empty', 'No attendance was recorded in this period.'));
  };

  const renderDay = range => {
    hideSegmentTooltip();
    const groups = groupByName(filteredSpans());
    const dayTimeline = element('div', 'day-timeline');
    const head = element('div', 'timeline-head');
    head.append(element('div', '', 'Person'));
    const hours = element('div', 'hours');
    for (let hour = 0; hour < 24; hour++) {
      hours.append(element('span', '', hourLabel(hour)));
    }
    addDayContext(hours, range, true);
    head.append(hours);
    dayTimeline.append(head);

    if (!groups.length) {
      const row = element('div', 'timeline-row empty-timeline-row');
      row.append(element('div', 'person-name', 'No attendance'));
      const track = element('div', 'timeline-track');
      addDayContext(track, range);
      row.append(track);
      dayTimeline.append(row);
    }

    for (const [name, spans] of groups) {
      const row = element('div', 'timeline-row');
      const identity = element('div');
      const personMedia = state.media.filter(span => span.name === name);
      const callTime = durationFor(spans, range.from, range.to);
      const cameraOn = mediaDurationFor(personMedia, 'camera', 'on', range.from, range.to);
      const cameraOff = mediaDurationFor(personMedia, 'camera', 'off', range.from, range.to);
      const micUnmuted = mediaDurationFor(personMedia, 'microphone', 'unmuted', range.from, range.to);
      const micMuted = mediaDurationFor(personMedia, 'microphone', 'muted', range.from, range.to);
      const cameraUnknown = Math.max(0, callTime - cameraOn - cameraOff);
      const micUnknown = Math.max(0, callTime - micUnmuted - micMuted);
      const cameraText = `Cam: ${formatDuration(cameraOn)} on · ${formatDuration(cameraOff)} off` +
        (cameraUnknown >= 30_000 ? ` · ${formatDuration(cameraUnknown)} unknown` : '');
      const micText = `Mic: ${formatDuration(micUnmuted)} unmuted · ${formatDuration(micMuted)} muted` +
        (micUnknown >= 30_000 ? ` · ${formatDuration(micUnknown)} unknown` : '');
      identity.append(
        element('span', 'person-name', name),
        element('span', 'person-total', `${formatDuration(callTime)} in call`),
        element('span', 'person-media-total', cameraText),
        element('span', 'person-media-total', micText)
      );

      const track = element('div', 'timeline-track');
      addDayContext(track, range);
      for (const segment of timelineSegments(spans, personMedia, range.from, range.to)) {
        const bar = element('div', `state-segment ${segment.stateClass}`);
        bar.style.left = `${((segment.start - range.from) / DAY) * 100}%`;
        bar.style.width = `${((segment.end - segment.start) / DAY) * 100}%`;
        const cameraLabel = segment.camera === 'unknown' ? 'camera unknown' : `camera ${segment.camera}`;
        const microphoneLabel = segment.microphone === 'unknown'
          ? 'mic unknown'
          : segment.microphone === 'unmuted' ? 'mic on' : 'muted';
        const description = `${timeLabel.format(segment.start)}–${timeLabel.format(segment.end)} · ` +
          `${formatDuration(segment.end - segment.start)} · in call · ${cameraLabel} · ${microphoneLabel}`;
        bar.tabIndex = 0;
        bar.setAttribute('aria-label', `${name}: ${description}`);
        bar.addEventListener('pointerenter', event =>
          showSegmentTooltip(bar, name, segment, event)
        );
        bar.addEventListener('pointermove', event =>
          positionSegmentTooltip(bar, event)
        );
        bar.addEventListener('pointerleave', () => hideSegmentTooltip(bar));
        bar.addEventListener('focus', () =>
          showSegmentTooltip(bar, name, segment)
        );
        bar.addEventListener('blur', () => hideSegmentTooltip(bar));
        track.append(bar);
      }
      row.append(identity, track);
      dayTimeline.append(row);
    }

    const now = state.generatedAt;
    let nowLine = null;
    if (now >= range.from && now < range.to) {
      nowLine = element('div', 'day-current-time-line');
      nowLine.setAttribute('aria-label', `Current time ${timeLabel.format(now)}`);
      nowLine.append(element('span', 'current-time-label', `Now ${timeLabel.format(now)}`));
      dayTimeline.append(nowLine);
    }
    calendar.replaceChildren(dayTimeline);
    if (nowLine) {
      requestAnimationFrame(() => {
        const containerRect = dayTimeline.getBoundingClientRect();
        const hoursRect = hours.getBoundingClientRect();
        const fraction = (now - range.from) / DAY;
        const top = hoursRect.top - containerRect.top + 16;
        nowLine.style.left = `${hoursRect.left - containerRect.left + hoursRect.width * fraction}px`;
        nowLine.style.top = `${top}px`;
        nowLine.style.height = `${Math.max(0, dayTimeline.scrollHeight - top)}px`;
      });
    }
  };

  const dayStart = date => {
    const parts = istParts(date);
    return istDate(parts.year, parts.month, parts.day);
  };

  const istKey = date => {
    const parts = istParts(date);
    return `${parts.year}-${String(parts.month + 1).padStart(2, '0')}-${String(parts.day).padStart(2, '0')}`;
  };

  const renderWeek = range => {
    const groups = groupByName(filteredSpans());
    if (!groups.length) return emptyState();
    const grid = element('div', 'week-grid');
    grid.append(element('div', 'heading', 'Person'));
    const days = [];
    for (let index = 0; index < 7; index++) {
      const start = new Date(range.from.getTime() + index * DAY);
      days.push(start);
      grid.append(element('div', 'heading', dayLabel.format(start)));
    }
    let maximum = 1;
    const values = groups.map(([, spans]) => days.map(start =>
      durationFor(spans, start, new Date(start.getTime() + DAY))
    ));
    for (const row of values) for (const value of row) maximum = Math.max(maximum, value);

    groups.forEach(([name], rowIndex) => {
      grid.append(element('div', 'person-name', name));
      values[rowIndex].forEach(value => {
        const cell = element('div', 'heat-cell');
        cell.style.setProperty('--heat', `${Math.round(15 + 70 * value / maximum)}%`);
        cell.append(element('strong', '', formatDuration(value)));
        cell.append(element('small', '', value ? 'present' : '—'));
        grid.append(cell);
      });
    });
    calendar.replaceChildren(grid);
  };

  const renderMonth = range => {
    const spans = filteredSpans();
    const firstParts = istParts(range.from);
    const weekday = (firstParts.weekday + 6) % 7;
    const gridFrom = new Date(range.from.getTime() - weekday * DAY);
    const grid = element('div', 'month-grid');
    ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun']
      .forEach(day => grid.append(element('div', 'heading', day)));
    for (let index = 0; index < 42; index++) {
      const start = new Date(gridFrom.getTime() + index * DAY);
      const end = new Date(start.getTime() + DAY);
      const parts = istParts(start);
      const cell = element('div', parts.month === firstParts.month ? '' : 'outside');
      cell.append(element('div', 'day-number', String(parts.day)));
      const duration = durationFor(spans, start, end);
      if (duration) {
        const present = groupByName(spans.filter(span => clipped(span, start, end)))
          .map(([name]) => name);
        cell.append(element('div', 'day-total', formatDuration(duration)));
        cell.append(element('div', 'day-people', present.join(', ')));
      }
      grid.append(cell);
    }
    calendar.replaceChildren(grid);
  };

  const renderYear = range => {
    const spans = filteredSpans();
    if (!spans.length) return emptyState();
    const year = istParts(range.from).year;
    const grid = element('div', 'year-grid');
    for (let month = 0; month < 12; month++) {
      const from = istDate(year, month, 1);
      const to = istDate(year, month + 1, 1);
      const monthSpans = spans.filter(span => clipped(span, from, to));
      const card = element('article', 'month-card');
      card.append(element('h3', '', monthOnly.format(from)));
      card.append(element('div', 'big', formatDuration(durationFor(monthSpans, from, to))));
      const people = new Set(monthSpans.map(span => span.name)).size;
      const days = activeDayKeys(monthSpans, from, to).size;
      card.append(element('p', '', `${people} people · ${days} active days`));
      grid.append(card);
    }
    calendar.replaceChildren(grid);
  };

  const render = () => {
    const range = rangeFor(state.view, state.anchor);
    document.querySelectorAll('[data-view]').forEach(button => {
      button.classList.toggle('active', button.dataset.view === state.view);
    });
    updatePeriodLabel(range);
    renderSummary(range);
    if (state.view === 'day') renderDay(range);
    if (state.view === 'week') renderWeek(range);
    if (state.view === 'month') renderMonth(range);
    if (state.view === 'year') renderYear(range);
  };

  const load = async () => {
    const range = rangeFor(state.view, state.anchor);
    status.textContent = 'Loading attendance…';
    try {
      const query = new URLSearchParams({
        from: range.from.toISOString(),
        to: range.to.toISOString()
      });
      const response = await fetch(`/attendance/api/spans?${query}`);
      if (response.status === 401) {
        location.assign('/attendance/login');
        return;
      }
      if (!response.ok) throw new Error(`Request failed (${response.status})`);
      const data = await response.json();
      state.spans = data.spans || [];
      state.media = data.media || [];
      state.monitorGaps = data.monitorGaps || [];
      state.generatedAt = new Date(data.generatedAt);
      state.botHeartbeatAt = data.botHeartbeatAt;
      state.monitorHeartbeatAt = data.monitorHeartbeatAt;
      updatePersonFilter();
      status.textContent = `Updated ${updatedTimeLabel.format(state.generatedAt)}`;
      renderHeartbeats();
      render();
    } catch (error) {
      status.textContent = error.message;
      calendar.replaceChildren(element('div', 'empty', 'Attendance could not be loaded.'));
    }
  };

  const move = direction => {
    const parts = istParts(state.anchor);
    if (state.view === 'day') state.anchor = istDate(parts.year, parts.month, parts.day + direction);
    if (state.view === 'week') state.anchor = istDate(parts.year, parts.month, parts.day + 7 * direction);
    if (state.view === 'month') state.anchor = istDate(parts.year, parts.month + direction, 1);
    if (state.view === 'year') state.anchor = istDate(parts.year + direction, 0, 1);
    load();
  };

  document.getElementById('previous').addEventListener('click', () => move(-1));
  document.getElementById('next').addEventListener('click', () => move(1));
  document.getElementById('today').addEventListener('click', () => {
    state.anchor = new Date();
    load();
  });
  document.querySelectorAll('[data-view]').forEach(button => {
    button.addEventListener('click', () => {
      state.view = button.dataset.view;
      localStorage.setItem('attendance-view', state.view);
      load();
    });
  });
  personFilter.addEventListener('change', () => {
    state.person = personFilter.value;
    render();
  });

  load();
  setInterval(load, 5_000);
})();
