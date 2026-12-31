// An emptied "Keep free" field is not 0: it is the default, shown again. A
// typed 0 stays 0.
export const keepFree = (value) => (value === '' || value === null || value === undefined ? 5 : value);

// The command after a run, as long as none is set up.
export const noCommand = { enabled: false, command: '', limit_minutes: 240, also_after_problems: false, also_when_nothing_moved: false };
// An emptied or zero time limit is the default, shown again.
export const limit = (value) => value || noCommand.limit_minutes;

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
  after_run: { ...settings.after_run, limit_minutes: limit(settings.after_run?.limit_minutes) },
});
