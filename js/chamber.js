(function () {
  'use strict';

  var NS = (window.TimeStamp = window.TimeStamp || {});

  var canvas = null;
  var ctx = null;
  var width = 0;
  var height = 0;
  var dpr = 1;
  var particles = [];
  var scanWave = 0;
  var velocityBoost = 0;
  var mode = 'ring';
  var rafId = null;
  var running = false;

  function isVaultTheme() {
    return document.documentElement.getAttribute('data-theme') === 'vault';
  }

  function resize() {
    if (!canvas) return;
    dpr = Math.min(window.devicePixelRatio || 1, 2);
    width = window.innerWidth;
    height = window.innerHeight;
    canvas.width = Math.round(width * dpr);
    canvas.height = Math.round(height * dpr);
    canvas.style.width = width + 'px';
    canvas.style.height = height + 'px';
    if (ctx) {
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    }
  }

  function seedParticles() {
    particles = [];
    var count = 52;
    for (var i = 0; i < count; i++) {
      particles.push({
        x: Math.random() * (width || 1400),
        y: Math.random() * (height || 900),
        r: 0.9 + Math.random() * 1.9,
        vx: (Math.random() - 0.5) * 0.22,
        vy: -0.12 - Math.random() * 0.25,
        alpha: 0.14 + Math.random() * 0.34,
        phase: Math.random() * Math.PI * 2
      });
    }
  }

  function drawFrame(now) {
    if (!running || !ctx) return;
    if (document.hidden) {
      rafId = requestAnimationFrame(drawFrame);
      return;
    }

    var t = now * 0.001;
    var vault = isVaultTheme();
    ctx.clearRect(0, 0, width, height);

    // Architectural light shafts (subtle off-white daylight or dark chamber beams)
    var shaftCount = 5;
    for (var s = 0; s < shaftCount; s++) {
      var sx = width * (0.14 + s * 0.18) + Math.sin(t * 0.18 + s) * 18;
      var grad = ctx.createLinearGradient(sx, 0, sx + 90, height);
      if (vault) {
        grad.addColorStop(0, 'rgba(34, 211, 238, 0.045)');
        grad.addColorStop(0.55, 'rgba(14, 116, 144, 0.02)');
        grad.addColorStop(1, 'rgba(6, 12, 18, 0)');
      } else {
        grad.addColorStop(0, 'rgba(255, 255, 255, 0.55)');
        grad.addColorStop(0.5, 'rgba(34, 211, 238, 0.045)');
        grad.addColorStop(1, 'rgba(226, 238, 242, 0)');
      }
      ctx.fillStyle = grad;
      ctx.beginPath();
      ctx.moveTo(sx - 45, 0);
      ctx.lineTo(sx + 55, 0);
      ctx.lineTo(sx + 165, height);
      ctx.lineTo(sx - 10, height);
      ctx.closePath();
      ctx.fill();
    }

    if (mode === 'tunnel') {
      // Vanishing-point corridor rings & radial guide rays
      var tcx = width * 0.5;
      var tcy = height * 0.47;
      var maxR = Math.min(width, height) * 0.54;
      var depthRings = 7;
      for (var dr = 0; dr < depthRings; dr++) {
        var frac = ((dr / depthRings) + (t * (0.04 + velocityBoost * 0.06))) % 1;
        var scaleR = 0.12 + Math.pow(frac, 1.55) * maxR;
        var alpha = (1 - frac * 0.55) * (vault ? 0.22 : 0.17);
        ctx.save();
        ctx.strokeStyle = vault
          ? 'rgba(34, 211, 238, ' + alpha.toFixed(3) + ')'
          : 'rgba(14, 116, 144, ' + alpha.toFixed(3) + ')';
        ctx.lineWidth = dr % 2 === 0 ? 1.2 : 0.8;
        if (dr % 2 === 1) ctx.setLineDash([6, 10]);
        ctx.beginPath();
        ctx.ellipse(tcx, tcy, scaleR * 1.45, scaleR * 0.9, 0, 0, Math.PI * 2);
        ctx.stroke();
        ctx.restore();
      }

      // 4 faint diagonal corridor guide beams radiating from vanishing point
      var rays = [
        [-1, -0.62],
        [1, -0.62],
        [-1, 0.62],
        [1, 0.62]
      ];
      ctx.save();
      ctx.strokeStyle = vault ? 'rgba(34, 211, 238, 0.08)' : 'rgba(14, 116, 144, 0.08)';
      ctx.lineWidth = 1;
      for (var ryIdx = 0; ryIdx < rays.length; ryIdx++) {
        var dx = rays[ryIdx][0];
        var dy = rays[ryIdx][1];
        ctx.beginPath();
        ctx.moveTo(tcx + dx * 48, tcy + dy * 48);
        ctx.lineTo(tcx + dx * width * 0.6, tcy + dy * height * 0.6);
        ctx.stroke();
      }
      ctx.restore();
    } else {
      // Perspective radial pedestal floor rings at lower-center
      var cx = width * 0.5;
      var cy = height * 0.72;
      var baseRx = Math.min(width * 0.44, 560);
      var ringRadii = [0.28, 0.48, 0.7, 0.94, 1.18];
      for (var r = 0; r < ringRadii.length; r++) {
        var rx = baseRx * ringRadii[r];
        var ry = rx * 0.24;
        ctx.save();
        ctx.strokeStyle = vault
          ? 'rgba(34, 211, 238, ' + (0.16 - r * 0.024) + ')'
          : 'rgba(14, 116, 144, ' + (0.15 - r * 0.022) + ')';
        ctx.lineWidth = r === 1 || r === 3 ? 1.2 : 0.8;
        if (r % 2 === 1) {
          ctx.setLineDash([4, 8]);
          ctx.lineDashOffset = -t * (12 + velocityBoost * 24) * (r === 1 ? 1 : -1);
        }
        ctx.beginPath();
        ctx.ellipse(cx, cy, rx, ry, 0, 0, Math.PI * 2);
        ctx.stroke();
        ctx.restore();
      }

      // Subtle pedestal crosshairs
      ctx.save();
      ctx.strokeStyle = vault ? 'rgba(34, 211, 238, 0.08)' : 'rgba(14, 116, 144, 0.08)';
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(cx - baseRx * 1.1, cy);
      ctx.lineTo(cx + baseRx * 1.1, cy);
      ctx.moveTo(cx, cy - baseRx * 0.26);
      ctx.lineTo(cx, cy + baseRx * 0.26);
      ctx.stroke();
      ctx.restore();
    }

    // Expanding cyan scan pulse when searching
    if (scanWave > 0.01) {
      var progress = 1 - scanWave;
      var scx = width * 0.5;
      var scy = mode === 'tunnel' ? height * 0.47 : height * 0.72;
      var sBase = Math.min(width * 0.44, 560);
      var scanRx = sBase * (0.2 + progress * 1.25);
      var scanRy = scanRx * (mode === 'tunnel' ? 0.62 : 0.26);
      ctx.save();
      ctx.strokeStyle = 'rgba(34, 211, 238, ' + (scanWave * 0.55).toFixed(3) + ')';
      ctx.lineWidth = 2.2;
      ctx.beginPath();
      ctx.ellipse(scx, mode === 'tunnel' ? scy : scy - progress * 110, scanRx, scanRy, 0, 0, Math.PI * 2);
      ctx.stroke();
      ctx.restore();
      scanWave *= 0.945;
      if (scanWave < 0.01) scanWave = 0;
    }

    // Drifting luminous dust / holographic motes
    var boost = 1 + velocityBoost * 4.5;
    var mcx = width * 0.5;
    var mcy = height * 0.47;
    for (var i = 0; i < particles.length; i++) {
      var p = particles[i];
      if (mode === 'tunnel') {
        var mdx = p.x - mcx;
        var mdy = p.y - mcy;
        var mdist = Math.hypot(mdx, mdy) || 1;
        var speed = (0.35 + velocityBoost * 2.2) * (0.5 + mdist / 420);
        p.x += (mdx / mdist) * speed;
        p.y += (mdy / mdist) * speed;
        if (p.x < -12 || p.x > width + 12 || p.y < -12 || p.y > height + 12) {
          var ang = Math.random() * Math.PI * 2;
          var spawnR = 16 + Math.random() * 70;
          p.x = mcx + Math.cos(ang) * spawnR;
          p.y = mcy + Math.sin(ang) * spawnR;
        }
      } else {
        p.x += (p.vx + Math.sin(t * 0.7 + p.phase) * 0.14) * boost;
        p.y += p.vy * (1 + velocityBoost * 0.6);
        if (p.y < -12) {
          p.y = height + 12;
          p.x = Math.random() * width;
        }
        if (p.x < -12) p.x = width + 12;
        if (p.x > width + 12) p.x = -12;
      }

      var pulse = 0.75 + 0.25 * Math.sin(t * 2 + p.phase);
      ctx.fillStyle = vault
        ? 'rgba(103, 232, 249, ' + (p.alpha * pulse).toFixed(3) + ')'
        : 'rgba(14, 116, 144, ' + (p.alpha * 0.65 * pulse).toFixed(3) + ')';
      ctx.beginPath();
      ctx.arc(p.x, p.y, p.r, 0, Math.PI * 2);
      ctx.fill();
    }

    velocityBoost *= 0.92;
    if (velocityBoost < 0.005) velocityBoost = 0;

    rafId = requestAnimationFrame(drawFrame);
  }

  function init(canvasEl) {
    canvas = canvasEl;
    if (!canvas) return;
    ctx = canvas.getContext('2d');
    resize();
    seedParticles();
    window.addEventListener('resize', resize);
    running = true;
    rafId = requestAnimationFrame(drawFrame);
  }

  function triggerScan() {
    scanWave = 1;
  }

  function setVelocity(v) {
    velocityBoost = Math.min(2.4, Math.abs(v) * 0.12);
  }

  function setMode(nextMode) {
    mode = nextMode === 'tunnel' ? 'tunnel' : 'ring';
  }

  function destroy() {
    running = false;
    if (rafId) cancelAnimationFrame(rafId);
    window.removeEventListener('resize', resize);
  }

  NS.Chamber = {
    init: init,
    triggerScan: triggerScan,
    setVelocity: setVelocity,
    setMode: setMode,
    destroy: destroy
  };
})();
