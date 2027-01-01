(() => {
  function readStorage(key) {
    try {
      return localStorage.getItem(key);
    } catch (_) {
      return null;
    }
  }

  try {
    const stored = readStorage('sheetquiz_theme');
    const meta = document.querySelector('meta[name="color-scheme"]');
    const prefersLight = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches;
    const resolved = stored === 'light' || stored === 'dark' ? stored : (prefersLight ? 'light' : 'dark');
    if (meta) meta.content = stored === 'light' || stored === 'dark' ? stored : 'light dark';
    document.documentElement.setAttribute('data-theme', resolved);
  } catch (_) {}

  try {
    const params = new URLSearchParams(window.location.search);
    const qSeason = (params.get('season') || params.get('theme') || '').toLowerCase();
    let season = '';
    if (qSeason === 'christmas' || qSeason === 'xmas') {
      season = 'christmas';
    } else if (qSeason === 'default' || qSeason === 'none' || qSeason === 'standard') {
      season = 'none';
    } else {
      const savedSeason = readStorage('sheetquiz_season');
      if (savedSeason === 'christmas' || savedSeason === 'none') {
        season = savedSeason;
      } else {
        const now = new Date();
        if (now.getMonth() === 11 || (now.getMonth() === 0 && now.getDate() <= 15)) {
          season = 'christmas';
        }
      }
    }
    if (season === 'christmas') {
      document.documentElement.setAttribute('data-season', 'christmas');
    }
  } catch (_) {}
})();
