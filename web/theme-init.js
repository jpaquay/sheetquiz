(() => {
  function readStorage(key) {
    try {
      return localStorage.getItem(key);
    } catch (_) {
      return null;
    }
  }

  try {
    const rawTheme = readStorage('sheetquiz_theme');
    const stored = typeof rawTheme === 'string' ? rawTheme.trim().toLowerCase() : '';
    const hasExplicit = stored === 'light' || stored === 'dark';
    let prefersLight = false;
    if (!hasExplicit && typeof window.matchMedia === 'function') {
      try {
        const mq = window.matchMedia('(prefers-color-scheme: light)');
        prefersLight = Boolean(mq && mq.matches);
      } catch (_) {}
    }
    const resolved = hasExplicit ? stored : (prefersLight ? 'light' : 'dark');
    try {
      const meta = typeof document.querySelector === 'function'
        ? document.querySelector('meta[name="color-scheme"]')
        : null;
      if (meta) meta.content = hasExplicit ? stored : 'light dark';
    } catch (_) {}
    if (document.documentElement) {
      document.documentElement.setAttribute('data-theme', resolved);
    }
  } catch (_) {}

  try {
    let qSeason = '';
    try {
      const params = new URLSearchParams(window.location.search);
      const rawSeason = params.get('season');
      const rawThemeParam = params.get('theme');
      qSeason = (
        (typeof rawSeason === 'string' && rawSeason.trim()) ||
        (typeof rawThemeParam === 'string' && rawThemeParam.trim()) ||
        ''
      ).toLowerCase();
    } catch (_) {}
    let season = '';
    if (qSeason === 'christmas' || qSeason === 'xmas') {
      season = 'christmas';
    } else if (qSeason === 'default' || qSeason === 'none' || qSeason === 'standard') {
      season = 'none';
    } else {
      const rawSavedSeason = readStorage('sheetquiz_season');
      const savedSeason = typeof rawSavedSeason === 'string' ? rawSavedSeason.trim().toLowerCase() : '';
      if (savedSeason === 'christmas' || savedSeason === 'none') {
        season = savedSeason;
      } else {
        const now = new Date();
        if (now.getMonth() === 11 || (now.getMonth() === 0 && now.getDate() <= 15)) {
          season = 'christmas';
        }
      }
    }
    if (document.documentElement) {
      if (season === 'christmas') {
        document.documentElement.setAttribute('data-season', 'christmas');
      } else {
        document.documentElement.removeAttribute('data-season');
      }
    }
  } catch (_) {}
})();
