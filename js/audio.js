(function () {
  'use strict';

  var NS = (window.TimeStamp = window.TimeStamp || {});

  var ctx = null;
  var enabled = false;
  var lastTickAt = 0;

  function ensureContext() {
    if (!enabled) return null;
    if (!ctx) {
      var AudioCtx = window.AudioContext || window.webkitAudioContext;
      if (!AudioCtx) return null;
      ctx = new AudioCtx();
    }
    if (ctx.state === 'suspended') {
      ctx.resume().catch(function () {});
    }
    return ctx;
  }

  function setEnabled(next) {
    enabled = Boolean(next);
    if (enabled) {
      ensureContext();
      lock();
    }
    return enabled;
  }

  function isEnabled() {
    return enabled;
  }

  function tick() {
    if (!enabled) return;
    var nowMs = performance.now();
    if (nowMs - lastTickAt < 45) return;
    lastTickAt = nowMs;

    var c = ensureContext();
    if (!c) return;
    var t = c.currentTime;
    var osc = c.createOscillator();
    var gain = c.createGain();
    osc.type = 'sine';
    osc.frequency.setValueAtTime(1180, t);
    osc.frequency.exponentialRampToValueAtTime(760, t + 0.032);
    gain.gain.setValueAtTime(0.0001, t);
    gain.gain.linearRampToValueAtTime(0.022, t + 0.005);
    gain.gain.exponentialRampToValueAtTime(0.0001, t + 0.035);
    osc.connect(gain);
    gain.connect(c.destination);
    osc.start(t);
    osc.stop(t + 0.04);
  }

  function lock() {
    if (!enabled) return;
    var c = ensureContext();
    if (!c) return;
    var t = c.currentTime;
    [660, 990].forEach(function (freq, idx) {
      var osc = c.createOscillator();
      var gain = c.createGain();
      var start = t + idx * 0.045;
      osc.type = 'triangle';
      osc.frequency.setValueAtTime(freq, start);
      gain.gain.setValueAtTime(0.0001, start);
      gain.gain.linearRampToValueAtTime(0.028, start + 0.012);
      gain.gain.exponentialRampToValueAtTime(0.0001, start + 0.16);
      osc.connect(gain);
      gain.connect(c.destination);
      osc.start(start);
      osc.stop(start + 0.18);
    });
  }

  function scan() {
    if (!enabled) return;
    var c = ensureContext();
    if (!c) return;
    var t = c.currentTime;
    var osc = c.createOscillator();
    var gain = c.createGain();
    osc.type = 'sine';
    osc.frequency.setValueAtTime(420, t);
    osc.frequency.exponentialRampToValueAtTime(1320, t + 0.14);
    gain.gain.setValueAtTime(0.0001, t);
    gain.gain.linearRampToValueAtTime(0.025, t + 0.025);
    gain.gain.exponentialRampToValueAtTime(0.0001, t + 0.16);
    osc.connect(gain);
    gain.connect(c.destination);
    osc.start(t);
    osc.stop(t + 0.17);
  }

  NS.Audio = {
    setEnabled: setEnabled,
    isEnabled: isEnabled,
    tick: tick,
    lock: lock,
    scan: scan
  };
})();
