(function () {
  'use strict';

  var NS = (window.TimeStamp = window.TimeStamp || {});

  var viewport = null;
  var pivot = null;
  var items = [];
  var cards = [];
  var tunnelHoops = [];
  var matchedIds = null;
  var searchMode = 'context';
  var viewMode = 'ring';

  var TUNNEL_STEP_Z = 270;
  var TUNNEL_SLOTS = [
    { x: -340, y: -56, ry: 20 },
    { x: 340, y: -44, ry: -20 },
    { x: -355, y: 74, ry: 22 },
    { x: 355, y: 66, ry: -22 }
  ];

  var currentAngle = 0;
  var targetAngle = 0;
  var velocity = 0;
  var tunnelPos = 0;
  var targetTunnelPos = 0;
  var tunnelVel = 0;
  var radius = 580;
  var isDragging = false;
  var dragStartX = 0;
  var dragLastX = 0;
  var dragLastY = 0;
  var dragDistance = 0;
  var tiltX = 0;
  var tiltY = 0;
  var targetTiltX = 0;
  var targetTiltY = 0;
  var activeId = null;
  var rafId = null;
  var introScale = 0.92;

  var callbacks = {
    onInspect: function () {},
    onActiveChange: function () {}
  };

  function escapeHtml(s) {
    return String(s || '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function normalizeAngle(deg) {
    return ((deg % 360) + 540) % 360 - 180;
  }

  function formatDuration(sec) {
    var s = Math.max(0, Math.round(sec || 0));
    var m = Math.floor(s / 60);
    var rem = s % 60;
    return m + ':' + (rem < 10 ? '0' : '') + rem;
  }

  function buildWaveformSvg(entryId) {
    var bars = [];
    var seed = 0;
    for (var k = 0; k < entryId.length; k++) {
      seed += entryId.charCodeAt(k) * (k + 1);
    }
    for (var i = 0; i < 24; i++) {
      var h = 6 + Math.round(Math.abs(Math.sin((i + 1) * 0.65 + seed) * Math.cos(i * 0.28)) * 22);
      var y = 16 - h / 2;
      var active = i < 14;
      bars.push(
        '<rect x="' +
          (i * 9 + 2) +
          '" y="' +
          y.toFixed(1) +
          '" width="5" height="' +
          h +
          '" rx="2" fill="' +
          (active ? 'currentColor' : 'rgba(14,116,144,0.22)') +
          '" />'
      );
    }
    return '<svg viewBox="0 0 220 32" class="card-wave-svg" aria-hidden="true">' + bars.join('') + '</svg>';
  }

  function buildVideoPreviewHtml(entry) {
    var theme = entry.videoTheme || 'studio';
    var badge = theme === 'lighthouse' ? 'SUPER-8 · 18FPS' : theme === 'y2k' ? 'HI8 · 23:59:50' : theme === 'lunar' ? 'CRT · ARCHIVE' : '1080P · MP4';
    return (
      '<div class="card-video-frame theme-' +
      escapeHtml(theme) +
      '">' +
      '<div class="video-scanlines"></div>' +
      '<div class="video-grid-horizon"></div>' +
      '<div class="video-reticle">' +
      '<span class="reticle-play">▶</span>' +
      '</div>' +
      '<div class="video-hud-row">' +
      '<span class="mono">' +
      badge +
      '</span>' +
      '<span class="mono">00:' +
      (entry.durationSec < 10 ? '0' : '') +
      (entry.durationSec || 24) +
      '</span>' +
      '</div>' +
      '</div>'
    );
  }

  function buildCardBodyHtml(entry) {
    if (entry.type === 'photo') {
      var art = entry.photoDataUrl
        ? '<img src="' + escapeHtml(entry.photoDataUrl) + '" alt="' + escapeHtml(entry.title) + '" class="card-photo-img" />'
        : NS.Data.renderPhotoArt(entry.photoArtId, entry.title, entry.dateDisplay);
      return '<div class="card-media-plate">' + art + '</div>';
    }
    if (entry.type === 'video') {
      return buildVideoPreviewHtml(entry);
    }
    if (entry.type === 'voice') {
      return (
        '<div class="card-voice-box">' +
        buildWaveformSvg(entry.id) +
        '<p class="card-excerpt">“' +
        escapeHtml(entry.transcript.slice(0, 108)) +
        (entry.transcript.length > 108 ? '…' : '') +
        '”</p>' +
        '<span class="mono card-duration">' +
        formatDuration(entry.durationSec) +
        ' · KARAOKE SYNC</span>' +
        '</div>'
      );
    }
    if (entry.type === 'letter') {
      return (
        '<div class="card-letter-box">' +
        '<div class="letter-rule"></div>' +
        '<p class="card-excerpt">' +
        escapeHtml(entry.transcript.slice(0, 128)) +
        (entry.transcript.length > 128 ? '…' : '') +
        '</p>' +
        '</div>'
      );
    }
    // world dispatch
    return (
      '<div class="card-world-box">' +
      '<span class="mono world-kicker">HISTORICAL DISPATCH · UTC CACHE</span>' +
      '<p class="card-excerpt">' +
      escapeHtml(entry.transcript.slice(0, 126)) +
      (entry.transcript.length > 126 ? '…' : '') +
      '</p>' +
      '</div>'
    );
  }

  function getTypeLabel(type) {
    switch (type) {
      case 'voice':
        return 'VOICE';
      case 'video':
        return 'VIDEO';
      case 'photo':
        return 'PHOTO';
      case 'letter':
        return 'LETTER';
      case 'world':
        return 'WORLD';
      default:
        return 'RECORD';
    }
  }

  function buildCardElement(entry, index, total) {
    var el = document.createElement('article');
    el.className = 'holo-card type-' + entry.type;
    el.dataset.id = entry.id;
    el.setAttribute('tabindex', '0');

    var person = entry.personId ? NS.Data.PEOPLE[entry.personId] : null;
    var authorLabel = person ? person.name : 'World Cache';
    var monoBadge = person ? person.monogram : 'WD';
    var ringColor = person ? person.color : '#0e7490';

    var sharedPill = entry.sharedEventTitle
      ? '<span class="mono card-shared-pill" title="Shared family event">◈ ' + escapeHtml(entry.sharedEventTitle) + '</span>'
      : '';

    el.innerHTML =
      '<span class="corner tl"></span><span class="corner tr"></span>' +
      '<span class="corner bl"></span><span class="corner br"></span>' +
      '<div class="card-top-bar">' +
      '<span class="mono card-code">' +
      escapeHtml(entry.code) +
      '</span>' +
      '<span class="mono card-type-tag">' +
      getTypeLabel(entry.type) +
      '</span>' +
      '</div>' +
      '<div class="card-header-block">' +
      '<div class="card-date-line mono">' +
      escapeHtml(entry.fuzzyLabel || entry.dateDisplay) +
      '</div>' +
      '<h3 class="card-title">' +
      escapeHtml(entry.title) +
      '</h3>' +
      '</div>' +
      '<div class="card-body-slot">' +
      buildCardBodyHtml(entry) +
      '</div>' +
      '<div class="card-footer-bar">' +
      '<div class="card-author">' +
      '<span class="author-dot" style="background:' +
      ringColor +
      '">' +
      monoBadge +
      '</span>' +
      '<span class="author-name">' +
      escapeHtml(authorLabel) +
      '</span>' +
      '</div>' +
      sharedPill +
      '<button type="button" class="mono card-inspect-btn" data-inspect="' +
      escapeHtml(entry.id) +
      '">INSPECT</button>' +
      '</div>';

    el.addEventListener('click', function (ev) {
      if (dragDistance > 6) return;
      var inspectTrigger = ev.target.closest('.card-inspect-btn');
      var cardObj = cards[index];
      if (viewMode === 'tunnel') {
        var distFromCenter = cardObj ? Math.abs(cardObj.index - tunnelPos) : 0;
        if (inspectTrigger || (entry.id === activeId && distFromCenter < 0.35)) {
          NS.Audio.lock();
          callbacks.onInspect(entry);
        } else {
          spinToId(entry.id);
        }
        return;
      }
      var rel = cardObj ? normalizeAngle(cardObj.baseAngle - currentAngle) : 0;
      if (inspectTrigger || (entry.id === activeId && Math.abs(rel) < 15)) {
        NS.Audio.lock();
        callbacks.onInspect(entry);
      } else {
        spinToId(entry.id);
      }
    });

    el.addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter' || ev.key === ' ') {
        ev.preventDefault();
        NS.Audio.lock();
        callbacks.onInspect(entry);
      }
    });

    return {
      el: el,
      entry: entry,
      index: index,
      baseAngle: total > 0 ? (index / total) * 360 : 0,
      tierY: 0,
      isMatch: true
    };
  }

  function layoutCards() {
    if (!pivot) return;
    pivot.innerHTML = '';
    cards = [];
    tunnelHoops = [];

    var activeList = items;
    if (searchMode === 'isolate' && matchedIds) {
      activeList = items.filter(function (it) {
        return matchedIds.has(it.id);
      });
    }

    var n = activeList.length;
    if (n === 0) {
      activeId = null;
      tunnelPos = 0;
      targetTunnelPos = 0;
      callbacks.onActiveChange(null, -1, 0);
      return;
    }

    var useTwoTiers = n > 10;
    var tierHeight = window.innerHeight < 820 ? 96 : 106;
    radius = useTwoTiers
      ? Math.max(540, Math.min(720, n * 35))
      : Math.max(410, Math.min(600, n * 68));

    var prevYear = null;
    for (var i = 0; i < n; i++) {
      var entry = activeList[i];
      var year = (entry.dateAbout || '').slice(0, 4) || 'ERA';
      if (year !== prevYear) {
        prevYear = year;
        var hoopEl = document.createElement('div');
        hoopEl.className = 'tunnel-hoop';
        hoopEl.innerHTML = '<span class="tunnel-hoop-label mono">' + escapeHtml(year) + ' // ERA</span>';
        pivot.appendChild(hoopEl);
        tunnelHoops.push({ el: hoopEl, hoopIdx: i - 0.44, year: year });
      }

      var card = buildCardElement(entry, i, n);
      card.tierY = useTwoTiers ? (i % 2 === 0 ? -tierHeight : tierHeight) : 0;
      card.isMatch = !matchedIds || matchedIds.has(entry.id);
      if (matchedIds) {
        card.el.classList.toggle('is-match', card.isMatch);
        card.el.classList.toggle('is-dimmed', !card.isMatch);
      }
      pivot.appendChild(card.el);
      cards.push(card);
    }

    if (activeId) {
      var found = cards.find(function (c) {
        return c.entry.id === activeId;
      });
      if (found) {
        targetAngle = found.baseAngle;
        currentAngle = found.baseAngle;
        targetTunnelPos = found.index;
        tunnelPos = found.index;
      } else {
        targetAngle = cards[0].baseAngle;
        currentAngle = cards[0].baseAngle;
        targetTunnelPos = 0;
        tunnelPos = 0;
      }
    } else {
      targetAngle = cards[0].baseAngle;
      currentAngle = cards[0].baseAngle;
      targetTunnelPos = 0;
      tunnelPos = 0;
    }

    updateTransforms(true);
  }

  function updateTransforms(forceNotify) {
    if (!pivot) return;

    if (viewMode === 'tunnel') {
      pivot.style.transform =
        'translate3d(0, 0, 0) rotateX(' +
        (tiltY * 0.85).toFixed(2) +
        'deg) rotateY(' +
        (tiltX * 0.85).toFixed(2) +
        'deg)';

      for (var h = 0; h < tunnelHoops.length; h++) {
        var hoop = tunnelHoops[h];
        var hRelZ = -(hoop.hoopIdx - tunnelPos) * TUNNEL_STEP_Z;
        if (hRelZ > 220 || hRelZ < -2200) {
          hoop.el.style.display = 'none';
          continue;
        }
        hoop.el.style.display = 'block';
        var hOpacity =
          hRelZ <= 0
            ? Math.max(0, 1 + hRelZ / 2150) * 0.85
            : Math.max(0, 1 - hRelZ / 200) * 0.85;
        hoop.el.style.opacity = hOpacity.toFixed(3);
        hoop.el.style.transform = 'translate(-50%, -50%) translateZ(' + hRelZ.toFixed(1) + 'px)';
      }

      if (cards.length === 0) return;

      var bestTunnelCard = null;
      var bestDelta = Infinity;

      for (var ti = 0; ti < cards.length; ti++) {
        var tc = cards[ti];
        var deltaIdx = tc.index - tunnelPos;
        var absDelta = Math.abs(deltaIdx);
        if (absDelta < bestDelta) {
          bestDelta = absDelta;
          bestTunnelCard = tc;
        }

        var relZ = -deltaIdx * TUNNEL_STEP_Z;
        if (relZ > 250 || relZ < -2200) {
          tc.el.style.visibility = 'hidden';
          tc.el.style.opacity = '0';
          tc.el.style.pointerEvents = 'none';
          tc.el.classList.remove('is-front');
          continue;
        }

        tc.el.style.visibility = 'visible';
        var slot = TUNNEL_SLOTS[tc.index % TUNNEL_SLOTS.length];
        var focus = Math.exp(-Math.pow(deltaIdx / 0.62, 2));
        var flare = deltaIdx < 0 ? 1 + Math.abs(deltaIdx) * 0.85 : 1;

        var x = slot.x * (1 - focus) * flare;
        var y = slot.y * (1 - focus) * flare - 14 * focus;
        var ry = slot.ry * (1 - focus);

        var tOpacity =
          relZ <= 0
            ? Math.pow(Math.max(0, 1 + relZ / 2150), 1.15)
            : Math.max(0, 1 - relZ / 225);

        if (matchedIds && searchMode === 'context' && !tc.isMatch) {
          tOpacity = Math.min(tOpacity, 0.18);
          x *= 1.12;
        }

        var tScale =
          relZ <= 0
            ? 0.84 + focus * 0.24
            : 1.08 + (relZ / 250) * 0.14;

        var tIsFront = relZ <= 90 && relZ >= -1650 && tOpacity > 0.16;
        tc.el.style.transform =
          'translate(-50%, -50%) translate3d(' +
          x.toFixed(1) +
          'px, ' +
          y.toFixed(1) +
          'px, ' +
          (relZ + focus * 40).toFixed(1) +
          'px) rotateY(' +
          ry.toFixed(2) +
          'deg) scale(' +
          tScale.toFixed(3) +
          ')';
        tc.el.style.opacity = tOpacity.toFixed(3);
        tc.el.style.zIndex = String(Math.max(1, Math.round(1200 + relZ)) + (tc.isMatch ? 30 : 0));
        tc.el.style.pointerEvents = tIsFront ? 'auto' : 'none';
        tc.el.classList.toggle('is-front', tIsFront);
      }

      if (bestTunnelCard) {
        for (var tj = 0; tj < cards.length; tj++) {
          cards[tj].el.classList.toggle('is-active', cards[tj] === bestTunnelCard);
        }
        if (bestTunnelCard.entry.id !== activeId || forceNotify) {
          if (bestTunnelCard.entry.id !== activeId && Math.abs(tunnelVel) > 0.004) {
            NS.Audio.tick();
          }
          activeId = bestTunnelCard.entry.id;
          callbacks.onActiveChange(bestTunnelCard.entry, bestTunnelCard.index, cards.length);
        }
      }
      return;
    }

    // Ring mode
    for (var hk = 0; hk < tunnelHoops.length; hk++) {
      tunnelHoops[hk].el.style.display = 'none';
    }

    var rx = -3;
    var ty = 0;
    var tz = -(radius - 70);
    var sc = introScale;

    pivot.style.transform =
      'translate3d(0, ' +
      ty +
      'px, ' +
      tz +
      'px) rotateX(' +
      (rx + tiltY).toFixed(2) +
      'deg) rotateY(' +
      tiltX.toFixed(2) +
      'deg) scale3d(' +
      sc.toFixed(3) +
      ', ' +
      sc.toFixed(3) +
      ', ' +
      sc.toFixed(3) +
      ')';

    if (cards.length === 0) return;

    var closestCard = null;
    var closestAbs = Infinity;

    for (var i = 0; i < cards.length; i++) {
      var c = cards[i];
      c.el.style.visibility = 'visible';
      var rel = normalizeAngle(c.baseAngle - currentAngle);
      var absRel = Math.abs(rel);
      if (absRel < closestAbs) {
        closestAbs = absRel;
        closestCard = c;
      }

      var rad = (rel * Math.PI) / 180;
      var cos = Math.cos(rad);
      var depthT = (cos + 1) * 0.5; // 0 at back, 1 at dead front

      var focusBoost = absRel < 22 ? (1 - absRel / 22) * 44 : 0;
      var matchOffset = matchedIds && searchMode === 'context' && !c.isMatch ? -72 : 0;
      var z = radius + focusBoost + matchOffset;
      var scale = 0.8 + depthT * 0.24 + (absRel < 14 ? 0.03 : 0);

      var opacity = 0.14 + Math.pow(depthT, 1.35) * 0.86;
      if (matchedIds && searchMode === 'context' && !c.isMatch) {
        opacity = Math.min(opacity, 0.22);
      }

      var isFront = cos > 0.12;
      c.el.style.transform =
        'translate(-50%, -50%) rotateY(' +
        rel.toFixed(2) +
        'deg) translateY(' +
        c.tierY +
        'px) translateZ(' +
        z.toFixed(1) +
        'px) scale(' +
        scale.toFixed(3) +
        ')';
      c.el.style.opacity = opacity.toFixed(3);
      c.el.style.zIndex = String(Math.round(depthT * 900) + (c.isMatch ? 40 : 0));
      c.el.style.pointerEvents = isFront ? 'auto' : 'none';
      c.el.classList.toggle('is-front', isFront);
    }

    if (closestCard) {
      for (var j = 0; j < cards.length; j++) {
        cards[j].el.classList.toggle('is-active', cards[j] === closestCard);
      }
      if (closestCard.entry.id !== activeId || forceNotify) {
        if (closestCard.entry.id !== activeId && Math.abs(velocity) > 0.05) {
          NS.Audio.tick();
        }
        activeId = closestCard.entry.id;
        callbacks.onActiveChange(closestCard.entry, closestCard.index, cards.length);
      }
    }
  }

  function clampTunnelPos(val) {
    var maxIdx = Math.max(0, cards.length - 1);
    return Math.max(0, Math.min(maxIdx, val));
  }

  function tick() {
    if (introScale < 0.999) {
      introScale += (1 - introScale) * 0.09;
      if (1 - introScale < 0.002) introScale = 1;
    }

    if (viewMode === 'tunnel') {
      if (!isDragging) {
        if (Math.abs(tunnelVel) > 0.001) {
          targetTunnelPos = clampTunnelPos(targetTunnelPos + tunnelVel);
          tunnelVel *= 0.88;
          if (NS.Chamber) NS.Chamber.setVelocity(tunnelVel * 28);
        } else {
          tunnelVel = 0;
        }
      }
      var tDiff = targetTunnelPos - tunnelPos;
      if (Math.abs(tDiff) > 0.001) {
        tunnelPos += tDiff * 0.14;
      } else {
        tunnelPos = targetTunnelPos;
      }
    } else {
      if (!isDragging) {
        if (Math.abs(velocity) > 0.015) {
          targetAngle += velocity;
          velocity *= 0.92;
          if (NS.Chamber) NS.Chamber.setVelocity(velocity);
        } else {
          velocity = 0;
        }
      }

      var diff = targetAngle - currentAngle;
      if (Math.abs(diff) > 0.01) {
        currentAngle += diff * 0.14;
      } else {
        currentAngle = targetAngle;
      }
    }

    tiltX += (targetTiltX - tiltX) * 0.08;
    tiltY += (targetTiltY - tiltY) * 0.08;

    updateTransforms(false);
    rafId = requestAnimationFrame(tick);
  }

  function onPointerDown(ev) {
    if (ev.button !== 0 && ev.pointerType === 'mouse') return;
    if (ev.target.closest('button, input, select, textarea, a')) return;
    isDragging = true;
    dragStartX = ev.clientX;
    dragLastX = ev.clientX;
    dragLastY = ev.clientY;
    dragDistance = 0;
    velocity = 0;
    tunnelVel = 0;
    viewport.classList.add('is-grabbing');
  }

  function onPointerMove(ev) {
    if (viewport) {
      var rect = viewport.getBoundingClientRect();
      if (rect.width >= 20 && rect.height >= 20) {
        var nx = Math.max(-1, Math.min(1, ((ev.clientX - rect.left) / rect.width - 0.5) * 2));
        var ny = Math.max(-1, Math.min(1, ((ev.clientY - rect.top) / rect.height - 0.5) * 2));
        targetTiltX = nx * 3.2;
        targetTiltY = -ny * 2.4;
      } else {
        targetTiltX = 0;
        targetTiltY = 0;
      }
    }
    if (!isDragging) return;
    var dx = ev.clientX - dragLastX;
    var dy = ev.clientY - dragLastY;
    dragLastX = ev.clientX;
    dragLastY = ev.clientY;
    dragDistance += Math.hypot(dx, dy);

    if (viewMode === 'tunnel') {
      var primary = Math.abs(dy) >= Math.abs(dx) ? -dy : -dx;
      var deltaStep = primary * 0.008;
      targetTunnelPos = clampTunnelPos(targetTunnelPos + deltaStep);
      tunnelPos = clampTunnelPos(tunnelPos + deltaStep * 0.7);
      tunnelVel = deltaStep * 0.75;
      if (NS.Chamber) NS.Chamber.setVelocity(tunnelVel * 28);
      return;
    }

    var deltaDeg = -dx * 0.32;
    targetAngle += deltaDeg;
    currentAngle += deltaDeg * 0.7;
    velocity = deltaDeg * 0.85;
    if (NS.Chamber) NS.Chamber.setVelocity(velocity);
  }

  function onPointerUp() {
    if (!isDragging) return;
    isDragging = false;
    viewport.classList.remove('is-grabbing');
    if (viewMode === 'tunnel') {
      if (Math.abs(tunnelVel) < 0.04 && cards.length > 0) {
        targetTunnelPos = clampTunnelPos(Math.round(targetTunnelPos));
      }
      return;
    }
    // Snap softly to nearest card when drag ends gently
    if (Math.abs(velocity) < 0.8 && cards.length > 0) {
      snapNearest();
    }
  }

  function snapNearest() {
    if (cards.length === 0) return;
    var best = cards[0];
    var bestAbs = Infinity;
    for (var i = 0; i < cards.length; i++) {
      var abs = Math.abs(normalizeAngle(cards[i].baseAngle - targetAngle));
      if (abs < bestAbs) {
        bestAbs = abs;
        best = cards[i];
      }
    }
    targetAngle = currentAngle + normalizeAngle(best.baseAngle - currentAngle);
  }

  function onWheel(ev) {
    ev.preventDefault();
    if (viewMode === 'tunnel') {
      var tDelta = Math.abs(ev.deltaY) >= Math.abs(ev.deltaX) ? ev.deltaY : ev.deltaX;
      var stepPos = tDelta * 0.0042;
      targetTunnelPos = clampTunnelPos(targetTunnelPos + stepPos);
      tunnelVel = stepPos * 0.28;
      if (NS.Chamber) NS.Chamber.setVelocity(tDelta * 0.04);
      return;
    }
    var delta = Math.abs(ev.deltaX) > Math.abs(ev.deltaY) ? ev.deltaX : ev.deltaY;
    var stepDeg = delta * 0.18;
    targetAngle += stepDeg;
    velocity = stepDeg * 0.25;
    if (NS.Chamber) NS.Chamber.setVelocity(stepDeg);
  }

  function spinToId(id) {
    var card = cards.find(function (c) {
      return c.entry.id === id;
    });
    if (!card) return false;
    if (viewMode === 'tunnel') {
      targetTunnelPos = card.index;
      tunnelVel = 0;
      NS.Audio.tick();
      return true;
    }
    var delta = normalizeAngle(card.baseAngle - currentAngle);
    targetAngle = currentAngle + delta;
    velocity = 0;
    NS.Audio.tick();
    return true;
  }

  function step(dir) {
    if (cards.length === 0) return;
    var idx = cards.findIndex(function (c) {
      return c.entry.id === activeId;
    });
    if (idx < 0) idx = 0;
    var nextIdx = (idx + dir + cards.length) % cards.length;
    spinToId(cards[nextIdx].entry.id);
  }

  function setItems(nextItems, nextMatchedIds, nextSearchMode) {
    items = nextItems || [];
    matchedIds = nextMatchedIds || null;
    searchMode = nextSearchMode || 'context';
    layoutCards();
    if (matchedIds && matchedIds.size > 0) {
      var activeMatched = cards.some(function (c) {
        return c.entry.id === activeId && c.isMatch;
      });
      if (!activeMatched) {
        var firstMatch = cards.find(function (c) {
          return c.isMatch;
        });
        if (firstMatch) spinToId(firstMatch.entry.id);
      }
    }
  }

  function setViewMode(mode) {
    var nextMode = mode === 'tunnel' ? 'tunnel' : 'ring';
    var idx = cards.findIndex(function (c) {
      return c.entry.id === activeId;
    });
    if (idx < 0) idx = 0;

    if (nextMode === 'tunnel' && viewMode !== 'tunnel') {
      tunnelPos = idx;
      targetTunnelPos = idx;
      tunnelVel = 0;
    } else if (nextMode === 'ring' && viewMode !== 'ring' && cards[idx]) {
      currentAngle = cards[idx].baseAngle;
      targetAngle = cards[idx].baseAngle;
      velocity = 0;
    }

    viewMode = nextMode;
    updateTransforms(false);
  }

  function getActiveEntry() {
    var found = cards.find(function (c) {
      return c.entry.id === activeId;
    });
    return found ? found.entry : null;
  }

  function init(viewportEl, pivotEl, opts) {
    viewport = viewportEl;
    pivot = pivotEl;
    if (opts && opts.onInspect) callbacks.onInspect = opts.onInspect;
    if (opts && opts.onActiveChange) callbacks.onActiveChange = opts.onActiveChange;

    viewport.addEventListener('pointerdown', onPointerDown);
    window.addEventListener('pointermove', onPointerMove);
    window.addEventListener('pointerup', onPointerUp);
    window.addEventListener('pointercancel', onPointerUp);
    viewport.addEventListener('wheel', onWheel, { passive: false });
    window.addEventListener('resize', function () {
      layoutCards();
    });

    rafId = requestAnimationFrame(tick);
  }

  NS.Ring3D = {
    init: init,
    setItems: setItems,
    spinToId: spinToId,
    step: step,
    setViewMode: setViewMode,
    getActiveEntry: getActiveEntry
  };
})();
