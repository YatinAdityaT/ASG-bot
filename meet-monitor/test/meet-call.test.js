const test = require('node:test');
const assert = require('node:assert/strict');

const call = require('../src/meet-call.js');

test('leaves an active call', () => {
  let clicks = 0;
  const document = fakeDocument({
    leave: { click() { clicks += 1; } }
  });

  assert.equal(call.isInCall(document), true);
  assert.equal(call.leave(document), true);
  assert.equal(clicks, 1);
});

test('rejoins and waits until the call is active', async () => {
  let joined = false;
  let clicks = 0;
  const rejoin = {
    innerText: 'Rejoin',
    disabled: false,
    getAttribute() { return ''; },
    click() {
      clicks += 1;
      joined = true;
    }
  };
  const document = fakeDocument({
    inCall: () => joined,
    buttons: [
      button('Turn on microphone', () => {}),
      button('Turn on camera', () => {}),
      rejoin
    ]
  });

  assert.equal(await call.join(document, {
    attempts: 2,
    wait: async () => {}
  }), true);
  assert.equal(clicks, 1);
});

test('accepts the media permission step before joining', async () => {
  let joined = false;
  const clicks = [];
  const options = { inCall: () => joined, buttons: [] };
  const mic = button('Turn on microphone', () => {});
  const cam = button('Turn on camera', () => {});
  const allow = button('Allow microphone and camera', () => {
    clicks.push('allow');
    options.buttons = [mic, cam, join];
  });
  const join = button('Join now', () => {
    clicks.push('join');
    joined = true;
  });
  options.buttons = [allow, join];
  const document = fakeDocument(options);

  assert.equal(await call.join(document, {
    attempts: 3,
    wait: async () => {}
  }), true);
  assert.deepEqual(clicks, ['allow', 'join']);
});

test('turns camera and microphone off before joining', async () => {
  let joined = false;
  const clicks = [];
  const mic = button('Turn off microphone', () => {
    clicks.push('mic off');
    mic.innerText = 'Turn on microphone';
  });
  const cam = button('Turn off camera', () => {
    clicks.push('cam off');
    cam.innerText = 'Turn on camera';
  });
  const join = button('Join now', () => {
    clicks.push('join');
    joined = true;
  });
  const document = fakeDocument({
    inCall: () => joined,
    buttons: [mic, cam, join]
  });

  assert.equal(await call.join(document, {
    attempts: 4,
    wait: async () => {}
  }), true);
  assert.deepEqual(clicks, ['mic off', 'cam off', 'join']);
});

test('turns camera and microphone off when already in the call', async () => {
  const clicks = [];
  const mic = button('', () => {
    clicks.push('mic off');
    mic.label = 'Turn on microphone';
  });
  mic.label = 'Turn off microphone';
  mic.getAttribute = () => mic.label;
  const cam = button('', () => {
    clicks.push('cam off');
    cam.label = 'Turn on camera';
  });
  cam.label = 'Turn off camera';
  cam.getAttribute = () => cam.label;
  const document = fakeDocument({
    inCall: () => true,
    buttons: [mic, cam]
  });

  assert.equal(await call.join(document, {
    attempts: 3,
    wait: async () => {}
  }), true);
  assert.deepEqual(clicks, ['mic off', 'cam off']);
});

function button(innerText, click) {
  return {
    innerText,
    disabled: false,
    getAttribute() { return ''; },
    click
  };
}

function fakeDocument(options = {}) {
  return {
    querySelector(selector) {
      if (selector.includes('Leave call')) {
        if (typeof options.inCall === 'function' && options.inCall()) return {};
        return options.leave || null;
      }
      return null;
    },
    querySelectorAll() {
      return options.buttons || [];
    }
  };
}
