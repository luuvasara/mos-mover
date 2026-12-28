// An emptied "Keep free" field is not 0: it is the default, shown again. A
// typed 0 stays 0.
export const keepFree = (value) => (value === '' || value === null || value === undefined ? 5 : value);

// The settings as they are saved, from what is on the page.
export const form = (settings) => ({
  ...settings,
  moves: settings.moves.map(({ excludeText, ...m }) => ({
    ...m,
    min_age_hours: m.min_age_hours || 0,
    start_percent: m.start_percent || 0,
    stop_percent: m.stop_percent || 0,
    exclude: excludeText.split('\n').map((l) => l.trim()).filter(Boolean),
  })),
  keep_free_gib: keepFree(settings.keep_free_gib),
});
