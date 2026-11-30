const test = require('node:test');
const assert = require('node:assert/strict');

const {
  openRoster,
  mergeCachedRoster
} = require('../src/meet-roster.js');

test('opens the Meet participant roster', () => {
  let clicks = 0;
  const button = {
    getAttribute() { return 'false'; },
    click() { clicks += 1; }
  };
  const document = fakeDocument({
    'button[aria-label*="Show everyone" i]': button
  });

  assert.equal(openRoster(document), true);
  assert.equal(clicks, 1);
});

test('does not close an already-open participant roster', () => {
  let clicks = 0;
  const button = {
    getAttribute(name) {
      return name === 'aria-expanded' ? 'true' : null;
    },
    click() { clicks += 1; }
  };
  const document = fakeDocument({
    'button[aria-label*="Show everyone" i]': button
  });

  assert.equal(openRoster(document), true);
  assert.equal(clicks, 0);
});

test('keeps roster participants that are absent from the video grid', () => {
  const cached = new Map([
    ['aditi', { name: 'Aditi', cam: false, mic: 'muted' }],
    ['prakhar', { name: 'Prakhar', cam: false, mic: 'muted' }]
  ]);
  const observed = new Map([
    ['prakhar', { name: 'Prakhar', cam: true, mic: 'muted' }],
    ['yatin', { name: 'Yatin', cam: true, mic: 'muted' }]
  ]);

  const merged = mergeCachedRoster(observed, cached);
  assert.deepEqual([...merged.keys()], ['aditi', 'prakhar', 'yatin']);
  assert.equal(merged.get('prakhar').cam, true);
});

function fakeDocument(elements) {
  return {
    querySelector(selector) {
      return elements[selector] || null;
    }
  };
}
