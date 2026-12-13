(function () {
  'use strict';

  var NS = (window.TimeStamp = window.TimeStamp || {});

  var state = {
    entries: [],
    filteredEntries: [],
    matchedIds: null,
    searchQuery: '',
    searchMode: 'context', // 'context' | 'isolate'
    typeFilter: 'ALL',
    personFilter: 'ALL',
    yearFilter: 'ALL',
    viewMode: 'ring', // 'ring' | 'orbit' | 'wall'
    theme: 'chamber', // 'chamber' | 'vault'
    activeEntryId: null
  };

  var els = {};
  var toastTimer = null;

  function showToast(msg) {
    if (!els.toast) return;
    els.toast.textContent = msg;
    els.toast.classList.add('is-visible');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () {
      els.toast.classList.remove('is-visible');
    }, 2600);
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
      entry.type,
      entry.code,
      (entry.tags || []).join(' '),
      person ? person.name : 'world',
      world
    ]
      .join(' ')
      .toLowerCase();

    var tokens = q.toLowerCase().split(/\s+/).filter(Boolean);
    return tokens.every(function (tok) {
      return haystack.indexOf(tok) !== -1;
    });
  }

  function applyFilters(fromSearch) {
    var scoped = state.entries.filter(function (entry) {
      if (state.typeFilter !== 'ALL' && entry.type !== state.typeFilter) return false;
      if (state.personFilter !== 'ALL' && entry.personId !== state.personFilter) return false;
      if (state.yearFilter !== 'ALL' && (entry.dateAbout || '').slice(0, 4) !== state.yearFilter) return false;
      return true;
    });

    var q = state.searchQuery.trim();
    var matchedSet = null;
    if (q) {
      matchedSet = new Set();
      scoped.forEach(function (entry) {
        if (matchesQuery(entry, q)) matchedSet.add(entry.id);
      });
    }

    state.filteredEntries = scoped;
    state.matchedIds = matchedSet;

    var ringItems =
      matchedSet && state.searchMode === 'isolate'
        ? scoped.filter(function (e) {
            return matchedSet.has(e.id);
          })
        : scoped;

    if (els.emptyState) {
      els.emptyState.hidden = ringItems.length > 0;
    }

    NS.Ring3D.setItems(scoped, matchedSet, state.searchMode);
    NS.Dial.update(state.entries, ringItems, state.yearFilter, state.activeEntryId);

    if (els.searchTelemetry) {
      if (q) {
        els.searchTelemetry.textContent =
          (matchedSet ? matchedSet.size : 0) + ' MATCH' + (matchedSet && matchedSet.size === 1 ? '' : 'ES') + ' / ' + scoped.length;
      } else {
        els.searchTelemetry.textContent = scoped.length + ' / ' + state.entries.length + ' ONLINE';
      }
    }

    if (fromSearch && q) {
      NS.Chamber.triggerScan();
      NS.Audio.scan();
      if (els.searchWrap) {
        els.searchWrap.classList.remove('is-scanning');
        void els.searchWrap.offsetWidth;
        els.searchWrap.classList.add('is-scanning');
      }
    }
  }

  function updateActiveHud(entry, idx, total) {
    state.activeEntryId = entry ? entry.id : null;
    if (els.hudIndexBadge) {
      var curStr = idx >= 0 ? String(idx + 1).padStart(2, '0') : '00';
      var totStr = String(total || 0).padStart(2, '0');
      els.hudIndexBadge.textContent = curStr + ' / ' + totStr;
    }
    if (els.hudActiveDate) {
      els.hudActiveDate.textContent = entry ? entry.fuzzyLabel || entry.dateDisplay : 'NO RECORD';
    }
    if (els.hudActiveTitle) {
      els.hudActiveTitle.textContent = entry ? entry.title : 'Adjust search or filters';
    }
    if (entry) {
      NS.Dial.setActiveEntry(entry.id);
    }
  }

  function setViewMode(mode) {
    state.viewMode = mode;
    var isWall = mode === 'wall';
    var isTunnel = mode === 'tunnel';
    if (els.stageViewport) {
      els.stageViewport.hidden = isWall;
      els.stageViewport.classList.toggle('is-tunnel', isTunnel);
    }
    if (els.tunnelHudHint) els.tunnelHudHint.hidden = !isTunnel;
    if (els.wallView) els.wallView.hidden = !isWall;
    if (els.orbitalDock) els.orbitalDock.style.display = isWall ? 'none' : '';
    if (els.stageActiveHud) els.stageActiveHud.style.display = isWall ? 'none' : '';

    NS.Chamber.setMode(mode);
    if (!isWall) {
      NS.Ring3D.setViewMode(mode);
    }

    var btns = document.querySelectorAll('#view-mode-group [data-view]');
    for (var i = 0; i < btns.length; i++) {
      btns[i].classList.toggle('is-active', btns[i].getAttribute('data-view') === mode);
    }
  }

  function setTheme(theme) {
    state.theme = theme === 'vault' ? 'vault' : 'chamber';
    document.documentElement.setAttribute('data-theme', state.theme);
    if (els.themeToggle) {
      els.themeToggle.textContent = state.theme === 'vault' ? 'VAULT' : 'CHAMBER';
      els.themeToggle.classList.toggle('is-on', state.theme === 'vault');
    }
  }

  function resetAllFilters() {
    state.searchQuery = '';
    state.typeFilter = 'ALL';
    state.personFilter = 'ALL';
    state.yearFilter = 'ALL';
    if (els.searchInput) els.searchInput.value = '';
    if (els.searchClear) els.searchClear.hidden = true;
    if (els.searchWrap) els.searchWrap.classList.remove('has-query');
    syncFilterButtons();
    applyFilters(false);
  }

  function syncFilterButtons() {
    var typeBtns = document.querySelectorAll('#type-filters [data-type]');
    for (var i = 0; i < typeBtns.length; i++) {
      typeBtns[i].classList.toggle('is-active', typeBtns[i].getAttribute('data-type') === state.typeFilter);
    }
    var personBtns = document.querySelectorAll('#person-filters [data-person]');
    for (var j = 0; j < personBtns.length; j++) {
      personBtns[j].classList.toggle('is-active', personBtns[j].getAttribute('data-person') === state.personFilter);
    }
  }

  function openInspectorFor(entry) {
    if (!entry) return;
    NS.Inspector.open(entry, state.entries);
  }

  function bindUiEvents() {
    if (els.searchInput) {
      els.searchInput.addEventListener('input', function () {
        state.searchQuery = els.searchInput.value;
        var hasQ = state.searchQuery.trim().length > 0;
        if (els.searchClear) els.searchClear.hidden = !hasQ;
        if (els.searchWrap) els.searchWrap.classList.toggle('has-query', hasQ);
        applyFilters(true);
      });
    }

    if (els.searchClear) {
      els.searchClear.addEventListener('click', function () {
        state.searchQuery = '';
        els.searchInput.value = '';
        els.searchClear.hidden = true;
        els.searchWrap.classList.remove('has-query');
        applyFilters(false);
      });
    }

    if (els.searchModeBtn) {
      els.searchModeBtn.addEventListener('click', function () {
        state.searchMode = state.searchMode === 'context' ? 'isolate' : 'context';
        els.searchModeBtn.textContent = 'MODE: ' + state.searchMode.toUpperCase();
        els.searchModeBtn.classList.toggle('is-on', state.searchMode === 'isolate');
        applyFilters(false);
      });
    }

    if (els.viewModeGroup) {
      els.viewModeGroup.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-view]');
        if (!btn) return;
        setViewMode(btn.getAttribute('data-view'));
      });
    }

    if (els.themeToggle) {
      els.themeToggle.addEventListener('click', function () {
        setTheme(state.theme === 'chamber' ? 'vault' : 'chamber');
      });
    }

    if (els.audioToggle) {
      els.audioToggle.addEventListener('click', function () {
        var next = !NS.Audio.isEnabled();
        NS.Audio.setEnabled(next);
        els.audioToggle.textContent = next ? 'AUDIO ON' : 'AUDIO OFF';
        els.audioToggle.classList.toggle('is-on', next);
      });
    }

    if (els.recordOpenBtn) {
      els.recordOpenBtn.addEventListener('click', function () {
        NS.Inspector.openRecordModal();
      });
    }

    if (els.typeFilters) {
      els.typeFilters.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-type]');
        if (!btn) return;
        state.typeFilter = btn.getAttribute('data-type');
        syncFilterButtons();
        applyFilters(false);
      });
    }

    if (els.personFilters) {
      els.personFilters.addEventListener('click', function (ev) {
        var btn = ev.target.closest('[data-person]');
        if (!btn) return;
        state.personFilter = btn.getAttribute('data-person');
        syncFilterButtons();
        applyFilters(false);
      });
    }

    if (els.dialExpandBtn && els.orbitalDock) {
      els.dialExpandBtn.addEventListener('click', function () {
        var expanded = els.orbitalDock.classList.toggle('is-expanded');
        els.dialExpandBtn.textContent = expanded ? 'COMPACT' : 'EXPAND';
      });
    }

    if (els.ringPrevBtn) {
      els.ringPrevBtn.addEventListener('click', function () {
        NS.Ring3D.step(-1);
      });
    }
    if (els.ringNextBtn) {
      els.ringNextBtn.addEventListener('click', function () {
        NS.Ring3D.step(1);
      });
    }
    if (els.dockInspectBtn) {
      els.dockInspectBtn.addEventListener('click', function () {
        openInspectorFor(NS.Ring3D.getActiveEntry());
      });
    }
    if (els.emptyResetBtn) {
      els.emptyResetBtn.addEventListener('click', resetAllFilters);
    }

    // Keyboard shortcuts
    window.addEventListener('keydown', function (ev) {
      var tag = ev.target && ev.target.tagName ? ev.target.tagName.toLowerCase() : '';
      var isTyping = tag === 'input' || tag === 'textarea' || tag === 'select';

      if (ev.key === 'Escape') {
        if (NS.Inspector.isOpen()) {
          NS.Inspector.close();
          return;
        }
        if (NS.Inspector.isRecordOpen()) {
          NS.Inspector.closeRecordModal();
          return;
        }
        if (state.searchQuery) {
          state.searchQuery = '';
          if (els.searchInput) els.searchInput.value = '';
          if (els.searchClear) els.searchClear.hidden = true;
          if (els.searchWrap) els.searchWrap.classList.remove('has-query');
          applyFilters(false);
        }
        return;
      }

      if (isTyping || NS.Inspector.isOpen() || NS.Inspector.isRecordOpen()) return;

      if (ev.key === '/') {
        ev.preventDefault();
        if (els.searchInput) els.searchInput.focus();
      } else if (ev.key === 'ArrowLeft') {
        ev.preventDefault();
        NS.Ring3D.step(-1);
      } else if (ev.key === 'ArrowRight') {
        ev.preventDefault();
        NS.Ring3D.step(1);
      } else if (ev.key === 'ArrowUp' && state.viewMode === 'tunnel') {
        ev.preventDefault();
        NS.Ring3D.step(1);
      } else if (ev.key === 'ArrowDown' && state.viewMode === 'tunnel') {
        ev.preventDefault();
        NS.Ring3D.step(-1);
      } else if (ev.key === 'Enter' || ev.key === ' ') {
        ev.preventDefault();
        openInspectorFor(NS.Ring3D.getActiveEntry());
      } else if (ev.key === '1') {
        setViewMode('ring');
      } else if (ev.key === '2') {
        setViewMode('tunnel');
      } else if (ev.key === '3') {
        setViewMode('wall');
      }
    });
  }

  function bootstrap() {
    els = {
      chamberCanvas: document.getElementById('chamber-canvas'),
      searchWrap: document.getElementById('search-wrap'),
      searchInput: document.getElementById('search-input'),
      searchClear: document.getElementById('search-clear'),
      searchModeBtn: document.getElementById('search-mode-btn'),
      searchTelemetry: document.getElementById('search-telemetry'),
      viewModeGroup: document.getElementById('view-mode-group'),
      themeToggle: document.getElementById('theme-toggle'),
      audioToggle: document.getElementById('audio-toggle'),
      recordOpenBtn: document.getElementById('record-open-btn'),
      typeFilters: document.getElementById('type-filters'),
      personFilters: document.getElementById('person-filters'),
      stripYears: document.getElementById('cube-strip-years'),
      stripCells: document.getElementById('cube-strip-cells'),
      stageViewport: document.getElementById('stage-viewport'),
      tunnelHudHint: document.getElementById('tunnel-hud-hint'),
      ringPivot: document.getElementById('ring-pivot'),
      wallView: document.getElementById('wall-view'),
      emptyState: document.getElementById('empty-state'),
      emptyResetBtn: document.getElementById('empty-reset-btn'),
      orbitalDock: document.getElementById('orbital-dock'),
      dialSvg: document.getElementById('orbital-dial-svg'),
      dialCenterLabel: document.getElementById('dial-center-label'),
      dialCenterSub: document.getElementById('dial-center-sub'),
      dialExpandBtn: document.getElementById('dial-expand-btn'),
      stageActiveHud: document.getElementById('stage-active-hud'),
      ringPrevBtn: document.getElementById('ring-prev-btn'),
      ringNextBtn: document.getElementById('ring-next-btn'),
      hudIndexBadge: document.getElementById('hud-index-badge'),
      hudActiveDate: document.getElementById('hud-active-date'),
      hudActiveTitle: document.getElementById('hud-active-title'),
      dockInspectBtn: document.getElementById('dock-inspect-btn'),
      inspectorOverlay: document.getElementById('inspector-overlay'),
      inspectorBody: document.getElementById('inspector-body'),
      recordModal: document.getElementById('record-modal'),
      recordForm: document.getElementById('record-form'),
      toast: document.getElementById('toast-banner')
    };

    state.entries = NS.Data.loadEntries();
    state.activeEntryId = state.entries[0] ? state.entries[0].id : null;

    NS.Chamber.init(els.chamberCanvas);

    NS.Ring3D.init(els.stageViewport, els.ringPivot, {
      onInspect: openInspectorFor,
      onActiveChange: updateActiveHud
    });

    NS.Dial.init(
      {
        dialSvg: els.dialSvg,
        dialCenterLabel: els.dialCenterLabel,
        dialCenterSub: els.dialCenterSub,
        stripYears: els.stripYears,
        stripCells: els.stripCells,
        wallContainer: els.wallView
      },
      {
        onSelectYear: function (year) {
          state.yearFilter = year;
          applyFilters(false);
        },
        onSelectEntry: function (entryId, switchToRing) {
          if (switchToRing && state.viewMode === 'wall') {
            setViewMode('ring');
          }
          if (!NS.Ring3D.spinToId(entryId)) {
            // If entry is outside current filter, expand year filter to ALL and spin
            state.yearFilter = 'ALL';
            state.typeFilter = 'ALL';
            state.personFilter = 'ALL';
            syncFilterButtons();
            applyFilters(false);
            NS.Ring3D.spinToId(entryId);
          }
        },
        onInspectEntry: function (entryId) {
          var target = state.entries.find(function (e) {
            return e.id === entryId;
          });
          if (target) openInspectorFor(target);
        }
      }
    );

    NS.Inspector.init(
      {
        inspectorOverlay: els.inspectorOverlay,
        inspectorBody: els.inspectorBody,
        recordModal: els.recordModal,
        recordForm: els.recordForm
      },
      {
        onClose: function () {},
        onJumpToEntry: function (entryId) {
          if (!NS.Ring3D.spinToId(entryId)) {
            resetAllFilters();
            NS.Ring3D.spinToId(entryId);
          }
        },
        onCreateEntry: function (newEntry) {
          state.entries = NS.Data.addUserEntry(newEntry);
          state.typeFilter = 'ALL';
          state.personFilter = 'ALL';
          state.yearFilter = 'ALL';
          state.searchQuery = '';
          if (els.searchInput) els.searchInput.value = '';
          syncFilterButtons();
          applyFilters(false);
          setViewMode('ring');
          NS.Ring3D.spinToId(newEntry.id);
          showToast('ARCHIVED TO RING · ' + newEntry.code);
        },
        onResetDemo: function () {
          state.entries = NS.Data.resetDemoEntries();
          resetAllFilters();
          showToast('DEMO ARCHIVE RESTORED');
        }
      }
    );

    bindUiEvents();
    applyFilters(false);
    setViewMode('ring');
  }

  document.addEventListener('DOMContentLoaded', bootstrap);
})();
