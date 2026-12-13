(function () {
  'use strict';

  var NS = (window.TimeStamp = window.TimeStamp || {});

  var overlayEl = null;
  var bodyEl = null;
  var recordModalEl = null;
  var recordFormEl = null;

  var currentEntry = null;
  var allEntries = [];
  var isPlaying = false;
  var playStartMs = 0;
  var playOffsetSec = 0;
  var playRafId = null;
  var videoCanvas = null;
  var videoCtx = null;
  var photoLoupe = false;

  // Record modal media state
  var uploadedPhotoDataUrl = null;
  var recordedAudioUrl = null;
  var mediaRecorder = null;
  var recordingChunks = [];
  var recordingTimer = null;
  var recordingSeconds = 0;

  var callbacks = {
    onClose: function () {},
    onJumpToEntry: function () {},
    onCreateEntry: function () {},
    onResetDemo: function () {}
  };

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

  function stopPlayback() {
    isPlaying = false;
    if (playRafId) {
      cancelAnimationFrame(playRafId);
      playRafId = null;
    }
    var btn = bodyEl ? bodyEl.querySelector('#insp-play-btn') : null;
    if (btn) {
      btn.setAttribute('aria-label', 'Play');
      btn.innerHTML = '<span class="play-tri">▶</span>';
    }
  }

  function updateKaraokeProgress(sec) {
    if (!bodyEl || !currentEntry) return;
    var dur = Math.max(8, currentEntry.durationSec || 28);
    var ratio = Math.max(0, Math.min(1, sec / dur));

    var timeEl = bodyEl.querySelector('#insp-timecode');
    if (timeEl) {
      timeEl.textContent = formatSec(sec) + ' / ' + formatSec(dur);
    }

    var barEls = bodyEl.querySelectorAll('.insp-wave-bar');
    var activeBars = Math.floor(ratio * barEls.length);
    for (var i = 0; i < barEls.length; i++) {
      barEls[i].classList.toggle('is-played', i < activeBars);
      barEls[i].classList.toggle('is-head', i === activeBars);
    }

    var wordEls = bodyEl.querySelectorAll('.k-word');
    if (wordEls.length > 0) {
      var wordIdx = Math.min(wordEls.length - 1, Math.floor(ratio * wordEls.length));
      for (var w = 0; w < wordEls.length; w++) {
        wordEls[w].classList.toggle('is-spoken', w < wordIdx);
        wordEls[w].classList.toggle('is-current', w === wordIdx);
      }
    }

    var videoScrub = bodyEl.querySelector('#insp-video-scrub');
    if (videoScrub) {
      videoScrub.value = String(Math.round(ratio * 1000));
    }

    if (videoCanvas && videoCtx) {
      drawVideoFrame(sec, dur);
    }
  }

  function drawVideoFrame(sec, dur) {
    if (!videoCanvas || !videoCtx || !currentEntry) return;
    var w = videoCanvas.width;
    var h = videoCanvas.height;
    var t = sec;
    var theme = currentEntry.videoTheme || 'studio';

    videoCtx.clearRect(0, 0, w, h);

    if (theme === 'lighthouse') {
      var sky = videoCtx.createLinearGradient(0, 0, 0, h);
      sky.addColorStop(0, '#0c2330');
      sky.addColorStop(0.65, '#164e63');
      sky.addColorStop(1, '#082f49');
      videoCtx.fillStyle = sky;
      videoCtx.fillRect(0, 0, w, h);

      // Sweeping lighthouse beam
      var sweepAngle = -0.25 + Math.sin(t * 1.1) * 0.35;
      videoCtx.save();
      videoCtx.translate(w * 0.28, h * 0.34);
      videoCtx.rotate(sweepAngle);
      var beam = videoCtx.createLinearGradient(0, 0, w * 0.85, 0);
      beam.addColorStop(0, 'rgba(103, 232, 249, 0.72)');
      beam.addColorStop(1, 'rgba(103, 232, 249, 0)');
      videoCtx.fillStyle = beam;
      videoCtx.beginPath();
      videoCtx.moveTo(0, -8);
      videoCtx.lineTo(w * 0.85, -70);
      videoCtx.lineTo(w * 0.85, 70);
      videoCtx.lineTo(0, 8);
      videoCtx.closePath();
      videoCtx.fill();
      videoCtx.restore();

      // Tower & ocean waves
      videoCtx.fillStyle = '#0f172a';
      videoCtx.fillRect(0, h * 0.72, w, h * 0.28);
      videoCtx.fillStyle = '#e2e8f0';
      videoCtx.fillRect(w * 0.25, h * 0.34, 22, h * 0.42);
      videoCtx.fillStyle = '#67e8f9';
      videoCtx.beginPath();
      videoCtx.arc(w * 0.26 + 8, h * 0.34, 7, 0, Math.PI * 2);
      videoCtx.fill();
    } else if (theme === 'y2k') {
      videoCtx.fillStyle = '#07131a';
      videoCtx.fillRect(0, 0, w, h);
      // Warm kitchen amber + cyan CRT countdown
      var remain = Math.max(0, Math.ceil(10 - (t % 12)));
      videoCtx.strokeStyle = 'rgba(34, 211, 238, 0.3)';
      videoCtx.lineWidth = 1.5;
      videoCtx.strokeRect(40, 30, w - 80, h - 60);
      videoCtx.fillStyle = remain === 0 ? '#22d3ee' : '#fde047';
      videoCtx.font = '600 44px "JetBrains Mono", monospace';
      videoCtx.textAlign = 'center';
      videoCtx.fillText(remain === 0 ? '2000:00:00' : '23:59:' + (60 - remain < 10 ? '0' : '') + (60 - remain), w / 2, h / 2 + 10);
      videoCtx.fillStyle = 'rgba(207, 250, 254, 0.75)';
      videoCtx.font = '500 13px "JetBrains Mono", monospace';
      videoCtx.fillText('HI8 CAMCORDER · MAPLE ST KITCHEN', w / 2, h / 2 + 44);
    } else {
      // Studio / Recordist holographic pedestal live capture
      var bg = videoCtx.createRadialGradient(w / 2, h / 2, 16, w / 2, h / 2, w * 0.6);
      bg.addColorStop(0, '#13323e');
      bg.addColorStop(1, '#08141a');
      videoCtx.fillStyle = bg;
      videoCtx.fillRect(0, 0, w, h);

      for (var r = 0; r < 3; r++) {
        videoCtx.save();
        videoCtx.translate(w / 2, h / 2);
        videoCtx.rotate(t * (0.4 + r * 0.25) * (r % 2 === 0 ? 1 : -1));
        videoCtx.strokeStyle = 'rgba(34, 211, 238, ' + (0.65 - r * 0.16) + ')';
        videoCtx.lineWidth = 2;
        videoCtx.setLineDash([28, 16]);
        videoCtx.beginPath();
        videoCtx.arc(0, 0, 44 + r * 26, 0, Math.PI * 2);
        videoCtx.stroke();
        videoCtx.restore();
      }

      // Live audio bars across bottom
      for (var b = 0; b < 32; b++) {
        var bh = 8 + Math.abs(Math.sin(t * 5 + b * 0.45)) * 28;
        videoCtx.fillStyle = 'rgba(103, 232, 249, 0.78)';
        videoCtx.fillRect(46 + b * 14, h - 22 - bh, 8, bh);
      }
    }

    // Subtle scanlines + live HUD overlay
    videoCtx.fillStyle = 'rgba(255, 255, 255, 0.04)';
    for (var y = 0; y < h; y += 4) {
      videoCtx.fillRect(0, y, w, 1);
    }
    videoCtx.fillStyle = '#22d3ee';
    videoCtx.font = '500 11px "JetBrains Mono", monospace';
    videoCtx.textAlign = 'left';
    videoCtx.fillText((isPlaying ? '● PLAY  ' : '❚❚ PAUSE  ') + formatSec(t) + ' / ' + formatSec(dur), 14, 22);
    videoCtx.textAlign = 'right';
    videoCtx.fillText(currentEntry.code, w - 14, 22);
  }

  function playLoop(now) {
    if (!isPlaying || !currentEntry) return;
    var dur = Math.max(8, currentEntry.durationSec || 28);
    var elapsed = playOffsetSec + (now - playStartMs) / 1000;
    if (elapsed >= dur) {
      playOffsetSec = 0;
      updateKaraokeProgress(dur);
      stopPlayback();
      return;
    }
    updateKaraokeProgress(elapsed);
    playRafId = requestAnimationFrame(playLoop);
  }

  function togglePlayback() {
    if (!currentEntry) return;
    if (isPlaying) {
      playOffsetSec += (performance.now() - playStartMs) / 1000;
      stopPlayback();
      return;
    }
    var dur = Math.max(8, currentEntry.durationSec || 28);
    if (playOffsetSec >= dur - 0.1) playOffsetSec = 0;
    isPlaying = true;
    playStartMs = performance.now();
    var btn = bodyEl.querySelector('#insp-play-btn');
    if (btn) {
      btn.setAttribute('aria-label', 'Pause');
      btn.innerHTML = '<span class="pause-bars">❚❚</span>';
    }
    NS.Audio.lock();
    playRafId = requestAnimationFrame(playLoop);
  }

  function seekToRatio(ratio) {
    if (!currentEntry) return;
    var dur = Math.max(8, currentEntry.durationSec || 28);
    playOffsetSec = Math.max(0, Math.min(dur, ratio * dur));
    playStartMs = performance.now();
    updateKaraokeProgress(playOffsetSec);
  }

  function buildKaraokeWordsHtml(text) {
    var words = String(text || '').split(/\s+/);
    return words
      .map(function (w, idx) {
        return (
          '<span class="k-word" data-word-idx="' +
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

  function buildMediaSection(entry) {
    if (entry.type === 'voice') {
      var bars = [];
      for (var i = 0; i < 64; i++) {
        var h = 10 + Math.round(Math.abs(Math.sin(i * 0.62) * Math.cos(i * 0.21)) * 30);
        bars.push(
          '<span class="insp-wave-bar" data-bar-idx="' +
            i +
            '" style="height:' +
            h +
            'px"></span>'
        );
      }
      var realAudioHtml = entry.audioDataUrl
        ? '<audio controls src="' + escapeHtml(entry.audioDataUrl) + '" class="insp-native-audio"></audio>'
        : '';

      return (
        '<div class="insp-player glass-sub">' +
        '<button type="button" id="insp-play-btn" class="insp-play-btn" aria-label="Play"><span class="play-tri">▶</span></button>' +
        '<div class="insp-wave-track" id="insp-wave-track">' +
        bars.join('') +
        '</div>' +
        '<span class="mono insp-timecode" id="insp-timecode">0:00 / ' +
        formatSec(entry.durationSec || 28) +
        '</span>' +
        '</div>' +
        realAudioHtml +
        '<div class="insp-transcript-block">' +
        '<div class="mono insp-sublabel">SYNCHRONIZED TRANSCRIPT · CLICK ANY WORD TO SEEK</div>' +
        '<p class="insp-karaoke-text">' +
        buildKaraokeWordsHtml(entry.transcript) +
        '</p>' +
        '</div>'
      );
    }

    if (entry.type === 'video') {
      return (
        '<div class="insp-video-shell">' +
        '<canvas id="insp-video-canvas" width="540" height="270" class="insp-video-canvas"></canvas>' +
        '<div class="insp-video-controls">' +
        '<button type="button" id="insp-play-btn" class="insp-play-btn small" aria-label="Play"><span class="play-tri">▶</span></button>' +
        '<input type="range" id="insp-video-scrub" min="0" max="1000" value="0" class="insp-scrub-range" aria-label="Video timeline" />' +
        '<span class="mono insp-timecode" id="insp-timecode">0:00 / ' +
        formatSec(entry.durationSec || 26) +
        '</span>' +
        '</div>' +
        '</div>' +
        '<div class="insp-transcript-block">' +
        '<div class="mono insp-sublabel">ARCHIVAL CAPTION TRACK · CLICK WORD TO SEEK</div>' +
        '<p class="insp-karaoke-text">' +
        buildKaraokeWordsHtml(entry.transcript) +
        '</p>' +
        '</div>'
      );
    }

    if (entry.type === 'photo') {
      var art = entry.photoDataUrl
        ? '<img src="' + escapeHtml(entry.photoDataUrl) + '" alt="' + escapeHtml(entry.title) + '" class="insp-photo-img" />'
        : NS.Data.renderPhotoArt(entry.photoArtId, entry.title, entry.dateDisplay);
      return (
        '<div class="insp-photo-stage">' +
        '<div class="insp-photo-frame">' +
        art +
        '<div class="insp-loupe-overlay' +
        (photoLoupe ? ' is-open' : '') +
        '" id="insp-loupe-overlay">' +
        '<div class="mono">CAPTURE · ' +
        escapeHtml(entry.cameraMeta || '35mm Archive') +
        '</div>' +
        '<div class="mono">LOCATION · ' +
        escapeHtml(entry.location || 'Family Archive') +
        '</div>' +
        '<div class="mono">DATE ABOUT · ' +
        escapeHtml(entry.dateDisplay) +
        '</div>' +
        '</div>' +
        '</div>' +
        '<div class="insp-photo-toolbar">' +
        '<span class="insp-caption">' +
        escapeHtml(entry.caption) +
        '</span>' +
        '<button type="button" class="mono insp-loupe-btn" id="insp-loupe-btn">' +
        (photoLoupe ? 'HIDE META LOUPE' : 'META LOUPE') +
        '</button>' +
        '</div>' +
        '</div>' +
        '<div class="insp-transcript-block">' +
        '<div class="mono insp-sublabel">ARCHIVAL NOTES</div>' +
        '<p class="insp-prose">' +
        escapeHtml(entry.transcript) +
        '</p>' +
        '</div>'
      );
    }

    // letter or world
    return (
      '<div class="insp-letter-sheet">' +
      '<div class="mono insp-sublabel">' +
      (entry.type === 'world' ? 'WORLD CONTEXT DISPATCH' : 'TRANSCRIBED ARCHIVAL MANUSCRIPT') +
      '</div>' +
      '<p class="insp-prose large">' +
      escapeHtml(entry.transcript) +
      '</p>' +
      '<p class="insp-caption">' +
      escapeHtml(entry.caption) +
      '</p>' +
      '</div>'
    );
  }

  function renderInspector(entry) {
    if (!bodyEl || !entry) return;
    stopPlayback();
    currentEntry = entry;
    playOffsetSec = 0;
    photoLoupe = false;

    var person = entry.personId ? NS.Data.PEOPLE[entry.personId] : null;
    var authorName = person ? person.name : 'World Daily Cache';
    var monoBadge = person ? person.monogram : 'WD';
    var ringColor = person ? person.color : '#0e7490';

    var related = entry.sharedEventId
      ? allEntries.filter(function (e) {
          return e.sharedEventId === entry.sharedEventId && e.id !== entry.id;
        })
      : [];

    var worldItems = NS.Data.getWorldBundle(entry.dateAbout);
    var worldHtml = worldItems
      .map(function (w) {
        return (
          '<article class="insp-world-card">' +
          '<div class="mono insp-world-cat">' +
          escapeHtml(w.category) +
          ' · ' +
          escapeHtml(w.time) +
          '</div>' +
          '<div class="insp-world-headline">' +
          escapeHtml(w.headline) +
          '</div>' +
          '<div class="insp-world-src">' +
          escapeHtml(w.source) +
          (w.pinned ? ' · Pinned by ' + escapeHtml(w.pinned) : '') +
          '</div>' +
          '</article>'
        );
      })
      .join('');

    var relatedHtml = '';
    if (related.length > 0) {
      relatedHtml =
        '<div class="insp-side-section">' +
        '<div class="mono insp-sublabel">SHARED EVENT · FAMILY PERSPECTIVES</div>' +
        '<div class="insp-related-list">' +
        related
          .map(function (rel) {
            var rp = rel.personId ? NS.Data.PEOPLE[rel.personId] : null;
            return (
              '<button type="button" class="insp-related-btn" data-jump-id="' +
              escapeHtml(rel.id) +
              '">' +
              '<span class="author-dot" style="background:' +
              (rp ? rp.color : '#0e7490') +
              '">' +
              (rp ? rp.monogram : 'WD') +
              '</span>' +
              '<span class="insp-related-meta">' +
              '<strong>' +
              escapeHtml(rp ? rp.name : 'World Context') +
              ' · ' +
              escapeHtml(rel.type) +
              '</strong>' +
              '<span>' +
              escapeHtml(rel.title) +
              '</span>' +
              '</span>' +
              '<span class="mono insp-jump-arrow">→</span>' +
              '</button>'
            );
          })
          .join('') +
        '</div>' +
        '</div>';
    }

    var tagsHtml = (entry.tags || [])
      .map(function (t) {
        return '<span class="mono insp-tag">#' + escapeHtml(t) + '</span>';
      })
      .join('');

    bodyEl.innerHTML =
      '<div class="insp-top-bar">' +
      '<div class="insp-identity">' +
      '<span class="author-dot lg" style="background:' +
      ringColor +
      '">' +
      monoBadge +
      '</span>' +
      '<div>' +
      '<div class="mono insp-kicker">' +
      escapeHtml(entry.code) +
      (entry.sharedEventTitle ? ' · SHARED EVENT: ' + escapeHtml(entry.sharedEventTitle) : '') +
      '</div>' +
      '<h2 class="insp-title">' +
      escapeHtml(entry.title) +
      '</h2>' +
      '</div>' +
      '</div>' +
      '<div class="insp-top-actions">' +
      '<span class="mono insp-vis-pill">' +
      escapeHtml(entry.visibility) +
      ' · Visible</span>' +
      '<button type="button" class="mono insp-close-btn" id="insp-close-btn">✕ CLOSE [ESC]</button>' +
      '</div>' +
      '</div>' +
      '<div class="insp-provenance-strip mono">' +
      '<span>AUTHOR: ' +
      escapeHtml(authorName) +
      '</span>' +
      '<span>ABOUT: ' +
      escapeHtml(entry.fuzzyLabel || entry.dateDisplay) +
      '</span>' +
      '<span>RECORDED: ' +
      escapeHtml(entry.recordedUtc) +
      '</span>' +
      '<span>TZ: ' +
      escapeHtml(entry.timezone) +
      '</span>' +
      '</div>' +
      '<div class="insp-columns">' +
      '<div class="insp-main-col">' +
      buildMediaSection(entry) +
      '<div class="insp-tags-row">' +
      tagsHtml +
      '</div>' +
      '</div>' +
      '<aside class="insp-side-col">' +
      relatedHtml +
      '<div class="insp-side-section">' +
      '<div class="mono insp-sublabel">THE WORLD THAT DAY · ' +
      escapeHtml(entry.dateDisplay) +
      '</div>' +
      '<div class="insp-world-grid">' +
      worldHtml +
      '</div>' +
      '</div>' +
      '<div class="insp-side-section insp-ots-box">' +
      '<div class="mono insp-sublabel">OPENTIMESTAMPS & PLAIN EXPORT</div>' +
      '<div class="mono insp-ots-hash">SHA-256: ' +
      escapeHtml(entry.otsHash) +
      '</div>' +
      '<div class="mono insp-export-path">' +
      escapeHtml(entry.exportPath) +
      '</div>' +
      '</div>' +
      '</aside>' +
      '</div>';

    videoCanvas = bodyEl.querySelector('#insp-video-canvas');
    videoCtx = videoCanvas ? videoCanvas.getContext('2d') : null;
    if (videoCanvas) {
      drawVideoFrame(0, Math.max(8, entry.durationSec || 26));
    }

    // Wire inspector interactions
    var closeBtn = bodyEl.querySelector('#insp-close-btn');
    if (closeBtn) {
      closeBtn.addEventListener('click', close);
    }
    var playBtn = bodyEl.querySelector('#insp-play-btn');
    if (playBtn) {
      playBtn.addEventListener('click', togglePlayback);
    }
    var waveTrack = bodyEl.querySelector('#insp-wave-track');
    if (waveTrack) {
      waveTrack.addEventListener('click', function (ev) {
        var rect = waveTrack.getBoundingClientRect();
        var ratio = (ev.clientX - rect.left) / Math.max(1, rect.width);
        seekToRatio(ratio);
      });
    }
    var scrub = bodyEl.querySelector('#insp-video-scrub');
    if (scrub) {
      scrub.addEventListener('input', function () {
        seekToRatio(parseInt(scrub.value, 10) / 1000);
      });
    }
    var loupeBtn = bodyEl.querySelector('#insp-loupe-btn');
    if (loupeBtn) {
      loupeBtn.addEventListener('click', function () {
        photoLoupe = !photoLoupe;
        var ov = bodyEl.querySelector('#insp-loupe-overlay');
        if (ov) ov.classList.toggle('is-open', photoLoupe);
        loupeBtn.textContent = photoLoupe ? 'HIDE META LOUPE' : 'META LOUPE';
      });
    }

    bodyEl.addEventListener('click', function (ev) {
      var wordEl = ev.target.closest('.k-word');
      if (wordEl) {
        var idx = parseInt(wordEl.getAttribute('data-word-idx'), 10) || 0;
        var total = parseInt(wordEl.getAttribute('data-total'), 10) || 1;
        seekToRatio(idx / total);
        return;
      }
      var jumpBtn = ev.target.closest('[data-jump-id]');
      if (jumpBtn) {
        var targetId = jumpBtn.getAttribute('data-jump-id');
        var next = allEntries.find(function (e) {
          return e.id === targetId;
        });
        if (next) {
          NS.Audio.lock();
          callbacks.onJumpToEntry(next.id);
          renderInspector(next);
        }
      }
    });
  }

  function open(entry, entriesList) {
    allEntries = entriesList || allEntries;
    if (!overlayEl) return;
    renderInspector(entry);
    overlayEl.classList.add('is-open');
    overlayEl.setAttribute('aria-hidden', 'false');
    document.body.classList.add('has-modal');
  }

  function close() {
    stopPlayback();
    if (!overlayEl) return;
    overlayEl.classList.remove('is-open');
    overlayEl.setAttribute('aria-hidden', 'true');
    document.body.classList.remove('has-modal');
    callbacks.onClose();
  }

  function isOpen() {
    return overlayEl ? overlayEl.classList.contains('is-open') : false;
  }

  // --- Record / Ingest Booth Modal ---
  function openRecordModal() {
    if (!recordModalEl) return;
    uploadedPhotoDataUrl = null;
    recordedAudioUrl = null;
    stopMicCapture();
    var previewEl = recordModalEl.querySelector('#rec-photo-preview');
    if (previewEl) previewEl.innerHTML = '';
    var audioStatus = recordModalEl.querySelector('#rec-audio-status');
    if (audioStatus) audioStatus.textContent = 'Optional: record live microphone audio or enter transcript text directly.';
    var resetBtn = recordModalEl.querySelector('#rec-reset-demo');
    if (resetBtn) {
      resetBtn.style.display = NS.Data.hasUserEntries() ? 'inline-flex' : 'none';
    }
    recordModalEl.classList.add('is-open');
    recordModalEl.setAttribute('aria-hidden', 'false');
    document.body.classList.add('has-modal');
  }

  function closeRecordModal() {
    stopMicCapture();
    if (!recordModalEl) return;
    recordModalEl.classList.remove('is-open');
    recordModalEl.setAttribute('aria-hidden', 'true');
    document.body.classList.remove('has-modal');
  }

  function isRecordOpen() {
    return recordModalEl ? recordModalEl.classList.contains('is-open') : false;
  }

  function stopMicCapture() {
    if (recordingTimer) {
      clearInterval(recordingTimer);
      recordingTimer = null;
    }
    if (mediaRecorder && mediaRecorder.state === 'recording') {
      try {
        mediaRecorder.stop();
      } catch (e) {
        // Ignore
      }
    }
    var micBtn = recordModalEl ? recordModalEl.querySelector('#rec-mic-btn') : null;
    if (micBtn) {
      micBtn.classList.remove('is-recording');
      micBtn.textContent = '● CAPTURE VOICE CLIP';
    }
  }

  function toggleMicCapture() {
    if (!recordModalEl) return;
    var statusEl = recordModalEl.querySelector('#rec-audio-status');
    var micBtn = recordModalEl.querySelector('#rec-mic-btn');

    if (mediaRecorder && mediaRecorder.state === 'recording') {
      stopMicCapture();
      return;
    }

    if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia || !window.MediaRecorder) {
      if (statusEl) statusEl.textContent = 'Browser microphone API unavailable here — your written transcript will still animate with karaoke playback.';
      return;
    }

    navigator.mediaDevices
      .getUserMedia({ audio: true })
      .then(function (stream) {
        recordingChunks = [];
        recordingSeconds = 0;
        mediaRecorder = new MediaRecorder(stream);
        mediaRecorder.ondataavailable = function (ev) {
          if (ev.data && ev.data.size > 0) recordingChunks.push(ev.data);
        };
        mediaRecorder.onstop = function () {
          stream.getTracks().forEach(function (t) {
            t.stop();
          });
          if (recordingChunks.length > 0) {
            var blob = new Blob(recordingChunks, { type: 'audio/webm' });
            recordedAudioUrl = URL.createObjectURL(blob);
            if (statusEl) {
              statusEl.textContent = 'Captured ' + Math.max(1, recordingSeconds) + 's local voice clip ready for archive.';
            }
          }
        };
        mediaRecorder.start();
        if (micBtn) {
          micBtn.classList.add('is-recording');
          micBtn.textContent = '■ STOP RECORDING (0s)';
        }
        if (statusEl) statusEl.textContent = 'Recording live chamber microphone...';
        recordingTimer = setInterval(function () {
          recordingSeconds++;
          if (micBtn) micBtn.textContent = '■ STOP RECORDING (' + recordingSeconds + 's)';
        }, 1000);
      })
      .catch(function () {
        if (statusEl) {
          statusEl.textContent = 'Microphone permission declined — you can still submit with text transcript.';
        }
      });
  }

  function init(els, opts) {
    overlayEl = els.inspectorOverlay;
    bodyEl = els.inspectorBody;
    recordModalEl = els.recordModal;
    recordFormEl = els.recordForm;

    if (opts && opts.onClose) callbacks.onClose = opts.onClose;
    if (opts && opts.onJumpToEntry) callbacks.onJumpToEntry = opts.onJumpToEntry;
    if (opts && opts.onCreateEntry) callbacks.onCreateEntry = opts.onCreateEntry;
    if (opts && opts.onResetDemo) callbacks.onResetDemo = opts.onResetDemo;

    if (overlayEl) {
      overlayEl.addEventListener('click', function (ev) {
        if (ev.target === overlayEl) close();
      });
    }

    if (recordModalEl) {
      recordModalEl.addEventListener('click', function (ev) {
        if (ev.target === recordModalEl || ev.target.closest('#rec-close-btn')) {
          closeRecordModal();
        }
      });

      var fileInput = recordModalEl.querySelector('#rec-photo-file');
      var previewEl = recordModalEl.querySelector('#rec-photo-preview');
      if (fileInput) {
        fileInput.addEventListener('change', function () {
          var file = fileInput.files && fileInput.files[0];
          if (!file) return;
          var reader = new FileReader();
          reader.onload = function () {
            uploadedPhotoDataUrl = String(reader.result || '');
            if (previewEl) {
              previewEl.innerHTML = '<img src="' + escapeHtml(uploadedPhotoDataUrl) + '" alt="Upload preview" />';
            }
          };
          reader.readAsDataURL(file);
        });
      }

      var typeSelect = recordModalEl.querySelector('#rec-type');
      var photoRow = recordModalEl.querySelector('#rec-photo-row');
      var audioRow = recordModalEl.querySelector('#rec-audio-row');
      if (typeSelect) {
        typeSelect.addEventListener('change', function () {
          var v = typeSelect.value;
          if (photoRow) photoRow.style.display = v === 'photo' ? 'flex' : 'none';
          if (audioRow) audioRow.style.display = v === 'voice' || v === 'video' ? 'flex' : 'none';
        });
      }

      var micBtn = recordModalEl.querySelector('#rec-mic-btn');
      if (micBtn) {
        micBtn.addEventListener('click', toggleMicCapture);
      }

      var resetBtn = recordModalEl.querySelector('#rec-reset-demo');
      if (resetBtn) {
        resetBtn.addEventListener('click', function () {
          callbacks.onResetDemo();
          closeRecordModal();
        });
      }
    }

    if (recordFormEl) {
      recordFormEl.addEventListener('submit', function (ev) {
        ev.preventDefault();
        var fd = new FormData(recordFormEl);
        var type = String(fd.get('type') || 'voice');
        var personId = String(fd.get('personId') || 'sam');
        var title = String(fd.get('title') || '').trim() || 'Untitled chamber memory';
        var dateAbout = String(fd.get('dateAbout') || '2026-12-12');
        var fuzzyLabel = String(fd.get('fuzzyLabel') || '').trim() || null;
        var visibility = String(fd.get('visibility') || 'Family');
        var sharedEventId = String(fd.get('sharedEventId') || '').trim() || null;
        var transcript =
          String(fd.get('transcript') || '').trim() ||
          'Archived directly inside the local TimeStamp recording chamber.';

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
          tags: ['local-capture', type, yearStr],
          durationSec: type === 'voice' || type === 'video' ? Math.max(12, recordingSeconds || Math.round(transcript.split(/\s+/).length * 0.6)) : 0,
          transcript: transcript,
          caption: 'Recorded locally in the TimeStamp archive booth.',
          photoArtId: type === 'photo' && !uploadedPhotoDataUrl ? 'cedar-box' : null,
          photoDataUrl: type === 'photo' ? uploadedPhotoDataUrl : null,
          audioDataUrl: type === 'voice' ? recordedAudioUrl : null,
          videoTheme: type === 'video' ? 'studio' : null,
          location: 'Local Archive Node',
          cameraMeta: type === 'photo' ? 'Local image ingest' : 'Chamber live capture',
          otsHash: randHex + '9f21c840a12b...pending · BTC mempool',
          exportPath: 'entries/' + yearStr + '/' + dateAbout + '_' + personId + '_' + (slug || 'entry') + '/'
        };

        recordFormEl.reset();
        closeRecordModal();
        NS.Audio.lock();
        callbacks.onCreateEntry(newEntry);
      });
    }
  }

  NS.Inspector = {
    init: init,
    open: open,
    close: close,
    isOpen: isOpen,
    openRecordModal: openRecordModal,
    closeRecordModal: closeRecordModal,
    isRecordOpen: isRecordOpen
  };
})();
