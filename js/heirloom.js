(function () {
  'use strict';

  var NS = (window.TimeStamp = window.TimeStamp || {});

  var state = {
    entries: [],
    viewMode: 'book', // 'book' | 'scroll'
    scope: 'family', // 'family' | 'all'
    sortOrder: 'asc', // 'asc' | 'desc'
    year: 'ALL',
    person: 'ALL',
    type: 'ALL',
    query: '',
    pageIndex: 0,
    soundEnabled: false,
    expandedWorld: new Set()
  };

  var playback = {
    entryId: null,
    isPlaying: false,
    offsetSec: 0,
    startMs: 0,
    durationSec: 28,
    rafId: null
  };

  var flipState = {
    isFlipping: false,
    timer: null,
    targetIndex: 0
  };

  var prevRadioPct = null;
  var audioCtx = null;
  var els = {};
  var uploadedPhotoDataUrl = null;
  var toastTimer = null;

  function escapeHtml(s) {
    return String(s || '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function formatSec(sec) {
    var s = Math.max(0, Math.floor(sec));
    var m = Math.floor(s / 60);
    var r = s % 60;
    return m + ':' + (r < 10 ? '0' : '') + r;
  }

  function formatHumanDate(iso) {
    var d = new Date(iso + 'T12:00:00Z');
    if (isNaN(d.getTime())) return iso;
    return d.toLocaleDateString('en-US', {
      weekday: 'long',
      month: 'long',
      day: 'numeric',
      year: 'numeric',
      timeZone: 'UTC'
    });
  }

  function showToast(msg) {
    if (!els.toast) return;
    els.toast.textContent = msg;
    els.toast.classList.add('is-visible');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () {
      els.toast.classList.remove('is-visible');
    }, 2600);
  }

  function playFoley(kind) {
    if (!state.soundEnabled) return;
    try {
      var AudioCtor = window.AudioContext || window.webkitAudioContext;
      if (!AudioCtor) return;
      if (!audioCtx) audioCtx = new AudioCtor();
      if (audioCtx.state === 'suspended') audioCtx.resume().catch(function () {});

      var now = audioCtx.currentTime;
      if (kind === 'slide') {
        // Crisp projector shutter ka-chunk
        var osc = audioCtx.createOscillator();
        var g = audioCtx.createGain();
        osc.type = 'triangle';
        osc.frequency.setValueAtTime(220, now);
        osc.frequency.exponentialRampToValueAtTime(70, now + 0.065);
        g.gain.setValueAtTime(0.08, now);
        g.gain.exponentialRampToValueAtTime(0.001, now + 0.07);
        osc.connect(g);
        g.connect(audioCtx.destination);
        osc.start(now);
        osc.stop(now + 0.075);
        return;
      }

      var dur = kind === 'tv' ? 0.16 : kind === 'radio' ? 0.18 : 0.13;
      var bufSize = Math.floor(audioCtx.sampleRate * dur);
      var buf = audioCtx.createBuffer(1, bufSize, audioCtx.sampleRate);
      var data = buf.getChannelData(0);
      for (var i = 0; i < bufSize; i++) {
        data[i] = (Math.random() * 2 - 1) * Math.sin((i / bufSize) * Math.PI);
      }

      var src = audioCtx.createBufferSource();
      src.buffer = buf;

      var filter = audioCtx.createBiquadFilter();
      filter.type = 'bandpass';
      filter.frequency.setValueAtTime(kind === 'radio' ? 950 : kind === 'tv' ? 2400 : 1800, now);
      if (kind === 'radio') {
        filter.frequency.exponentialRampToValueAtTime(2100, now + dur);
      }
      filter.Q.value = kind === 'radio' ? 1.8 : 0.9;

      var gain = audioCtx.createGain();
      gain.gain.setValueAtTime(kind === 'tv' ? 0.05 : 0.055, now);
      gain.gain.exponentialRampToValueAtTime(0.001, now + dur);

      src.connect(filter);
      filter.connect(gain);
      gain.connect(audioCtx.destination);
      src.start();
    } catch (e) {
      // Ignore audio errors
    }
  }

  function getActiveContainer(entryId) {
    if (state.viewMode === 'book') {
      if (state.type === 'video' && els.tvStage && els.tvStage.getAttribute('data-entry-id') === entryId) {
        return els.tvStage;
      }
      if (state.type === 'photo' && els.carouselStage && els.carouselStage.getAttribute('data-entry-id') === entryId) {
        return els.carouselStage;
      }
      if (state.type === 'voice' && els.radioStage && els.radioStage.getAttribute('data-entry-id') === entryId) {
        return els.radioStage;
      }
      if (els.spread && els.spread.getAttribute('data-entry-id') === entryId) {
        return els.spread;
      }
      return null;
    }
    return els.feed ? els.feed.querySelector('.hj-card[data-entry-id="' + entryId + '"]') : null;
  }

  function setPlayingVisuals(container, isOn) {
    if (!container) return;
    var btn = container.querySelector('.hj-play-btn');
    if (btn) {
      var isVid = container.getAttribute('data-entry-type') === 'video';
      btn.textContent = isOn ? '❚❚ Pause' : isVid ? '▶ Play' : '▶ Listen';
    }
    var targets = container.querySelectorAll('.hj-cassette, .hj-radio-cabinet, .hj-mini-radio');
    for (var i = 0; i < targets.length; i++) {
      targets[i].classList.toggle('is-playing', isOn);
    }
  }

  function stopPlayback() {
    if (playback.rafId) {
      cancelAnimationFrame(playback.rafId);
      playback.rafId = null;
    }
    var prevId = playback.entryId;
    playback.isPlaying = false;
    if (prevId) {
      setPlayingVisuals(getActiveContainer(prevId), false);
    }
  }

  function drawVideoFrame(canvas, entry, sec, dur) {
    if (!canvas) return;
    var ctx = canvas.getContext('2d');
    if (!ctx) return;
    var w = canvas.width;
    var h = canvas.height;
    var theme = entry.videoTheme || 'studio';

    ctx.clearRect(0, 0, w, h);

    if (theme === 'lighthouse') {
      var sky = ctx.createLinearGradient(0, 0, 0, h);
      sky.addColorStop(0, '#1e2c35');
      sky.addColorStop(0.65, '#3b5866');
      sky.addColorStop(1, '#263943');
      ctx.fillStyle = sky;
      ctx.fillRect(0, 0, w, h);

      var sweepAngle = -0.25 + Math.sin(sec * 1.1) * 0.35;
      ctx.save();
      ctx.translate(w * 0.28, h * 0.34);
      ctx.rotate(sweepAngle);
      var beam = ctx.createLinearGradient(0, 0, w * 0.85, 0);
      beam.addColorStop(0, 'rgba(255, 244, 204, 0.72)');
      beam.addColorStop(1, 'rgba(255, 244, 204, 0)');
      ctx.fillStyle = beam;
      ctx.beginPath();
      ctx.moveTo(0, -8);
      ctx.lineTo(w * 0.85, -72);
      ctx.lineTo(w * 0.85, 72);
      ctx.lineTo(0, 8);
      ctx.closePath();
      ctx.fill();
      ctx.restore();

      ctx.fillStyle = '#24201c';
      ctx.fillRect(0, h * 0.72, w, h * 0.28);
      ctx.fillStyle = '#faf7f2';
      ctx.fillRect(w * 0.25, h * 0.34, 22, h * 0.42);
      ctx.fillStyle = '#fde68a';
      ctx.beginPath();
      ctx.arc(w * 0.26 + 8, h * 0.34, 7, 0, Math.PI * 2);
      ctx.fill();
    } else if (theme === 'y2k') {
      ctx.fillStyle = '#231c17';
      ctx.fillRect(0, 0, w, h);
      var remain = Math.max(0, Math.ceil(10 - (sec % 12)));
      ctx.strokeStyle = 'rgba(244, 214, 152, 0.35)';
      ctx.lineWidth = 1.5;
      ctx.strokeRect(44, 30, w - 88, h - 60);
      ctx.fillStyle = remain === 0 ? '#f6d38b' : '#fff4d6';
      ctx.font = '600 40px Georgia, serif';
      ctx.textAlign = 'center';
      ctx.fillText(remain === 0 ? 'Midnight · 2000' : '11:59:' + (60 - remain < 10 ? '0' : '') + (60 - remain) + ' PM', w / 2, h / 2 + 10);
      ctx.fillStyle = 'rgba(250, 247, 242, 0.72)';
      ctx.font = '500 13px Inter, sans-serif';
      ctx.fillText('Maple Street Kitchen · Home Video', w / 2, h / 2 + 44);
    } else {
      var bg = ctx.createRadialGradient(w / 2, h / 2, 20, w / 2, h / 2, w * 0.62);
      bg.addColorStop(0, '#3a2d25');
      bg.addColorStop(1, '#1d1713');
      ctx.fillStyle = bg;
      ctx.fillRect(0, 0, w, h);

      for (var r = 0; r < 3; r++) {
        ctx.save();
        ctx.translate(w / 2, h / 2);
        ctx.rotate(sec * (0.35 + r * 0.2) * (r % 2 === 0 ? 1 : -1));
        ctx.strokeStyle = 'rgba(246, 229, 220, ' + (0.55 - r * 0.14) + ')';
        ctx.lineWidth = 1.8;
        ctx.setLineDash([24, 14]);
        ctx.beginPath();
        ctx.arc(0, 0, 42 + r * 26, 0, Math.PI * 2);
        ctx.stroke();
        ctx.restore();
      }
    }

    ctx.fillStyle = 'rgba(255, 253, 249, 0.85)';
    ctx.font = '500 12px Inter, sans-serif';
    ctx.textAlign = 'left';
    ctx.fillText((playback.isPlaying && playback.entryId === entry.id ? 'Playing · ' : 'Paused · ') + formatSec(sec) + ' / ' + formatSec(dur), 16, 24);
  }

  function updateCardPlaybackUi(entryId, sec) {
    var container = getActiveContainer(entryId);
    if (!container) return;
    var entry = state.entries.find(function (e) {
      return e.id === entryId;
    });
    if (!entry) return;

    var dur = Math.max(8, entry.durationSec || 28);
    var ratio = Math.max(0, Math.min(1, sec / dur));

    var timeEl = container.querySelector('.hj-timecode');
    if (timeEl) {
      timeEl.textContent = formatSec(sec) + ' / ' + formatSec(dur);
    }

    var fill = container.querySelector('.hj-progress-fill');
    if (fill) {
      fill.style.width = (ratio * 100).toFixed(1) + '%';
    }

    var scrub = container.querySelector('.hj-video-scrub');
    if (scrub) {
      scrub.value = String(Math.round(ratio * 1000));
    }

    var words = container.querySelectorAll('.hj-word');
    if (words.length > 0) {
      var wordIdx = Math.min(words.length - 1, Math.floor(ratio * words.length));
      for (var i = 0; i < words.length; i++) {
        words[i].classList.toggle('is-spoken', i < wordIdx);
        words[i].classList.toggle('is-current', i === wordIdx);
      }
    }

    var canvas = container.querySelector('.hj-video-canvas');
    if (canvas) {
      drawVideoFrame(canvas, entry, sec, dur);
    }
  }

  function playLoop(now) {
    if (!playback.isPlaying || !playback.entryId) return;
    var elapsed = playback.offsetSec + (now - playback.startMs) / 1000;
    if (elapsed >= playback.durationSec) {
      var doneId = playback.entryId;
      playback.offsetSec = 0;
      updateCardPlaybackUi(doneId, playback.durationSec);
      stopPlayback();
      return;
    }
    updateCardPlaybackUi(playback.entryId, elapsed);
    playback.rafId = requestAnimationFrame(playLoop);
  }

  function startOrTogglePlay(entryId, seekRatio) {
    var entry = state.entries.find(function (e) {
      return e.id === entryId;
    });
    if (!entry) return;
    var dur = Math.max(8, entry.durationSec || 28);

    if (typeof seekRatio === 'number') {
      if (playback.entryId !== entryId) {
        stopPlayback();
        playback.entryId = entryId;
        playback.durationSec = dur;
      }
      playback.offsetSec = Math.max(0, Math.min(dur, seekRatio * dur));
      playback.startMs = performance.now();
      updateCardPlaybackUi(entryId, playback.offsetSec);
      if (!playback.isPlaying) {
        playback.isPlaying = true;
        setPlayingVisuals(getActiveContainer(entryId), true);
        playback.rafId = requestAnimationFrame(playLoop);
      }
      return;
    }

    if (playback.entryId === entryId && playback.isPlaying) {
      playback.offsetSec += (performance.now() - playback.startMs) / 1000;
      stopPlayback();
      return;
    }

    if (playback.entryId !== entryId) {
      stopPlayback();
      playback.entryId = entryId;
      playback.offsetSec = 0;
      playback.durationSec = dur;
    } else if (playback.offsetSec >= dur - 0.1) {
      playback.offsetSec = 0;
    }

    playback.isPlaying = true;
    playback.startMs = performance.now();
    setPlayingVisuals(getActiveContainer(entryId), true);
    playback.rafId = requestAnimationFrame(playLoop);
  }

  function matchesQuery(entry, q) {
    if (!q) return true;
    var person = entry.personId ? NS.Data.PEOPLE[entry.personId] : null;
    var world = NS.Data.getWorldBundle(entry.dateAbout)
      .map(function (w) {
        return w.headline + ' ' + w.category;
      })
      .join(' ');
    var haystack = [
      entry.title,
      entry.transcript,
      entry.caption,
      entry.dateDisplay,
      entry.dateAbout,
      entry.fuzzyLabel || '',
      entry.sharedEventTitle || '',
      entry.location || '',
      person ? person.name : '',
      world
    ]
      .join(' ')
      .toLowerCase();

    var tokens = q.toLowerCase().split(/\s+/).filter(Boolean);
    return tokens.every(function (tok) {
      return haystack.indexOf(tok) !== -1;
    });
  }

  function getScopedEntries() {
    return state.entries.filter(function (entry) {
      if (state.scope === 'family' && entry.visibility !== 'Family') return false;
      return true;
    });
  }

  function getVisibleEntries() {
    var scoped = getScopedEntries().filter(function (entry) {
      if (state.year !== 'ALL' && (entry.dateAbout || '').slice(0, 4) !== state.year) return false;
      if (state.person !== 'ALL' && entry.personId !== state.person) return false;
      if (state.type !== 'ALL' && entry.type !== state.type) return false;
      if (!matchesQuery(entry, state.query.trim())) return false;
      return true;
    });

    scoped.sort(function (a, b) {
      var cmp = a.dateAbout === b.dateAbout ? (a.id < b.id ? -1 : 1) : a.dateAbout < b.dateAbout ? -1 : 1;
      return state.sortOrder === 'desc' ? -cmp : cmp;
    });

    return scoped;
  }

  function buildKaraokeHtml(text) {
    var words = String(text || '').split(/\s+/);
    return words
      .map(function (w, idx) {
        return (
          '<span class="hj-word" data-word-idx="' +
          idx +
          '" data-total="' +
          words.length +
          '">' +
          escapeHtml(w) +
          '</span> '
        );
      })
      .join('');
  }

  function buildVisibilityPill(visibility) {
    if (visibility === 'Private') {
      return '<span class="hj-pill hj-pill-private">Private · Only Me</span>';
    }
    if (visibility === 'After Death') {
      return '<span class="hj-pill hj-pill-legacy">Open After Passing</span>';
    }
    return '<span class="hj-pill hj-pill-family">Family</span>';
  }

  function buildNewspaperClippingHtml(entry, toggleAttr) {
    var worldItems = NS.Data.getWorldBundle(entry.dateAbout);
    if (worldItems.length === 0) return '';
    var showAll = state.expandedWorld.has(entry.id);
    var shownItems = showAll ? worldItems : worldItems.slice(0, 2);
    var itemsHtml = shownItems
      .map(function (w) {
        return (
          '<div class="hj-clipping-item">' +
          '<strong>' +
          escapeHtml(w.category) +
          '</strong>' +
          escapeHtml(w.headline) +
          '</div>'
        );
      })
      .join('');
    var moreBtn =
      worldItems.length > 2
        ? '<button type="button" class="hj-world-toggle" ' +
          toggleAttr +
          '="' +
          escapeHtml(entry.id) +
          '">' +
          (showAll ? 'Fold clipping ▴' : 'Read all ' + worldItems.length + ' clippings ▾') +
          '</button>'
        : '';

    return (
      '<div class="hj-news-clipping">' +
      '<div class="hj-clipping-masthead">' +
      '<span class="hj-clipping-paper">Press Archive</span>' +
      '<span class="hj-clipping-date">' +
      escapeHtml(entry.dateDisplay) +
      '</span>' +
      '</div>' +
      '<div class="hj-clipping-list">' +
      itemsHtml +
      '</div>' +
      moreBtn +
      '</div>'
    );
  }

  function buildEntryMetaHeader(entry) {
    var person = entry.personId ? NS.Data.PEOPLE[entry.personId] : null;
    var authorName = person ? person.name : 'Family Archive';
    var initials = person ? person.monogram : 'FA';
    var color = person ? person.color : '#6a6156';
    var humanDate = entry.fuzzyLabel || formatHumanDate(entry.dateAbout);
    return (
      '<div class="hj-card-meta">' +
      '<div class="hj-author-row">' +
      '<span class="hj-avatar" style="background:' +
      color +
      '">' +
      initials +
      '</span>' +
      '<div>' +
      '<div class="hj-author-name">' +
      escapeHtml(authorName) +
      '</div>' +
      '<div class="hj-date-line">' +
      escapeHtml(humanDate) +
      '</div>' +
      '</div>' +
      '</div>' +
      buildVisibilityPill(entry.visibility) +
      '</div>'
    );
  }

  function drawBookVideoPosters(rootEl) {
    if (!rootEl) return;
    var canvases = rootEl.querySelectorAll('.hj-video-canvas');
    for (var i = 0; i < canvases.length; i++) {
      var vidId = canvases[i].getAttribute('data-video-id');
      var entry = state.entries.find(function (e) {
        return e.id === vidId;
      });
      if (entry) {
        drawVideoFrame(canvases[i], entry, 0, Math.max(8, entry.durationSec || 26));
      }
    }
  }

  function renderBookFilters(visible) {
    if (els.bookPeople) {
      var pBtns = [
        '<button type="button" class="hj-bar-chip' +
          (state.person === 'ALL' ? ' is-active' : '') +
          '" data-person="ALL">Everyone</button>'
      ];
      NS.Data.PEOPLE_LIST.forEach(function (person) {
        pBtns.push(
          '<button type="button" class="hj-bar-chip' +
            (state.person === person.id ? ' is-active' : '') +
            '" data-person="' +
            escapeHtml(person.id) +
            '"><i class="hj-person-dot" style="background:' +
            person.color +
            '"></i>' +
            escapeHtml(person.name) +
            '</button>'
        );
      });
      els.bookPeople.innerHTML = pBtns.join('');
    }

    if (els.bookTypes) {
      var types = [
        { id: 'ALL', label: 'All (Book)' },
        { id: 'photo', label: 'Photos (Slides)' },
        { id: 'voice', label: 'Voice (Radio)' },
        { id: 'video', label: 'Videos (TV)' },
        { id: 'letter', label: 'Letters (Pages)' }
      ];
      els.bookTypes.innerHTML = types
        .map(function (t) {
          return (
            '<button type="button" class="hj-bar-chip' +
            (state.type === t.id ? ' is-active' : '') +
            '" data-type="' +
            t.id +
            '">' +
            t.label +
            '</button>'
          );
        })
        .join('');
    }

    if (els.bookTabs) {
      var yearsSeen = [];
      var yearToFirstIdx = {};
      visible.forEach(function (entry, idx) {
        var y = (entry.dateAbout || '').slice(0, 4);
        if (y && yearToFirstIdx[y] === undefined) {
          yearsSeen.push(y);
          yearToFirstIdx[y] = idx;
        }
      });
      var currentEntry = visible[state.pageIndex];
      var activeYear = currentEntry ? (currentEntry.dateAbout || '').slice(0, 4) : '';

      els.bookTabs.innerHTML = yearsSeen
        .map(function (y) {
          return (
            '<button type="button" class="hj-book-tab' +
            (y === activeYear ? ' is-active' : '') +
            '" data-tab-index="' +
            yearToFirstIdx[y] +
            '">' +
            escapeHtml(y) +
            '</button>'
          );
        })
        .join('');
    }
  }

  // --- Stage 1: Open 3D Hardcover Book ---
  function buildLeftPageHtml(entry, idx, total) {
    var yearStr = (entry.dateAbout || '').slice(0, 4);
    var person = entry.personId ? NS.Data.PEOPLE[entry.personId] : null;
    var authorName = person ? person.name : 'Family Archive';
    var header =
      '<div class="hj-page-header">' +
      '<span>Chapter ' +
      escapeHtml(yearStr) +
      '</span>' +
      '<span>Page ' +
      (idx * 2 + 1) +
      '</span>' +
      '</div>';

    var body = '';
    if (entry.type === 'photo') {
      var art = entry.photoDataUrl
        ? '<img src="' + escapeHtml(entry.photoDataUrl) + '" alt="' + escapeHtml(entry.title) + '" />'
        : NS.Data.renderPhotoArt(entry.photoArtId, entry.title, entry.dateDisplay);
      body =
        '<div class="hj-taped-photo">' +
        art +
        '<div class="hj-taped-caption">' +
        escapeHtml(entry.caption) +
        '</div>' +
        '</div>' +
        '<div class="hj-place-note">' +
        escapeHtml((entry.location || '') + (entry.cameraMeta ? ' · ' + entry.cameraMeta : '')) +
        '</div>';
    } else if (entry.type === 'voice') {
      var dur = formatSec(entry.durationSec || 28);
      var nativeAudio = entry.audioDataUrl
        ? '<audio controls src="' + escapeHtml(entry.audioDataUrl) + '" style="width:100%"></audio>'
        : '';
      body =
        '<div class="hj-mini-radio">' +
        '<div class="hj-mini-radio-grille">' +
        '<span class="hj-radio-badge">TIMESTAMP · TUNER</span>' +
        '<span class="hj-tube-jewel"><i class="hj-tube-lamp"></i>ON AIR</span>' +
        '</div>' +
        '<div class="hj-mini-radio-dial">' +
        '<span>' +
        escapeHtml(authorName) +
        '</span>' +
        '<span>' +
        escapeHtml(entry.dateDisplay) +
        '</span>' +
        '</div>' +
        '</div>' +
        '<div class="hj-audio-bar">' +
        '<button type="button" class="hj-play-btn" data-play-id="' +
        escapeHtml(entry.id) +
        '">▶ Listen</button>' +
        '<div class="hj-progress-track" data-seek-id="' +
        escapeHtml(entry.id) +
        '" title="Click to jump in story">' +
        '<div class="hj-progress-fill"></div>' +
        '</div>' +
        '<span class="hj-timecode">0:00 / ' +
        dur +
        '</span>' +
        '</div>' +
        nativeAudio +
        '<div class="hj-place-note">' +
        escapeHtml(entry.caption) +
        '</div>';
    } else if (entry.type === 'video') {
      var vDur = formatSec(entry.durationSec || 26);
      body =
        '<div class="hj-vintage-tv">' +
        '<div class="hj-tv-screen-row">' +
        '<div class="hj-tv-bezel">' +
        '<canvas class="hj-video-canvas" width="440" height="240" data-video-id="' +
        escapeHtml(entry.id) +
        '"></canvas>' +
        '</div>' +
        '<div class="hj-tv-dials" aria-hidden="true">' +
        '<span class="hj-tv-knob"></span>' +
        '<span class="hj-tv-knob"></span>' +
        '<span class="hj-tv-speaker"></span>' +
        '</div>' +
        '</div>' +
        '</div>' +
        '<div class="hj-video-controls" style="border-radius:10px;border:1px solid var(--border)">' +
        '<button type="button" class="hj-play-btn" data-play-id="' +
        escapeHtml(entry.id) +
        '">▶ Play</button>' +
        '<input type="range" class="hj-video-scrub" min="0" max="1000" value="0" data-scrub-id="' +
        escapeHtml(entry.id) +
        '" aria-label="Video timeline" />' +
        '<span class="hj-timecode">0:00 / ' +
        vDur +
        '</span>' +
        '</div>' +
        '<div class="hj-place-note">' +
        escapeHtml((entry.location || '') + (entry.cameraMeta ? ' · ' + entry.cameraMeta : '')) +
        '</div>';
    } else {
      body =
        '<div class="hj-envelope-card">' +
        '<div class="hj-envelope-top">' +
        '<div class="hj-postmark">POSTMARK · ' +
        escapeHtml(entry.dateDisplay) +
        '<br/>' +
        escapeHtml(entry.location || 'Family Post') +
        '</div>' +
        '<div class="hj-stamp-box">' +
        escapeHtml(yearStr) +
        '<br/>LETTER</div>' +
        '</div>' +
        '<div class="hj-envelope-lines">' +
        '<strong>From: ' +
        escapeHtml(authorName) +
        '</strong>' +
        '<span>' +
        escapeHtml(entry.caption) +
        '</span>' +
        '</div>' +
        '</div>';
    }

    var footer =
      '<div class="hj-page-stamp">' +
      '<span>OpenTimestamps · Verified</span>' +
      '<span>Memory ' +
      (idx + 1) +
      ' of ' +
      total +
      '</span>' +
      '</div>';

    return header + body + footer;
  }

  function buildRightPageHtml(entry, idx, visibleList) {
    var humanDate = entry.fuzzyLabel || formatHumanDate(entry.dateAbout);
    var header =
      '<div class="hj-page-header">' +
      '<span>' +
      escapeHtml(humanDate) +
      '</span>' +
      '<span>Page ' +
      (idx * 2 + 2) +
      '</span>' +
      '</div>';

    var storyHtml = '';
    if (entry.type === 'voice' || entry.type === 'video') {
      storyHtml = '<p class="hj-karaoke-prose">' + buildKaraokeHtml(entry.transcript) + '</p>';
    } else if (entry.type === 'letter') {
      storyHtml = '<blockquote class="hj-letter-sheet">' + escapeHtml(entry.transcript) + '</blockquote>';
    } else {
      storyHtml = '<p class="hj-prose">' + escapeHtml(entry.transcript) + '</p>';
    }

    var sharedJumpHtml = '';
    if (entry.sharedEventId) {
      var other = visibleList.find(function (e) {
        return e.sharedEventId === entry.sharedEventId && e.id !== entry.id;
      });
      if (other) {
        var op = other.personId ? NS.Data.PEOPLE[other.personId] : null;
        sharedJumpHtml =
          '<button type="button" class="hj-shared-jump" data-jump-entry="' +
          escapeHtml(other.id) +
          '">Also on this day: ' +
          escapeHtml((op ? op.name : 'Family') + ' — ' + other.title) +
          ' →</button>';
      }
    }

    return (
      header +
      buildEntryMetaHeader(entry) +
      '<h3 class="hj-card-title">' +
      escapeHtml(entry.title) +
      '</h3>' +
      storyHtml +
      sharedJumpHtml +
      buildNewspaperClippingHtml(entry, 'data-book-world')
    );
  }

  function renderBookSpread(visible) {
    if (!els.pageLeft || !els.pageRight || !els.spread) return;

    if (visible.length === 0) {
      els.spread.removeAttribute('data-entry-id');
      els.spread.removeAttribute('data-entry-type');
      els.pageLeft.innerHTML =
        '<div class="hj-page-header"><span>Family Book</span><span>Blank Page</span></div>' +
        '<div class="hj-empty" style="margin:auto 0;border:none;background:transparent">' +
        '<h3>No pages match these filters</h3>' +
        '<p>Try clearing your search or choosing Everyone.</p>' +
        '<button type="button" id="hj-book-empty-reset" class="hj-primary-btn">Show all memories</button>' +
        '</div>';
      els.pageRight.innerHTML = '<div class="hj-page-header"><span>Heirloom Journal</span><span>—</span></div>';
      if (els.bookCounter) els.bookCounter.textContent = '0 memories match';
      if (els.ribbonYear) els.ribbonYear.textContent = '—';
      if (els.bookPrev) els.bookPrev.disabled = true;
      if (els.bookNext) els.bookNext.disabled = true;
      if (els.cornerPrev) els.cornerPrev.disabled = true;
      if (els.cornerNext) els.cornerNext.disabled = true;
      var emptyBtn = document.getElementById('hj-book-empty-reset');
      if (emptyBtn) emptyBtn.addEventListener('click', resetFilters);
      return;
    }

    if (state.pageIndex >= visible.length) state.pageIndex = visible.length - 1;
    if (state.pageIndex < 0) state.pageIndex = 0;

    var entry = visible[state.pageIndex];
    els.spread.setAttribute('data-entry-id', entry.id);
    els.spread.setAttribute('data-entry-type', entry.type);

    els.pageLeft.innerHTML = buildLeftPageHtml(entry, state.pageIndex, visible.length);
    els.pageRight.innerHTML = buildRightPageHtml(entry, state.pageIndex, visible);
    drawBookVideoPosters(els.pageLeft);

    var yearStr = (entry.dateAbout || '').slice(0, 4);
    if (els.ribbonYear) els.ribbonYear.textContent = yearStr;
    if (els.bookCounter) {
      els.bookCounter.textContent = 'Page ' + (state.pageIndex + 1) + ' of ' + visible.length + ' · ' + yearStr;
    }

    var atStart = state.pageIndex <= 0;
    var atEnd = state.pageIndex >= visible.length - 1;
    if (els.bookPrev) els.bookPrev.disabled = atStart;
    if (els.bookNext) els.bookNext.disabled = atEnd;
    if (els.cornerPrev) els.cornerPrev.disabled = atStart;
    if (els.cornerNext) els.cornerNext.disabled = atEnd;
  }

  function finishActiveFlip() {
    if (!flipState.isFlipping) return;
    clearTimeout(flipState.timer);
    flipState.isFlipping = false;
    if (els.flipLayer) els.flipLayer.innerHTML = '';
    state.pageIndex = flipState.targetIndex;
    var visible = getVisibleEntries();
    renderBookFilters(visible);
    renderBookSpread(visible);
  }

  function flipToIndex(targetIdx, directionHint) {
    var visible = getVisibleEntries();
    if (visible.length === 0) return;
    var clamped = Math.max(0, Math.min(visible.length - 1, targetIdx));
    if (clamped === state.pageIndex && !flipState.isFlipping) return;

    stopPlayback();

    if (flipState.isFlipping) {
      finishActiveFlip();
      visible = getVisibleEntries();
    }

    if (window.innerWidth <= 860) {
      state.pageIndex = clamped;
      renderBookFilters(visible);
      renderBookSpread(visible);
      return;
    }

    var dir = directionHint || (clamped >= state.pageIndex ? 'next' : 'prev');
    var outEntry = visible[state.pageIndex];
    var inEntry = visible[clamped];
    if (!outEntry || !inEntry || !els.flipLayer) {
      state.pageIndex = clamped;
      renderBookFilters(visible);
      renderBookSpread(visible);
      return;
    }

    playFoley('page');
    flipState.isFlipping = true;
    flipState.targetIndex = clamped;

    var outLeftHtml = buildLeftPageHtml(outEntry, state.pageIndex, visible.length);
    var outRightHtml = buildRightPageHtml(outEntry, state.pageIndex, visible);
    var inLeftHtml = buildLeftPageHtml(inEntry, clamped, visible.length);
    var inRightHtml = buildRightPageHtml(inEntry, clamped, visible);

    if (dir === 'next') {
      els.pageLeft.innerHTML = outLeftHtml;
      els.pageRight.innerHTML = inRightHtml;
      drawBookVideoPosters(els.pageLeft);

      els.flipLayer.innerHTML =
        '<div class="hj-flip-leaf flip-next">' +
        '<div class="hj-leaf-face hj-page hj-page-right hj-leaf-front">' +
        outRightHtml +
        '</div>' +
        '<div class="hj-leaf-face hj-page hj-page-left hj-leaf-back">' +
        inLeftHtml +
        '</div>' +
        '</div>';
    } else {
      els.pageLeft.innerHTML = inLeftHtml;
      els.pageRight.innerHTML = outRightHtml;
      drawBookVideoPosters(els.pageLeft);

      els.flipLayer.innerHTML =
        '<div class="hj-flip-leaf flip-prev">' +
        '<div class="hj-leaf-face hj-page hj-page-left hj-leaf-front">' +
        outLeftHtml +
        '</div>' +
        '<div class="hj-leaf-face hj-page hj-page-right hj-leaf-back">' +
        inRightHtml +
        '</div>' +
        '</div>';
    }

    drawBookVideoPosters(els.flipLayer);
    flipState.timer = setTimeout(finishActiveFlip, 640);
  }

  // --- Stage 2: Vintage Wood-Cabinet CRT Television (Videos) ---
  function renderTvStage(visible, showStaticFlash) {
    if (!els.tvStage) return;
    if (visible.length === 0) {
      els.tvStage.removeAttribute('data-entry-id');
      els.tvStage.innerHTML =
        '<div class="hj-empty"><h3>No home videos match these filters</h3><p>Try choosing Everyone or clearing your search.</p><button type="button" class="hj-primary-btn" id="hj-tv-empty-reset">Show all memories</button></div>';
      var r = document.getElementById('hj-tv-empty-reset');
      if (r) r.addEventListener('click', resetFilters);
      return;
    }

    if (state.pageIndex >= visible.length) state.pageIndex = visible.length - 1;
    if (state.pageIndex < 0) state.pageIndex = 0;

    var entry = visible[state.pageIndex];
    var vDur = formatSec(entry.durationSec || 26);
    var chNum = String(state.pageIndex + 1).padStart(2, '0');
    var dialDeg = state.pageIndex * 42 - 35;

    els.tvStage.setAttribute('data-entry-id', entry.id);
    els.tvStage.setAttribute('data-entry-type', 'video');

    var guideHtml = visible
      .map(function (v, idx) {
        var y = (v.dateAbout || '').slice(0, 4);
        return (
          '<button type="button" class="hj-tv-ch-pill' +
          (idx === state.pageIndex ? ' is-active' : '') +
          '" data-tv-ch="' +
          idx +
          '">CH ' +
          String(idx + 1).padStart(2, '0') +
          ' · ' +
          escapeHtml(y) +
          '</button>'
        );
      })
      .join('');

    els.tvStage.innerHTML =
      '<div class="hj-analog-grid">' +
      '<div>' +
      '<div class="hj-tv-cabinet">' +
      '<div class="hj-tv-crt-shell">' +
      '<div class="hj-tv-crt-screen">' +
      '<canvas class="hj-video-canvas" width="540" height="310" data-video-id="' +
      escapeHtml(entry.id) +
      '"></canvas>' +
      '<div class="hj-tv-glass-glare" aria-hidden="true"></div>' +
      '<div class="hj-tv-osd">CH ' +
      chNum +
      ' · ' +
      escapeHtml((entry.dateAbout || '').slice(0, 4)) +
      '</div>' +
      '<div class="hj-tv-static' +
      (showStaticFlash ? ' is-on' : '') +
      '" id="hj-tv-static"></div>' +
      '</div>' +
      '</div>' +
      '<div class="hj-tv-panel">' +
      '<span class="hj-tv-ch-label">CHANNEL</span>' +
      '<button type="button" class="hj-rotary-dial" id="hj-tv-dial" title="Click to turn channel knob" style="transform:rotate(' +
      dialDeg +
      'deg)" aria-label="Next TV channel"></button>' +
      '<div class="hj-tv-ch-btns">' +
      '<button type="button" class="hj-tv-btn" id="hj-tv-prev">CH −</button>' +
      '<button type="button" class="hj-tv-btn" id="hj-tv-next">CH +</button>' +
      '</div>' +
      '<div class="hj-tv-guide">' +
      guideHtml +
      '</div>' +
      '<div class="hj-tv-grille" aria-hidden="true"></div>' +
      '</div>' +
      '</div>' +
      '<div class="hj-tv-footer-bar">' +
      '<button type="button" class="hj-play-btn" data-play-id="' +
      escapeHtml(entry.id) +
      '">▶ Play</button>' +
      '<input type="range" class="hj-video-scrub" min="0" max="1000" value="0" data-scrub-id="' +
      escapeHtml(entry.id) +
      '" aria-label="Video timeline" />' +
      '<span class="hj-timecode">0:00 / ' +
      vDur +
      '</span>' +
      '</div>' +
      '</div>' +
      '<aside class="hj-analog-notes">' +
      buildEntryMetaHeader(entry) +
      '<h3 class="hj-card-title">' +
      escapeHtml(entry.title) +
      '</h3>' +
      '<p class="hj-karaoke-prose">' +
      buildKaraokeHtml(entry.transcript) +
      '</p>' +
      '<div class="hj-place-note">' +
      escapeHtml((entry.location || '') + (entry.cameraMeta ? ' · ' + entry.cameraMeta : '')) +
      '</div>' +
      buildNewspaperClippingHtml(entry, 'data-analog-world') +
      '</aside>' +
      '</div>';

    drawBookVideoPosters(els.tvStage);
    if (showStaticFlash) {
      setTimeout(function () {
        var st = document.getElementById('hj-tv-static');
        if (st) st.classList.remove('is-on');
      }, 170);
    }
  }

  function selectTvChannel(nextIdx) {
    var visible = getVisibleEntries();
    if (visible.length === 0) return;
    stopPlayback();
    state.pageIndex = (nextIdx + visible.length) % visible.length;
    playFoley('tv');
    renderTvStage(visible, true);
  }

  // --- Stage 3: Kodak Slide Carousel & Projection Screen (Photos) ---
  function renderCarouselStage(visible, animateDrop) {
    if (!els.carouselStage) return;
    if (visible.length === 0) {
      els.carouselStage.removeAttribute('data-entry-id');
      els.carouselStage.innerHTML =
        '<div class="hj-empty"><h3>No slides match these filters</h3><p>Try choosing Everyone or clearing your search.</p><button type="button" class="hj-primary-btn" id="hj-car-empty-reset">Show all memories</button></div>';
      var r = document.getElementById('hj-car-empty-reset');
      if (r) r.addEventListener('click', resetFilters);
      return;
    }

    if (state.pageIndex >= visible.length) state.pageIndex = visible.length - 1;
    if (state.pageIndex < 0) state.pageIndex = 0;

    var entry = visible[state.pageIndex];
    els.carouselStage.setAttribute('data-entry-id', entry.id);
    els.carouselStage.setAttribute('data-entry-type', 'photo');

    var art = entry.photoDataUrl
      ? '<img src="' + escapeHtml(entry.photoDataUrl) + '" alt="' + escapeHtml(entry.title) + '" />'
      : NS.Data.renderPhotoArt(entry.photoArtId, entry.title, entry.dateDisplay);

    var slotsHtml = visible
      .map(function (slide, idx) {
        return (
          '<button type="button" class="hj-tray-slot' +
          (idx === state.pageIndex ? ' is-active' : '') +
          '" data-slide-idx="' +
          idx +
          '">' +
          '<span>' +
          String(idx + 1).padStart(2, '0') +
          '</span>' +
          '<span class="hj-tray-year">' +
          escapeHtml((slide.dateAbout || '').slice(0, 4)) +
          '</span>' +
          '</button>'
        );
      })
      .join('');

    els.carouselStage.innerHTML =
      '<div class="hj-analog-grid">' +
      '<div>' +
      '<div class="hj-screen-roller" aria-hidden="true"></div>' +
      '<div class="hj-projection-screen">' +
      '<div class="hj-slide-mount' +
      (animateDrop ? ' is-dropping' : '') +
      '">' +
      '<div class="hj-slide-stamp">' +
      '<span>35MM ARCHIVE</span>' +
      '<span>SLIDE ' +
      String(state.pageIndex + 1).padStart(2, '0') +
      ' / ' +
      String(visible.length).padStart(2, '0') +
      '</span>' +
      '</div>' +
      '<div class="hj-slide-aperture">' +
      art +
      '</div>' +
      '<div class="hj-taped-caption">' +
      escapeHtml(entry.caption) +
      '</div>' +
      '</div>' +
      '</div>' +
      '<div class="hj-carousel-tray">' +
      '<button type="button" class="hj-tv-btn" style="flex:none;padding:8px 12px" id="hj-slide-prev">◀ Prev</button>' +
      '<div class="hj-tray-slots">' +
      slotsHtml +
      '</div>' +
      '<button type="button" class="hj-primary-btn" id="hj-slide-next">Next ▶</button>' +
      '</div>' +
      '</div>' +
      '<aside class="hj-analog-notes">' +
      buildEntryMetaHeader(entry) +
      '<h3 class="hj-card-title">' +
      escapeHtml(entry.title) +
      '</h3>' +
      '<p class="hj-prose">' +
      escapeHtml(entry.transcript) +
      '</p>' +
      '<div class="hj-place-note">' +
      escapeHtml((entry.location || '') + (entry.cameraMeta ? ' · ' + entry.cameraMeta : '')) +
      '</div>' +
      buildNewspaperClippingHtml(entry, 'data-analog-world') +
      '</aside>' +
      '</div>';
  }

  function selectCarouselSlide(nextIdx) {
    var visible = getVisibleEntries();
    if (visible.length === 0) return;
    state.pageIndex = (nextIdx + visible.length) % visible.length;
    playFoley('slide');
    renderCarouselStage(visible, true);
  }

  // --- Stage 4: 1950s Walnut Tabletop Tube Radio (Voice Stories) ---
  function getStationPct(idx, total) {
    if (total <= 1) return 50;
    return 10 + (idx / (total - 1)) * 80;
  }

  function renderRadioStage(visible, animateNeedle) {
    if (!els.radioStage) return;
    if (visible.length === 0) {
      els.radioStage.removeAttribute('data-entry-id');
      els.radioStage.innerHTML =
        '<div class="hj-empty"><h3>No voice broadcasts match these filters</h3><p>Try choosing Everyone or clearing your search.</p><button type="button" class="hj-primary-btn" id="hj-rad-empty-reset">Show all memories</button></div>';
      var r = document.getElementById('hj-rad-empty-reset');
      if (r) r.addEventListener('click', resetFilters);
      return;
    }

    if (state.pageIndex >= visible.length) state.pageIndex = visible.length - 1;
    if (state.pageIndex < 0) state.pageIndex = 0;

    var entry = visible[state.pageIndex];
    var dur = formatSec(entry.durationSec || 28);
    var targetPct = getStationPct(state.pageIndex, visible.length);
    var initialLeft = animateNeedle && prevRadioPct !== null ? prevRadioPct : targetPct;

    els.radioStage.setAttribute('data-entry-id', entry.id);
    els.radioStage.setAttribute('data-entry-type', 'voice');

    var stationsHtml = visible
      .map(function (st, idx) {
        var pct = getStationPct(idx, visible.length);
        var p = st.personId ? NS.Data.PEOPLE[st.personId] : null;
        return (
          '<button type="button" class="hj-station-pin' +
          (idx === state.pageIndex ? ' is-active' : '') +
          '" style="left:' +
          pct.toFixed(1) +
          '%" data-station-idx="' +
          idx +
          '">' +
          escapeHtml((st.dateAbout || '').slice(0, 4) + ' · ' + (p ? p.shortName : 'Memo')) +
          '</button>'
        );
      })
      .join('');

    var nativeAudio = entry.audioDataUrl
      ? '<audio controls src="' + escapeHtml(entry.audioDataUrl) + '" style="width:100%"></audio>'
      : '';

    els.radioStage.innerHTML =
      '<div class="hj-analog-grid">' +
      '<div>' +
      '<div class="hj-radio-cabinet">' +
      '<div class="hj-radio-grille">' +
      '<span class="hj-radio-badge">TIMESTAMP · TUNER</span>' +
      '<span class="hj-tube-jewel"><i class="hj-tube-lamp"></i>ON AIR</span>' +
      '</div>' +
      '<div class="hj-radio-dial">' +
      '<div class="hj-radio-scale"><span>88 MHz</span><span>92</span><span>96</span><span>100</span><span>104</span><span>108 MHz</span></div>' +
      '<div class="hj-radio-stations">' +
      stationsHtml +
      '<div class="hj-radio-needle" id="hj-radio-needle" style="left:' +
      initialLeft.toFixed(1) +
      '%"></div>' +
      '</div>' +
      '</div>' +
      '<div class="hj-radio-fascia">' +
      '<button type="button" class="hj-play-btn" data-play-id="' +
      escapeHtml(entry.id) +
      '">▶ Listen</button>' +
      '<div class="hj-progress-track" data-seek-id="' +
      escapeHtml(entry.id) +
      '" title="Click to jump in story">' +
      '<div class="hj-progress-fill"></div>' +
      '</div>' +
      '<span class="hj-timecode">0:00 / ' +
      dur +
      '</span>' +
      '</div>' +
      '<div class="hj-radio-knobs">' +
      '<button type="button" class="hj-bakelite-knob" id="hj-radio-prev" title="Tune previous station">‹</button>' +
      '<span class="hj-date-line">Station ' +
      (state.pageIndex + 1) +
      ' of ' +
      visible.length +
      ' · Click dial to tune</span>' +
      '<button type="button" class="hj-bakelite-knob" id="hj-radio-next" title="Tune next station">›</button>' +
      '</div>' +
      '</div>' +
      nativeAudio +
      '</div>' +
      '<aside class="hj-analog-notes">' +
      buildEntryMetaHeader(entry) +
      '<h3 class="hj-card-title">' +
      escapeHtml(entry.title) +
      '</h3>' +
      '<p class="hj-karaoke-prose">' +
      buildKaraokeHtml(entry.transcript) +
      '</p>' +
      '<div class="hj-place-note">' +
      escapeHtml(entry.caption) +
      '</div>' +
      buildNewspaperClippingHtml(entry, 'data-analog-world') +
      '</aside>' +
      '</div>';

    prevRadioPct = targetPct;
    if (animateNeedle) {
      requestAnimationFrame(function () {
        var needle = document.getElementById('hj-radio-needle');
        if (needle) needle.style.left = targetPct.toFixed(1) + '%';
      });
    }
  }

  function selectRadioStation(nextIdx) {
    var visible = getVisibleEntries();
    if (visible.length === 0) return;
    stopPlayback();
    state.pageIndex = (nextIdx + visible.length) % visible.length;
    playFoley('radio');
    renderRadioStage(visible, true);
  }

  // --- Scroll Mode Rendering ---
  function renderSidebar() {
    var scoped = getScopedEntries();

    if (els.yearList) {
      var yearCounts = {};
      scoped.forEach(function (e) {
        var y = (e.dateAbout || '').slice(0, 4);
        if (y) yearCounts[y] = (yearCounts[y] || 0) + 1;
      });
      var years = Object.keys(yearCounts).sort();
      if (state.sortOrder === 'desc') years.reverse();

      var yHtml = [
        '<button type="button" class="hj-filter-btn' +
          (state.year === 'ALL' ? ' is-active' : '') +
          '" data-year="ALL"><span class="hj-filter-left">All Years</span><span class="hj-filter-count">' +
          scoped.length +
          '</span></button>'
      ];
      years.forEach(function (y) {
        yHtml.push(
          '<button type="button" class="hj-filter-btn' +
            (state.year === y ? ' is-active' : '') +
            '" data-year="' +
            escapeHtml(y) +
            '"><span class="hj-filter-left">' +
            escapeHtml(y) +
            '</span><span class="hj-filter-count">' +
            yearCounts[y] +
            '</span></button>'
        );
      });
      els.yearList.innerHTML = yHtml.join('');
    }

    if (els.personList) {
      var pHtml = [
        '<button type="button" class="hj-filter-btn' +
          (state.person === 'ALL' ? ' is-active' : '') +
          '" data-person="ALL"><span class="hj-filter-left">Everyone</span><span class="hj-filter-count">' +
          scoped.length +
          '</span></button>'
      ];
      NS.Data.PEOPLE_LIST.forEach(function (person) {
        var count = scoped.filter(function (e) {
          return e.personId === person.id;
        }).length;
        pHtml.push(
          '<button type="button" class="hj-filter-btn' +
            (state.person === person.id ? ' is-active' : '') +
            '" data-person="' +
            escapeHtml(person.id) +
            '"><span class="hj-filter-left"><i class="hj-person-dot" style="background:' +
            person.color +
            '"></i>' +
            escapeHtml(person.name) +
            '</span><span class="hj-filter-count">' +
            count +
            '</span></button>'
        );
      });
      els.personList.innerHTML = pHtml.join('');
    }

    if (els.typeList) {
      var types = [
        { id: 'ALL', label: 'All Memories' },
        { id: 'photo', label: 'Photos' },
        { id: 'voice', label: 'Voice Stories' },
        { id: 'video', label: 'Home Videos' },
        { id: 'letter', label: 'Letters & Notes' }
      ];
      els.typeList.innerHTML = types
        .map(function (t) {
          var count =
            t.id === 'ALL'
              ? scoped.length
              : scoped.filter(function (e) {
                  return e.type === t.id;
                }).length;
          return (
            '<button type="button" class="hj-filter-btn' +
            (state.type === t.id ? ' is-active' : '') +
            '" data-type="' +
            t.id +
            '"><span class="hj-filter-left">' +
            t.label +
            '</span><span class="hj-filter-count">' +
            count +
            '</span></button>'
          );
        })
        .join('');
    }
  }

  function buildCardBody(entry) {
    if (entry.type === 'photo') {
      var art = entry.photoDataUrl
        ? '<img src="' + escapeHtml(entry.photoDataUrl) + '" alt="' + escapeHtml(entry.title) + '" />'
        : NS.Data.renderPhotoArt(entry.photoArtId, entry.title, entry.dateDisplay);
      return (
        '<figure class="hj-photo-figure">' +
        '<div class="hj-photo-mat">' +
        art +
        '</div>' +
        '<figcaption class="hj-figcaption">' +
        escapeHtml(entry.caption) +
        '</figcaption>' +
        '</figure>' +
        '<p class="hj-prose">' +
        escapeHtml(entry.transcript) +
        '</p>' +
        '<div class="hj-place-note">' +
        escapeHtml((entry.location || '') + (entry.cameraMeta ? ' · ' + entry.cameraMeta : '')) +
        '</div>'
      );
    }

    if (entry.type === 'voice') {
      var dur = formatSec(entry.durationSec || 28);
      var nativeAudio = entry.audioDataUrl
        ? '<audio controls src="' + escapeHtml(entry.audioDataUrl) + '" style="width:100%"></audio>'
        : '';
      return (
        '<div class="hj-audio-bar">' +
        '<button type="button" class="hj-play-btn" data-play-id="' +
        escapeHtml(entry.id) +
        '">▶ Listen</button>' +
        '<div class="hj-progress-track" data-seek-id="' +
        escapeHtml(entry.id) +
        '" title="Click to jump in story">' +
        '<div class="hj-progress-fill"></div>' +
        '</div>' +
        '<span class="hj-timecode">0:00 / ' +
        dur +
        '</span>' +
        '</div>' +
        nativeAudio +
        '<p class="hj-karaoke-prose">' +
        buildKaraokeHtml(entry.transcript) +
        '</p>'
      );
    }

    if (entry.type === 'video') {
      var vDur = formatSec(entry.durationSec || 26);
      return (
        '<div class="hj-video-wrap">' +
        '<canvas class="hj-video-canvas" width="660" height="310" data-video-id="' +
        escapeHtml(entry.id) +
        '"></canvas>' +
        '<div class="hj-video-controls">' +
        '<button type="button" class="hj-play-btn" data-play-id="' +
        escapeHtml(entry.id) +
        '">▶ Play</button>' +
        '<input type="range" class="hj-video-scrub" min="0" max="1000" value="0" data-scrub-id="' +
        escapeHtml(entry.id) +
        '" aria-label="Video timeline" />' +
        '<span class="hj-timecode">0:00 / ' +
        vDur +
        '</span>' +
        '</div>' +
        '</div>' +
        '<p class="hj-karaoke-prose">' +
        buildKaraokeHtml(entry.transcript) +
        '</p>' +
        '<div class="hj-place-note">' +
        escapeHtml((entry.location || '') + (entry.cameraMeta ? ' · ' + entry.cameraMeta : '')) +
        '</div>'
      );
    }

    return (
      '<blockquote class="hj-letter-sheet">' +
      escapeHtml(entry.transcript) +
      '</blockquote>' +
      '<div class="hj-place-note">' +
      escapeHtml(entry.caption) +
      '</div>'
    );
  }

  function renderFeed(visible) {
    if (!els.feed) return;

    if (els.feedSummary) {
      var scopeText = state.scope === 'family' ? 'Family Timeline' : 'All & Private Entries';
      els.feedSummary.textContent =
        'Showing ' +
        visible.length +
        (visible.length === 1 ? ' memory' : ' memories') +
        ' in ' +
        scopeText;
    }

    if (visible.length === 0) {
      els.feed.innerHTML =
        '<div class="hj-empty">' +
        '<h3>No memories match these filters</h3>' +
        '<p>Try clearing your search or choosing another chapter or person.</p>' +
        '<button type="button" id="hj-empty-reset" class="hj-primary-btn">Show all memories</button>' +
        '</div>';
      var resetBtn = document.getElementById('hj-empty-reset');
      if (resetBtn) resetBtn.addEventListener('click', resetFilters);
      return;
    }

    var chapters = [];
    var byYear = {};
    visible.forEach(function (entry) {
      var y = (entry.dateAbout || 'Undated').slice(0, 4);
      if (!byYear[y]) {
        byYear[y] = { year: y, items: [] };
        chapters.push(byYear[y]);
      }
      byYear[y].items.push(entry);
    });

    els.feed.innerHTML = chapters
      .map(function (ch) {
        var cardsHtml = ch.items
          .map(function (entry) {
            var person = entry.personId ? NS.Data.PEOPLE[entry.personId] : null;
            var authorName = person ? person.name : 'Family Archive';
            var initials = person ? person.monogram : 'FA';
            var color = person ? person.color : '#6a6156';
            var humanDate = entry.fuzzyLabel || formatHumanDate(entry.dateAbout);

            var sharedBadge = entry.sharedEventTitle
              ? '<span class="hj-pill hj-pill-shared">Shared moment · ' +
                escapeHtml(entry.sharedEventTitle) +
                '</span>'
              : '';

            var worldItems = NS.Data.getWorldBundle(entry.dateAbout);
            var worldDrawerHtml = '';
            if (worldItems.length > 0) {
              var isExpanded = state.expandedWorld.has(entry.id);
              worldDrawerHtml =
                '<div class="hj-world-section">' +
                '<button type="button" class="hj-world-toggle" data-world-id="' +
                escapeHtml(entry.id) +
                '">' +
                'Press Archive · ' +
                escapeHtml(entry.dateDisplay) +
                ' · ' +
                worldItems.length +
                ' notes ' +
                (isExpanded ? '▴' : '▾') +
                '</button>' +
                '<div class="hj-world-drawer-body"' +
                (isExpanded ? '' : ' hidden') +
                '>' +
                buildNewspaperClippingHtml(entry, 'data-scroll-clip') +
                '</div>' +
                '</div>';
            }

            return (
              '<article class="hj-card" data-entry-id="' +
              escapeHtml(entry.id) +
              '" data-entry-type="' +
              escapeHtml(entry.type) +
              '">' +
              '<div class="hj-card-meta">' +
              '<div class="hj-author-row">' +
              '<span class="hj-avatar" style="background:' +
              color +
              '">' +
              initials +
              '</span>' +
              '<div>' +
              '<div class="hj-author-name">' +
              escapeHtml(authorName) +
              '</div>' +
              '<div class="hj-date-line">' +
              escapeHtml(humanDate) +
              '</div>' +
              '</div>' +
              '</div>' +
              '<div class="hj-badges">' +
              sharedBadge +
              buildVisibilityPill(entry.visibility) +
              '</div>' +
              '</div>' +
              '<h3 class="hj-card-title">' +
              escapeHtml(entry.title) +
              '</h3>' +
              buildCardBody(entry) +
              worldDrawerHtml +
              '</article>'
            );
          })
          .join('');

        return (
          '<section class="hj-chapter">' +
          '<div class="hj-chapter-header">' +
          '<h2 class="hj-year-heading">' +
          escapeHtml(ch.year) +
          '</h2>' +
          '<span class="hj-year-count">' +
          ch.items.length +
          (ch.items.length === 1 ? ' memory' : ' memories') +
          '</span>' +
          '</div>' +
          cardsHtml +
          '</section>'
        );
      })
      .join('');

    drawBookVideoPosters(els.feed);
  }

  function renderAll() {
    stopPlayback();
    if (flipState.isFlipping) {
      clearTimeout(flipState.timer);
      flipState.isFlipping = false;
      if (els.flipLayer) els.flipLayer.innerHTML = '';
    }

    var visible = getVisibleEntries();
    if (state.viewMode === 'book') {
      if (els.bookWorkspace) els.bookWorkspace.hidden = false;
      if (els.scrollWorkspace) els.scrollWorkspace.hidden = true;
      renderBookFilters(visible);

      var showTv = state.type === 'video';
      var showSlides = state.type === 'photo';
      var showRadio = state.type === 'voice';
      var showBook = !showTv && !showSlides && !showRadio;

      if (els.bookStage) els.bookStage.hidden = !showBook;
      if (els.tvStage) els.tvStage.hidden = !showTv;
      if (els.carouselStage) els.carouselStage.hidden = !showSlides;
      if (els.radioStage) els.radioStage.hidden = !showRadio;

      if (showTv) renderTvStage(visible, false);
      else if (showSlides) renderCarouselStage(visible, false);
      else if (showRadio) renderRadioStage(visible, false);
      else renderBookSpread(visible);
    } else {
      if (els.bookWorkspace) els.bookWorkspace.hidden = true;
      if (els.scrollWorkspace) els.scrollWorkspace.hidden = false;
      renderSidebar();
      renderFeed(visible);
    }
  }

  function setViewMode(mode) {
    state.viewMode = mode === 'scroll' ? 'scroll' : 'book';
    if (els.viewGroup) {
      var btns = els.viewGroup.querySelectorAll('[data-view]');
      for (var i = 0; i < btns.length; i++) {
        btns[i].classList.toggle('is-active', btns[i].getAttribute('data-view') === state.viewMode);
      }
    }
    renderAll();
  }

  function resetFilters() {
    state.year = 'ALL';
    state.person = 'ALL';
    state.type = 'ALL';
    state.query = '';
    state.pageIndex = 0;
    if (els.searchInput) els.searchInput.value = '';
    if (els.searchClear) els.searchClear.hidden = true;
    renderAll();
  }

  function openModal() {
    if (!els.modal) return;
    uploadedPhotoDataUrl = null;
    if (els.photoPreview) els.photoPreview.innerHTML = '';
    if (els.resetDemoBtn) {
      els.resetDemoBtn.hidden = !NS.Data.hasUserEntries();
    }
    els.modal.classList.add('is-open');
    els.modal.setAttribute('aria-hidden', 'false');
  }

  function closeModal() {
    if (!els.modal) return;
    els.modal.classList.remove('is-open');
    els.modal.setAttribute('aria-hidden', 'true');
  }

  function handlePlaybackClicks(ev) {
    var playBtn = ev.target.closest('[data-play-id]');
    if (playBtn) {
      startOrTogglePlay(playBtn.getAttribute('data-play-id'));
      return true;
    }

    var seekTrack = ev.target.closest('[data-seek-id]');
    if (seekTrack) {
      var rect = seekTrack.getBoundingClientRect();
      var ratio = (ev.clientX - rect.left) / Math.max(1, rect.width);
      startOrTogglePlay(seekTrack.getAttribute('data-seek-id'), ratio);
      return true;
    }

    var wordEl = ev.target.closest('.hj-word');
    if (wordEl) {
      var holder = wordEl.closest('[data-entry-id]');
      if (holder) {
        var idx = parseInt(wordEl.getAttribute('data-word-idx'), 10) || 0;
        var total = parseInt(wordEl.getAttribute('data-total'), 10) || 1;
        startOrTogglePlay(holder.getAttribute('data-entry-id'), idx / total);
      }
      return true;
    }

    return false;
  }

  function bindEvents() {
    if (els.viewGroup) {
      els.viewGroup.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-view]');
        if (!btn) return;
        setViewMode(btn.getAttribute('data-view'));
      });
    }

    if (els.searchInput) {
      els.searchInput.addEventListener('input', function () {
        state.query = els.searchInput.value;
        state.pageIndex = 0;
        if (els.searchClear) els.searchClear.hidden = state.query.trim().length === 0;
        renderAll();
      });
    }

    if (els.searchClear) {
      els.searchClear.addEventListener('click', function () {
        state.query = '';
        state.pageIndex = 0;
        els.searchInput.value = '';
        els.searchClear.hidden = true;
        renderAll();
      });
    }

    if (els.scopeGroup) {
      els.scopeGroup.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-scope]');
        if (!btn) return;
        state.scope = btn.getAttribute('data-scope');
        var btns = els.scopeGroup.querySelectorAll('[data-scope]');
        for (var i = 0; i < btns.length; i++) {
          btns[i].classList.toggle('is-active', btns[i] === btn);
        }
        state.year = 'ALL';
        state.pageIndex = 0;
        renderAll();
      });
    }

    if (els.sortBtn) {
      els.sortBtn.addEventListener('click', function () {
        state.sortOrder = state.sortOrder === 'asc' ? 'desc' : 'asc';
        els.sortBtn.textContent = state.sortOrder === 'asc' ? 'Oldest first ↕' : 'Newest first ↕';
        renderAll();
      });
    }

    // Book & Analog Stage Filter Bar
    if (els.bookPeople) {
      els.bookPeople.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-person]');
        if (!btn) return;
        state.person = btn.getAttribute('data-person');
        state.pageIndex = 0;
        renderAll();
      });
    }

    if (els.bookTypes) {
      els.bookTypes.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-type]');
        if (!btn) return;
        state.type = btn.getAttribute('data-type');
        state.pageIndex = 0;
        prevRadioPct = null;
        renderAll();
      });
    }

    if (els.bookTabs) {
      els.bookTabs.addEventListener('click', function (ev) {
        var tab = ev.target.closest('[data-tab-index]');
        if (!tab) return;
        var idx = parseInt(tab.getAttribute('data-tab-index'), 10);
        if (!isNaN(idx)) flipToIndex(idx);
      });
    }

    if (els.bookPrev) {
      els.bookPrev.addEventListener('click', function () {
        flipToIndex(state.pageIndex - 1, 'prev');
      });
    }
    if (els.bookNext) {
      els.bookNext.addEventListener('click', function () {
        flipToIndex(state.pageIndex + 1, 'next');
      });
    }
    if (els.cornerPrev) {
      els.cornerPrev.addEventListener('click', function () {
        flipToIndex(state.pageIndex - 1, 'prev');
      });
    }
    if (els.cornerNext) {
      els.cornerNext.addEventListener('click', function () {
        flipToIndex(state.pageIndex + 1, 'next');
      });
    }

    if (els.bookRandom) {
      els.bookRandom.addEventListener('click', function () {
        var visible = getVisibleEntries();
        if (visible.length <= 1) return;
        var next = state.pageIndex;
        while (next === state.pageIndex) {
          next = Math.floor(Math.random() * visible.length);
        }
        flipToIndex(next);
      });
    }

    if (els.bookSound) {
      els.bookSound.addEventListener('click', function () {
        state.soundEnabled = !state.soundEnabled;
        els.bookSound.textContent = state.soundEnabled ? 'Sound: On' : 'Sound: Off';
        els.bookSound.classList.toggle('is-active', state.soundEnabled);
        if (state.soundEnabled) playFoley('page');
      });
    }

    if (els.spread) {
      els.spread.addEventListener('click', function (ev) {
        if (handlePlaybackClicks(ev)) return;

        var jumpBtn = ev.target.closest('[data-jump-entry]');
        if (jumpBtn) {
          var targetId = jumpBtn.getAttribute('data-jump-entry');
          var visible = getVisibleEntries();
          var targetIdx = visible.findIndex(function (e) {
            return e.id === targetId;
          });
          if (targetIdx >= 0) flipToIndex(targetIdx);
          return;
        }

        var worldToggle = ev.target.closest('[data-book-world]');
        if (worldToggle) {
          var eid = worldToggle.getAttribute('data-book-world');
          if (state.expandedWorld.has(eid)) state.expandedWorld.delete(eid);
          else state.expandedWorld.add(eid);
          renderBookSpread(getVisibleEntries());
        }
      });

      els.spread.addEventListener('input', function (ev) {
        var scrub = ev.target.closest('[data-scrub-id]');
        if (!scrub) return;
        startOrTogglePlay(scrub.getAttribute('data-scrub-id'), parseInt(scrub.value, 10) / 1000);
      });
    }

    // TV Stage Events
    if (els.tvStage) {
      els.tvStage.addEventListener('click', function (ev) {
        if (handlePlaybackClicks(ev)) return;
        if (ev.target.closest('#hj-tv-prev')) {
          selectTvChannel(state.pageIndex - 1);
          return;
        }
        if (ev.target.closest('#hj-tv-next') || ev.target.closest('#hj-tv-dial')) {
          selectTvChannel(state.pageIndex + 1);
          return;
        }
        var chBtn = ev.target.closest('[data-tv-ch]');
        if (chBtn) {
          selectTvChannel(parseInt(chBtn.getAttribute('data-tv-ch'), 10) || 0);
          return;
        }
        var worldBtn = ev.target.closest('[data-analog-world]');
        if (worldBtn) {
          var eid = worldBtn.getAttribute('data-analog-world');
          if (state.expandedWorld.has(eid)) state.expandedWorld.delete(eid);
          else state.expandedWorld.add(eid);
          renderTvStage(getVisibleEntries(), false);
        }
      });

      els.tvStage.addEventListener('input', function (ev) {
        var scrub = ev.target.closest('[data-scrub-id]');
        if (!scrub) return;
        startOrTogglePlay(scrub.getAttribute('data-scrub-id'), parseInt(scrub.value, 10) / 1000);
      });
    }

    // Slide Carousel Stage Events
    if (els.carouselStage) {
      els.carouselStage.addEventListener('click', function (ev) {
        if (ev.target.closest('#hj-slide-prev')) {
          selectCarouselSlide(state.pageIndex - 1);
          return;
        }
        if (ev.target.closest('#hj-slide-next')) {
          selectCarouselSlide(state.pageIndex + 1);
          return;
        }
        var slotBtn = ev.target.closest('[data-slide-idx]');
        if (slotBtn) {
          selectCarouselSlide(parseInt(slotBtn.getAttribute('data-slide-idx'), 10) || 0);
          return;
        }
        var worldBtn = ev.target.closest('[data-analog-world]');
        if (worldBtn) {
          var eid = worldBtn.getAttribute('data-analog-world');
          if (state.expandedWorld.has(eid)) state.expandedWorld.delete(eid);
          else state.expandedWorld.add(eid);
          renderCarouselStage(getVisibleEntries(), false);
        }
      });
    }

    // Tube Radio Stage Events
    if (els.radioStage) {
      els.radioStage.addEventListener('click', function (ev) {
        if (handlePlaybackClicks(ev)) return;
        if (ev.target.closest('#hj-radio-prev')) {
          selectRadioStation(state.pageIndex - 1);
          return;
        }
        if (ev.target.closest('#hj-radio-next')) {
          selectRadioStation(state.pageIndex + 1);
          return;
        }
        var stBtn = ev.target.closest('[data-station-idx]');
        if (stBtn) {
          selectRadioStation(parseInt(stBtn.getAttribute('data-station-idx'), 10) || 0);
          return;
        }
        var worldBtn = ev.target.closest('[data-analog-world]');
        if (worldBtn) {
          var eid = worldBtn.getAttribute('data-analog-world');
          if (state.expandedWorld.has(eid)) state.expandedWorld.delete(eid);
          else state.expandedWorld.add(eid);
          renderRadioStage(getVisibleEntries(), false);
        }
      });
    }

    // Scroll mode sidebar & feed
    if (els.yearList) {
      els.yearList.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-year]');
        if (!btn) return;
        state.year = btn.getAttribute('data-year');
        renderAll();
      });
    }
    if (els.personList) {
      els.personList.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-person]');
        if (!btn) return;
        state.person = btn.getAttribute('data-person');
        renderAll();
      });
    }
    if (els.typeList) {
      els.typeList.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-type]');
        if (!btn) return;
        state.type = btn.getAttribute('data-type');
        renderAll();
      });
    }

    if (els.feed) {
      els.feed.addEventListener('click', function (ev) {
        if (handlePlaybackClicks(ev)) return;

        var worldBtn = ev.target.closest('[data-world-id]');
        if (worldBtn) {
          var id = worldBtn.getAttribute('data-world-id');
          var body = worldBtn.parentElement ? worldBtn.parentElement.querySelector('.hj-world-drawer-body') : null;
          if (state.expandedWorld.has(id)) {
            state.expandedWorld.delete(id);
            if (body) body.hidden = true;
            worldBtn.textContent = worldBtn.textContent.replace('▴', '▾');
          } else {
            state.expandedWorld.add(id);
            if (body) body.hidden = false;
            worldBtn.textContent = worldBtn.textContent.replace('▾', '▴');
          }
          return;
        }

        var clipBtn = ev.target.closest('[data-scroll-clip]');
        if (clipBtn) {
          var cid = clipBtn.getAttribute('data-scroll-clip');
          if (state.expandedWorld.has(cid)) state.expandedWorld.delete(cid);
          else state.expandedWorld.add(cid);
          renderFeed(getVisibleEntries());
        }
      });

      els.feed.addEventListener('input', function (ev) {
        var scrub = ev.target.closest('[data-scrub-id]');
        if (!scrub) return;
        startOrTogglePlay(scrub.getAttribute('data-scrub-id'), parseInt(scrub.value, 10) / 1000);
      });
    }

    if (els.addBtn) els.addBtn.addEventListener('click', openModal);
    if (els.modalClose) els.modalClose.addEventListener('click', closeModal);
    if (els.modalCancel) els.modalCancel.addEventListener('click', closeModal);
    if (els.modal) {
      els.modal.addEventListener('click', function (ev) {
        if (ev.target === els.modal) closeModal();
      });
    }

    if (els.formType) {
      els.formType.addEventListener('change', function () {
        if (els.photoUploadRow) {
          els.photoUploadRow.hidden = els.formType.value !== 'photo';
        }
      });
    }

    if (els.photoFile) {
      els.photoFile.addEventListener('change', function () {
        var file = els.photoFile.files && els.photoFile.files[0];
        if (!file) return;
        var reader = new FileReader();
        reader.onload = function () {
          uploadedPhotoDataUrl = String(reader.result || '');
          if (els.photoPreview) {
            els.photoPreview.innerHTML = '<img src="' + escapeHtml(uploadedPhotoDataUrl) + '" alt="Selected photo preview" />';
          }
        };
        reader.readAsDataURL(file);
      });
    }

    if (els.resetDemoBtn) {
      els.resetDemoBtn.addEventListener('click', function () {
        state.entries = NS.Data.resetDemoEntries();
        closeModal();
        resetFilters();
        showToast('Restored original sample memories');
      });
    }

    if (els.form) {
      els.form.addEventListener('submit', function (ev) {
        ev.preventDefault();
        var fd = new FormData(els.form);
        var type = String(fd.get('type') || 'voice');
        var personId = String(fd.get('personId') || 'sam');
        var title = String(fd.get('title') || '').trim() || 'Untitled memory';
        var dateAbout = String(fd.get('dateAbout') || '2026-12-13');
        var fuzzyLabel = String(fd.get('fuzzyLabel') || '').trim() || null;
        var visibility = String(fd.get('visibility') || 'Family');
        var sharedEventId = String(fd.get('sharedEventId') || '').trim() || null;
        var transcript = String(fd.get('transcript') || '').trim();

        var sharedTitles = {
          'evt-apollo11': 'Apollo 11 Moon Landing',
          'evt-coast84': 'Maine Coast Road Trip',
          'evt-berlin89': 'Fall of the Berlin Wall',
          'evt-y2k': 'Millennium Rollover (Y2K)',
          'evt-archive26': 'TimeStamp Archive Launch'
        };

        var yearStr = dateAbout.slice(0, 4);
        var slug = title
          .toLowerCase()
          .replace(/[^a-z0-9]+/g, '-')
          .replace(/^-|-$/g, '')
          .slice(0, 28);
        var randHex = Math.floor(Math.random() * 0xffff)
          .toString(16)
          .padStart(4, '0');

        var newEntry = {
          id: 'ent-user-' + Date.now(),
          code: 'USR-' + yearStr + '.' + randHex.toUpperCase(),
          type: type,
          personId: personId,
          title: title,
          dateAbout: dateAbout,
          dateDisplay: NS.Data.formatDisplayDate(dateAbout),
          fuzzyLabel: fuzzyLabel,
          recordedUtc: new Date().toISOString().replace('T', ' ').slice(0, 16) + ' UTC',
          timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'Local',
          visibility: visibility,
          sharedEventId: sharedEventId,
          sharedEventTitle: sharedEventId ? sharedTitles[sharedEventId] || sharedEventId : null,
          tags: ['journal', type, yearStr],
          durationSec: type === 'voice' || type === 'video' ? Math.max(12, Math.round(transcript.split(/\s+/).length * 0.6)) : 0,
          transcript: transcript,
          caption: 'Added in Heirloom Family Journal.',
          photoArtId: type === 'photo' && !uploadedPhotoDataUrl ? 'cedar-box' : null,
          photoDataUrl: type === 'photo' ? uploadedPhotoDataUrl : null,
          videoTheme: type === 'video' ? 'studio' : null,
          location: 'Home Journal',
          cameraMeta: type === 'photo' ? 'Uploaded photo' : 'Journal entry',
          otsHash: randHex + '9f21c840a12b...pending',
          exportPath: 'entries/' + yearStr + '/' + dateAbout + '_' + personId + '_' + (slug || 'entry') + '/'
        };

        state.entries = NS.Data.addUserEntry(newEntry);
        if (visibility !== 'Family' && state.scope === 'family') {
          state.scope = 'all';
          var scopeBtns = els.scopeGroup.querySelectorAll('[data-scope]');
          for (var i = 0; i < scopeBtns.length; i++) {
            scopeBtns[i].classList.toggle('is-active', scopeBtns[i].getAttribute('data-scope') === 'all');
          }
        }
        els.form.reset();
        if (els.photoUploadRow) els.photoUploadRow.hidden = true;
        closeModal();
        state.year = 'ALL';
        state.person = 'ALL';
        state.type = 'ALL';
        state.query = '';
        if (els.searchInput) els.searchInput.value = '';
        if (els.searchClear) els.searchClear.hidden = true;
        var visible = getVisibleEntries();
        var newIdx = visible.findIndex(function (e) {
          return e.id === newEntry.id;
        });
        if (state.viewMode === 'book' && newIdx >= 0) {
          flipToIndex(newIdx);
        } else {
          renderAll();
        }
        showToast('Saved "' + title + '" to your journal');
      });
    }

    window.addEventListener('keydown', function (ev) {
      if (ev.key === 'Escape' && els.modal && els.modal.classList.contains('is-open')) {
        closeModal();
        return;
      }
      var tag = ev.target && ev.target.tagName ? ev.target.tagName.toLowerCase() : '';
      var isTyping = tag === 'input' || tag === 'textarea' || tag === 'select';
      if (isTyping || (els.modal && els.modal.classList.contains('is-open'))) return;

      if (state.viewMode === 'book') {
        if (ev.key === 'ArrowRight') {
          ev.preventDefault();
          if (state.type === 'video') selectTvChannel(state.pageIndex + 1);
          else if (state.type === 'photo') selectCarouselSlide(state.pageIndex + 1);
          else if (state.type === 'voice') selectRadioStation(state.pageIndex + 1);
          else flipToIndex(state.pageIndex + 1, 'next');
        } else if (ev.key === 'ArrowLeft') {
          ev.preventDefault();
          if (state.type === 'video') selectTvChannel(state.pageIndex - 1);
          else if (state.type === 'photo') selectCarouselSlide(state.pageIndex - 1);
          else if (state.type === 'voice') selectRadioStation(state.pageIndex - 1);
          else flipToIndex(state.pageIndex - 1, 'prev');
        }
      }
    });
  }

  function bootstrap() {
    els = {
      searchInput: document.getElementById('hj-search'),
      searchClear: document.getElementById('hj-search-clear'),
      viewGroup: document.getElementById('hj-view-group'),
      scopeGroup: document.getElementById('hj-scope-group'),
      addBtn: document.getElementById('hj-add-btn'),
      bookWorkspace: document.getElementById('hj-book-workspace'),
      bookStage: document.getElementById('hj-book-stage'),
      tvStage: document.getElementById('hj-tv-stage'),
      carouselStage: document.getElementById('hj-carousel-stage'),
      radioStage: document.getElementById('hj-radio-stage'),
      bookPeople: document.getElementById('hj-book-people'),
      bookTypes: document.getElementById('hj-book-types'),
      bookTabs: document.getElementById('hj-book-tabs'),
      spread: document.getElementById('hj-spread'),
      pageLeft: document.getElementById('hj-page-left'),
      pageRight: document.getElementById('hj-page-right'),
      flipLayer: document.getElementById('hj-flip-layer'),
      cornerPrev: document.getElementById('hj-corner-prev'),
      cornerNext: document.getElementById('hj-corner-next'),
      bookPrev: document.getElementById('hj-book-prev'),
      bookNext: document.getElementById('hj-book-next'),
      bookCounter: document.getElementById('hj-book-counter'),
      bookRandom: document.getElementById('hj-book-random'),
      bookSound: document.getElementById('hj-book-sound'),
      ribbonYear: document.getElementById('hj-ribbon-year'),
      scrollWorkspace: document.getElementById('hj-scroll-workspace'),
      sortBtn: document.getElementById('hj-sort-btn'),
      yearList: document.getElementById('hj-year-list'),
      personList: document.getElementById('hj-person-list'),
      typeList: document.getElementById('hj-type-list'),
      feedSummary: document.getElementById('hj-feed-summary'),
      feed: document.getElementById('hj-feed'),
      modal: document.getElementById('hj-modal'),
      modalClose: document.getElementById('hj-modal-close'),
      modalCancel: document.getElementById('hj-modal-cancel'),
      form: document.getElementById('hj-form'),
      formType: document.getElementById('hj-form-type'),
      photoUploadRow: document.getElementById('hj-photo-upload-row'),
      photoFile: document.getElementById('hj-photo-file'),
      photoPreview: document.getElementById('hj-photo-preview'),
      resetDemoBtn: document.getElementById('hj-reset-demo'),
      toast: document.getElementById('hj-toast')
    };

    state.entries = NS.Data.loadEntries();
    bindEvents();
    renderAll();
  }

  document.addEventListener('DOMContentLoaded', bootstrap);
})();
