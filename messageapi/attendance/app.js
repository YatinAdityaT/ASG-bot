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
    generatedAt: new Date(),
    person: ''
  };
  if (!views.includes(state.view)) state.view = 'week';

  const calendar = document.getElementById('calendar');
  const summary = document.getElementById('summary');
  const label = document.getElementById('period-label');
  const status = document.getElementById('refresh-status');
  const personFilter = document.getElementById('person-filter');

  const element = (tag, className, text) => {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  };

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

  const filteredMedia = () => state.person
    ? state.media.filter(span => span.name === state.person)
    : state.media;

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
    const media = filteredMedia();
    const people = new Set(spans.map(span => span.name));
    const total = durationFor(spans, range.from, range.to);
    const cameraOn = mediaDurationFor(media, 'camera', 'on', range.from, range.to);
    const micUnmuted = mediaDurationFor(media, 'microphone', 'unmuted', range.from, range.to);
    const days = activeDayKeys(spans, range.from, range.to).size;
    let longest = 0;
    for (const span of spans) {
      const overlap = clipped(span, range.from, range.to);
      if (overlap) longest = Math.max(longest, overlap.end - overlap.start);
    }
    const cards = [
      [people.size, 'People'],
      [formatDuration(total), 'In call'],
      [formatDuration(cameraOn), 'Camera on'],
      [formatDuration(micUnmuted), 'Mic unmuted'],
      [days, 'Active days'],
      [formatDuration(longest), 'Longest span']
    ];
    summary.replaceChildren(...cards.map(([value, cardLabel]) => {
      const card = element('article', 'summary-card');
      card.append(element('div', 'value', String(value)), element('div', 'label', cardLabel));
      return card;
    }));
  };

  const emptyState = () => {
    calendar.replaceChildren(element('div', 'empty', 'No attendance was recorded in this period.'));
  };

  const renderDay = range => {
    const groups = groupByName(filteredSpans());
    if (!groups.length) return emptyState();
    const fragment = document.createDocumentFragment();
    const head = element('div', 'timeline-head');
    head.append(element('div', '', 'Person'));
    const hours = element('div', 'hours');
    for (let hour = 0; hour < 24; hour += 3) {
      hours.append(element('span', '', hourLabel(hour)));
    }
    const timelineHours = element('div', 'timeline-hours');
    timelineHours.append(element('span', 'track-label', ''), hours);
    head.append(timelineHours);
    fragment.append(head);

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

      const lanes = element('div', 'timeline-lanes');
      const attendanceLane = element('div', 'timeline-lane');
      const attendanceTrack = element('div', 'timeline-track');
      attendanceLane.append(element('span', 'track-label', 'Call'), attendanceTrack);
      for (const span of spans) {
        const overlap = clipped(span, range.from, range.to);
        if (!overlap) continue;
        const bar = element('div', `span-bar${span.endReason === 'monitor_gap' ? ' gap' : ''}`);
        bar.style.left = `${((overlap.start - range.from) / DAY) * 100}%`;
        bar.style.width = `${((overlap.end - overlap.start) / DAY) * 100}%`;
        bar.title = `${timeLabel.format(overlap.start)}–${timeLabel.format(overlap.end)} (${formatDuration(overlap.end - overlap.start)})`;
        attendanceTrack.append(bar);
      }
      lanes.append(attendanceLane);

      for (const [kind, laneLabel] of [['camera', 'Cam'], ['microphone', 'Mic']]) {
        const lane = element('div', 'timeline-lane');
        const track = element('div', 'timeline-track media-track');
        lane.append(element('span', 'track-label', laneLabel), track);
        for (const span of personMedia.filter(item => item.kind === kind)) {
          const overlap = clippedMedia(span, range.from, range.to);
          if (!overlap) continue;
          const stateClass = `${kind}-${span.state}`;
          const gapClass = span.endReason === 'monitor_gap' ? ' gap' : '';
          const bar = element('div', `media-bar ${stateClass}${gapClass}`);
          bar.style.left = `${((overlap.start - range.from) / DAY) * 100}%`;
          bar.style.width = `${((overlap.end - overlap.start) / DAY) * 100}%`;
          bar.title = `${laneLabel} ${span.state}: ${timeLabel.format(overlap.start)}–${timeLabel.format(overlap.end)} (${formatDuration(overlap.end - overlap.start)})`;
          track.append(bar);
        }
        lanes.append(lane);
      }
      row.append(identity, lanes);
      fragment.append(row);
    }
    calendar.replaceChildren(fragment);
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
      state.generatedAt = new Date(data.generatedAt);
      updatePersonFilter();
      status.textContent = `Updated ${timeLabel.format(state.generatedAt)}`;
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
  setInterval(load, 60_000);
})();
