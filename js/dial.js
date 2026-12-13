(function () {
  'use strict';

  var NS = (window.TimeStamp = window.TimeStamp || {});

  var dialSvg = null;
  var dialCenterLabel = null;
  var dialCenterSub = null;
  var stripYearsEl = null;
  var stripCellsEl = null;
  var wallContainerEl = null;

  var allEntries = [];
  var visibleEntries = [];
  var activeYear = 'ALL';
  var activeEntryId = null;
  var isDialDragging = false;

  var callbacks = {
    onSelectYear: function () {},
    onSelectEntry: function () {},
    onInspectEntry: function () {}
  };

  function escapeHtml(s) {
    return String(s || '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function dayOfYear(iso) {
    var parts = (iso || '2026-01-01').split('-');
    var y = parseInt(parts[0], 10) || 2026;
    var m = (parseInt(parts[1], 10) || 1) - 1;
    var d = parseInt(parts[2], 10) || 1;
    var cur = Date.UTC(y, m, d);
    var start = Date.UTC(y, 0, 1);
    return Math.max(0, Math.min(365, Math.floor((cur - start) / 86400000)));
  }

  function getEntryAngle(entry) {
    if (activeYear === 'ALL') {
      var minMs = Date.UTC(1969, 0, 1);
      var maxMs = Date.UTC(2027, 0, 1);
      var curMs = Date.parse((entry.dateAbout || '2026-01-01') + 'T12:00:00Z') || minMs;
      var ratio = Math.max(0, Math.min(1, (curMs - minMs) / (maxMs - minMs)));
      return ratio * 336 - 90; // 336 deg arc so 1969 and 2026 stay clearly separated
    }
    var doy = dayOfYear(entry.dateAbout);
    return (doy / 365) * 360 - 90;
  }

  function polar(cx, cy, r, deg) {
    var rad = (deg * Math.PI) / 180;
    return {
      x: cx + Math.cos(rad) * r,
      y: cy + Math.sin(rad) * r
    };
  }

  function renderOrbitalDial() {
    if (!dialSvg) return;
    var cx = 130;
    var cy = 130;
    var ringRadii = {
      arthur: 102,
      clara: 88,
      elena: 74,
      sam: 60
    };

    var parts = [];
    // Calibrated outer tick marks
    var tickCount = activeYear === 'ALL' ? 58 : 60;
    for (var t = 0; t < tickCount; t++) {
      var a = (t / tickCount) * 360 - 90;
      var major = t % 5 === 0;
      var p1 = polar(cx, cy, major ? 114 : 117, a);
      var p2 = polar(cx, cy, 122, a);
      parts.push(
        '<line x1="' +
          p1.x.toFixed(1) +
          '" y1="' +
          p1.y.toFixed(1) +
          '" x2="' +
          p2.x.toFixed(1) +
          '" y2="' +
          p2.y.toFixed(1) +
          '" class="' +
          (major ? 'dial-tick-major' : 'dial-tick-minor') +
          '" />'
      );
    }

    // Outer perimeter ring
    parts.push('<circle cx="130" cy="130" r="113" class="dial-outer-ring" />');

    // Family concentric rings
    NS.Data.PEOPLE_LIST.forEach(function (person) {
      var r = ringRadii[person.id] || 60;
      parts.push(
        '<circle cx="130" cy="130" r="' +
          r +
          '" class="dial-family-ring" stroke="' +
          person.color +
          '" />'
      );
    });

    // Shared event radial alignment beams
    var byEvent = {};
    visibleEntries.forEach(function (entry) {
      if (!entry.sharedEventId) return;
      if (!byEvent[entry.sharedEventId]) byEvent[entry.sharedEventId] = [];
      byEvent[entry.sharedEventId].push(entry);
    });
    Object.keys(byEvent).forEach(function (evtId) {
      var group = byEvent[evtId];
      if (group.length < 2) return;
      var avgAngle = getEntryAngle(group[0]);
      var pIn = polar(cx, cy, 46, avgAngle);
      var pOut = polar(cx, cy, 113, avgAngle);
      parts.push(
        '<line x1="' +
          pIn.x.toFixed(1) +
          '" y1="' +
          pIn.y.toFixed(1) +
          '" x2="' +
          pOut.x.toFixed(1) +
          '" y2="' +
          pOut.y.toFixed(1) +
          '" class="dial-event-beam" />'
      );
    });

    // Scanner needle aligned to active entry
    var activeEntry = visibleEntries.find(function (e) {
      return e.id === activeEntryId;
    });
    if (activeEntry) {
      var needleAngle = getEntryAngle(activeEntry);
      var n1 = polar(cx, cy, 42, needleAngle);
      var n2 = polar(cx, cy, 121, needleAngle);
      parts.push(
        '<line x1="' +
          n1.x.toFixed(1) +
          '" y1="' +
          n1.y.toFixed(1) +
          '" x2="' +
          n2.x.toFixed(1) +
          '" y2="' +
          n2.y.toFixed(1) +
          '" class="dial-scanner-needle" />'
      );
    }

    // Entry dots on their person's ring
    visibleEntries.forEach(function (entry) {
      var angle = getEntryAngle(entry);
      var r = entry.personId ? ringRadii[entry.personId] || 60 : 112;
      var pos = polar(cx, cy, r, angle);
      var person = entry.personId ? NS.Data.PEOPLE[entry.personId] : null;
      var fill = person ? person.color : '#22d3ee';
      var isActive = entry.id === activeEntryId;

      if (isActive) {
        parts.push(
          '<circle cx="' +
            pos.x.toFixed(1) +
            '" cy="' +
            pos.y.toFixed(1) +
            '" r="9" class="dial-node-halo" />'
        );
      }
      parts.push(
        '<circle cx="' +
          pos.x.toFixed(1) +
          '" cy="' +
          pos.y.toFixed(1) +
          '" r="' +
          (isActive ? '5.2' : '3.8') +
          '" fill="' +
          fill +
          '" class="dial-node' +
          (isActive ? ' is-active' : '') +
          '" data-entry-id="' +
          escapeHtml(entry.id) +
          '"><title>' +
          escapeHtml((person ? person.name + ' · ' : 'World · ') + entry.title + ' (' + entry.dateDisplay + ')') +
          '</title></circle>'
      );
    });

    // Center readout hub
    parts.push('<circle cx="130" cy="130" r="42" class="dial-hub" />');

    dialSvg.innerHTML = parts.join('');

    if (dialCenterLabel && dialCenterSub) {
      if (activeEntry) {
        var dtParts = (activeEntry.dateDisplay || '').split(' ');
        dialCenterLabel.textContent = dtParts.length >= 3 ? dtParts[1] + ' ' + dtParts[2] : activeEntry.dateAbout;
        dialCenterSub.textContent = (activeEntry.dateAbout || '').slice(0, 4);
      } else {
        dialCenterLabel.textContent = activeYear === 'ALL' ? '1969–26' : activeYear;
        dialCenterSub.textContent = visibleEntries.length + ' ITEMS';
      }
    }
  }

  function renderCubeStrip() {
    if (!stripYearsEl || !stripCellsEl) return;

    var yearsMap = {};
    allEntries.forEach(function (e) {
      var y = (e.dateAbout || '').slice(0, 4);
      if (y) yearsMap[y] = (yearsMap[y] || 0) + 1;
    });
    var years = Object.keys(yearsMap).sort();

    var pills = ['<button type="button" class="year-pill' + (activeYear === 'ALL' ? ' is-active' : '') + '" data-year="ALL">ALL · ' + allEntries.length + '</button>'];
    years.forEach(function (y) {
      pills.push(
        '<button type="button" class="year-pill' +
          (activeYear === y ? ' is-active' : '') +
          '" data-year="' +
          escapeHtml(y) +
          '">' +
          escapeHtml(y) +
          '</button>'
      );
    });
    stripYearsEl.innerHTML = pills.join('');

    // Render illuminated cube cells for entries in current scope (grouped by date)
    var list = activeYear === 'ALL' ? allEntries : visibleEntries;
    var byDate = {};
    list.forEach(function (e) {
      if (!byDate[e.dateAbout]) byDate[e.dateAbout] = [];
      byDate[e.dateAbout].push(e);
    });

    var dates = Object.keys(byDate).sort();
    var cells = [];
    // Add decorative ambient unlit archive cubes between active dates for the Recordist wall feel
    dates.forEach(function (d, idx) {
      var group = byDate[d];
      var first = group[0];
      var isActive = group.some(function (g) {
        return g.id === activeEntryId;
      });
      var intensity = Math.min(3, group.length);
      cells.push(
        '<button type="button" class="cube-cell level-' +
          intensity +
          (isActive ? ' is-active' : '') +
          '" data-entry-id="' +
          escapeHtml(first.id) +
          '" title="' +
          escapeHtml(first.dateDisplay + ' · ' + group.length + (group.length === 1 ? ' entry' : ' entries')) +
          '">' +
          '<span class="cube-date mono">' +
          escapeHtml(d.slice(2, 7)) +
          '</span>' +
          '</button>'
      );
      if (idx < dates.length - 1) {
        cells.push('<span class="cube-spacer" aria-hidden="true"></span><span class="cube-spacer dim" aria-hidden="true"></span>');
      }
    });
    stripCellsEl.innerHTML = cells.join('');
  }

  function renderWallView() {
    if (!wallContainerEl) return;

    var wallYear = activeYear === 'ALL' ? '1969' : activeYear;
    var yearNum = parseInt(wallYear, 10) || 1969;
    var firstDay = new Date(Date.UTC(yearNum, 0, 1));
    var lead = firstDay.getUTCDay();
    var isLeap = (yearNum % 4 === 0 && yearNum % 100 !== 0) || yearNum % 400 === 0;
    var totalDays = isLeap ? 366 : 365;

    var countByDoy = {};
    var firstEntryByDoy = {};
    allEntries.forEach(function (e) {
      if ((e.dateAbout || '').slice(0, 4) === String(yearNum)) {
        var d = dayOfYear(e.dateAbout);
        countByDoy[d] = (countByDoy[d] || 0) + 1;
        if (!firstEntryByDoy[d]) firstEntryByDoy[d] = e;
      }
    });

    var gridCells = [];
    for (var i = 0; i < lead + totalDays; i++) {
      var dayIdx = i - lead;
      if (dayIdx < 0) {
        gridCells.push('<div class="wall-day is-pad"></div>');
        continue;
      }
      var count = countByDoy[dayIdx] || 0;
      var dt = new Date(Date.UTC(yearNum, 0, 1 + dayIdx));
      var label = dt.toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' });
      var linked = firstEntryByDoy[dayIdx];
      var isSelected = linked && linked.id === activeEntryId;

      if (linked) {
        gridCells.push(
          '<button type="button" class="wall-day is-lit level-' +
            Math.min(3, count) +
            (isSelected ? ' is-selected' : '') +
            '" data-entry-id="' +
            escapeHtml(linked.id) +
            '" title="' +
            escapeHtml(label + ' · ' + count + ' archive ' + (count === 1 ? 'entry' : 'entries')) +
            '"></button>'
        );
      } else {
        // Subtle ambient deterministic archive glow pattern for context
        var pulse = Math.abs((Math.sin(dayIdx * 12.9898 + yearNum) * 43758.5453) % 1);
        var ambient = pulse > 0.88 ? ' ambient-2' : pulse > 0.72 ? ' ambient-1' : '';
        gridCells.push('<div class="wall-day' + ambient + '" title="' + escapeHtml(label) + '"></div>');
      }
    }

    var cardsHtml = visibleEntries
      .map(function (entry) {
        var person = entry.personId ? NS.Data.PEOPLE[entry.personId] : null;
        var author = person ? person.name : 'World Daily Cache';
        var badge = person ? person.monogram : 'WD';
        var color = person ? person.color : '#0e7490';
        var isCurrent = entry.id === activeEntryId;
        return (
          '<article class="wall-record-card' +
          (isCurrent ? ' is-selected' : '') +
          '" data-entry-id="' +
          escapeHtml(entry.id) +
          '">' +
          '<div class="wall-card-top">' +
          '<span class="mono wall-code">' +
          escapeHtml(entry.code) +
          '</span>' +
          '<span class="mono wall-type">' +
          escapeHtml(entry.type.toUpperCase()) +
          '</span>' +
          '</div>' +
          '<h4 class="wall-card-title">' +
          escapeHtml(entry.title) +
          '</h4>' +
          '<div class="wall-card-meta">' +
          '<span class="author-dot" style="background:' +
          color +
          '">' +
          badge +
          '</span>' +
          '<span>' +
          escapeHtml(author) +
          ' · ' +
          escapeHtml(entry.dateDisplay) +
          '</span>' +
          '</div>' +
          '<p class="wall-card-excerpt">' +
          escapeHtml(entry.transcript.slice(0, 118)) +
          (entry.transcript.length > 118 ? '…' : '') +
          '</p>' +
          '<div class="wall-card-actions">' +
          '<button type="button" class="mono wall-btn-spin" data-spin-id="' +
          escapeHtml(entry.id) +
          '">OPEN IN 3D RING</button>' +
          '<button type="button" class="mono wall-btn-inspect" data-inspect-id="' +
          escapeHtml(entry.id) +
          '">INSPECT</button>' +
          '</div>' +
          '</article>'
        );
      })
      .join('');

    wallContainerEl.innerHTML =
      '<div class="wall-matrix-panel glass-panel">' +
      '<div class="wall-matrix-head">' +
      '<div>' +
      '<span class="mono wall-kicker">RECORDIST ARCHIVE WALL · ' +
      escapeHtml(wallYear) +
      '</span>' +
      '<h2 class="wall-heading">365-Day Illuminated Storage Matrix</h2>' +
      '</div>' +
      '<span class="mono wall-stat">' +
      visibleEntries.length +
      ' RECORDS IN VIEW</span>' +
      '</div>' +
      '<div class="wall-grid-scroll">' +
      '<div class="wall-days-grid">' +
      gridCells.join('') +
      '</div>' +
      '<div class="wall-months mono"><span>JAN</span><span>FEB</span><span>MAR</span><span>APR</span><span>MAY</span><span>JUN</span><span>JUL</span><span>AUG</span><span>SEP</span><span>OCT</span><span>NOV</span><span>DEC</span></div>' +
      '</div>' +
      '</div>' +
      '<div class="wall-records-grid">' +
      cardsHtml +
      '</div>';
  }

  function scrubDialFromPointer(ev) {
    if (!dialSvg || visibleEntries.length === 0) return;
    var rect = dialSvg.getBoundingClientRect();
    var cx = rect.left + rect.width / 2;
    var cy = rect.top + rect.height / 2;
    var pointerAngle = (Math.atan2(ev.clientY - cy, ev.clientX - cx) * 180) / Math.PI;

    var best = null;
    var bestDiff = Infinity;
    visibleEntries.forEach(function (entry) {
      var a = getEntryAngle(entry);
      var diff = Math.abs((((a - pointerAngle) % 360) + 540) % 360 - 180);
      if (diff < bestDiff) {
        bestDiff = diff;
        best = entry;
      }
    });
    if (best && best.id !== activeEntryId) {
      callbacks.onSelectEntry(best.id);
    }
  }

  function init(els, opts) {
    dialSvg = els.dialSvg;
    dialCenterLabel = els.dialCenterLabel;
    dialCenterSub = els.dialCenterSub;
    stripYearsEl = els.stripYears;
    stripCellsEl = els.stripCells;
    wallContainerEl = els.wallContainer;

    if (opts && opts.onSelectYear) callbacks.onSelectYear = opts.onSelectYear;
    if (opts && opts.onSelectEntry) callbacks.onSelectEntry = opts.onSelectEntry;
    if (opts && opts.onInspectEntry) callbacks.onInspectEntry = opts.onInspectEntry;

    if (dialSvg) {
      dialSvg.addEventListener('click', function (ev) {
        var dot = ev.target.closest('[data-entry-id]');
        if (dot) {
          callbacks.onSelectEntry(dot.getAttribute('data-entry-id'));
        }
      });
      dialSvg.addEventListener('pointerdown', function (ev) {
        if (ev.target.closest('[data-entry-id]')) return;
        isDialDragging = true;
        scrubDialFromPointer(ev);
      });
      window.addEventListener('pointermove', function (ev) {
        if (!isDialDragging) return;
        scrubDialFromPointer(ev);
      });
      window.addEventListener('pointerup', function () {
        isDialDragging = false;
      });
    }

    if (stripYearsEl) {
      stripYearsEl.addEventListener('click', function (ev) {
        var pill = ev.target.closest('[data-year]');
        if (!pill) return;
        callbacks.onSelectYear(pill.getAttribute('data-year'));
      });
    }

    if (stripCellsEl) {
      stripCellsEl.addEventListener('click', function (ev) {
        var cell = ev.target.closest('[data-entry-id]');
        if (!cell) return;
        callbacks.onSelectEntry(cell.getAttribute('data-entry-id'));
      });
    }

    if (wallContainerEl) {
      wallContainerEl.addEventListener('click', function (ev) {
        var spinBtn = ev.target.closest('[data-spin-id]');
        if (spinBtn) {
          callbacks.onSelectEntry(spinBtn.getAttribute('data-spin-id'), true);
          return;
        }
        var inspectBtn = ev.target.closest('[data-inspect-id]');
        if (inspectBtn) {
          callbacks.onInspectEntry(inspectBtn.getAttribute('data-inspect-id'));
          return;
        }
        var dayBtn = ev.target.closest('[data-entry-id]');
        if (dayBtn) {
          callbacks.onInspectEntry(dayBtn.getAttribute('data-entry-id'));
        }
      });
    }
  }

  function update(all, visible, year, currentId) {
    allEntries = all || [];
    visibleEntries = visible || [];
    activeYear = year || 'ALL';
    activeEntryId = currentId || null;
    renderOrbitalDial();
    renderCubeStrip();
    renderWallView();
  }

  function setActiveEntry(id) {
    activeEntryId = id;
    renderOrbitalDial();
    renderCubeStrip();
    if (wallContainerEl) {
      var cards = wallContainerEl.querySelectorAll('.wall-record-card');
      for (var i = 0; i < cards.length; i++) {
        cards[i].classList.toggle('is-selected', cards[i].getAttribute('data-entry-id') === id);
      }
    }
  }

  NS.Dial = {
    init: init,
    update: update,
    setActiveEntry: setActiveEntry
  };
})();
