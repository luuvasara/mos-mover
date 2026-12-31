<template>
  <v-container class="pa-0">
    <v-alert v-if="error" type="error" class="mb-4" closable @click:close="error = ''">{{ error }}</v-alert>
    <v-alert v-if="message" type="info" class="mb-4" closable @click:close="message = ''">{{ message }}</v-alert>

    <v-card class="mb-4">
      <v-card-title>Mover</v-card-title>
      <v-card-text>
        <p class="mb-2">{{ state }}
          <Help text="From the last run since the server started. Problems are failed files, files without room and files present on both pools. Details are in /var/log/mos-mover.log." /></p>
        <div v-if="command" class="mb-3">
          <p class="mb-1" :class="command.error ? 'text-error' : ''">
            <v-icon :icon="command.running ? 'mdi-timer-sand' : command.error ? 'mdi-alert-circle' : 'mdi-check-circle'" size="18" aria-hidden="true" />
            {{ commandState }}
            <Help text="The command set up under After a run. End code 0 means the program says it succeeded; -1 that it did not start or was ended." /></p>
          <p class="text-caption text-medium-emphasis text-break">{{ command.command }}</p>
          <pre v-if="command.output" class="output" tabindex="0" aria-label="Last lines the command wrote">{{ command.output }}</pre>
        </div>
        <v-btn class="mr-2 mb-2" :loading="busy" :disabled="!settings" @click="plan">Save and show the plan</v-btn>
        <v-btn class="mr-2 mb-2" color="primary" :disabled="!canMove" @click="startRun">Move now</v-btn>
        <v-btn v-if="running" class="mb-2" color="warning" @click="stopRun">Stop</v-btn>
        <p class="text-caption text-medium-emphasis">{{ why }}</p>
        <p v-if="running" class="text-caption text-medium-emphasis">Stop ends the run within seconds. No file is lost:
          a half-made copy is removed and its original stays. A command after the run is ended too.</p>
      </v-card-text>
    </v-card>

    <v-card v-if="result" class="mb-4">
      <v-card-title>Plan</v-card-title>
      <v-card-text>
        <p class="mb-2">{{ result.files }} to move, {{ size(result.bytes) }}. Making this plan moved nothing.</p>
        <v-alert v-for="w in result.warnings || []" :key="w" type="warning" variant="tonal" class="mb-2">{{ w }}</v-alert>
        <template v-for="list in lists" :key="list.title">
          <template v-if="list.rows.length">
            <h4 class="mt-3">{{ list.title }}</h4>
            <p class="text-caption text-medium-emphasis">{{ list.about }}</p>
            <ul class="ml-4" style="overflow-wrap: anywhere">
              <li v-for="row in list.rows" :key="row">{{ row }}</li>
            </ul>
          </template>
        </template>
        <p class="text-caption text-medium-emphasis mt-2">Each list shows 100 entries at most; the count above is complete.</p>
      </v-card-text>
    </v-card>

    <v-card v-if="settings" class="mb-4">
      <v-card-title>What moves</v-card-title>
      <v-card-text>
        <p class="mb-4">Each move takes one folder from a pool to the same folder on another pool. Nothing moves until you
          add a move. A file that already exists on the target is never overwritten.</p>
        <p v-if="!settings.moves.length" class="mb-4 text-medium-emphasis">No move yet. Ex. folder media from pool fast to
          pool slow.</p>
        <v-card v-for="(m, i) in settings.moves" :key="i" variant="outlined" class="mb-4 pa-3">
          <p class="mb-1 font-weight-medium">Move {{ i + 1 }}</p>
          <div class="row">
            <div class="name"><label :for="'f-from-' + i">From pool</label> <Help :text="'The pool that is emptied, usually the fast one where new files arrive.'" /></div>
            <div class="control m">
              <v-select :id="'f-from-' + i" v-model="m.from" :items="poolItems" variant="outlined" density="compact" hide-details :aria-describedby="'f-from-' + i + '-note'" />
              <p :id="'f-from-' + i + '-note'" class="note">Where the files are now, ex. your SSD pool</p>
            </div>
          </div>
          <div class="row">
            <div class="name"><label :for="'f-to-' + i">To pool</label> <Help :text="'The folder keeps its path there. On a mergerfs or NonRAID pool each file goes to the disk the pool\'s create policy would choose, ex. with mspmfs to a disk that already has its folder.'" /></div>
            <div class="control m">
              <v-select :id="'f-to-' + i" v-model="m.to" :items="poolItems" variant="outlined" density="compact" hide-details :aria-describedby="'f-to-' + i + '-note'" />
              <p :id="'f-to-' + i + '-note'" class="note">Where they go, ex. your large disk pool</p>
            </div>
          </div>
          <div class="row">
            <div class="name"><label :for="'f-folder-' + i">Folder</label> <Help :text="'A folder inside the pool, without slashes at the ends. A whole pool cannot be chosen. Do not choose folders of Docker, LXC or virtual machines.'" /></div>
            <div class="control m">
              <v-text-field :id="'f-folder-' + i" v-model.trim="m.folder" variant="outlined" density="compact" hide-details :aria-describedby="'f-folder-' + i + '-note'" />
              <p :id="'f-folder-' + i + '-note'" class="note">ex. media, or media/films</p>
            </div>
          </div>
          <div class="row">
            <div class="name"><label :for="'f-age-' + i">Leave files changed in the last (hours)</label> <Help :text="'Counted from the time the content was last written. A download may keep the old date of its source.'" /></div>
            <div class="control xs">
              <v-text-field :id="'f-age-' + i" v-model.number="m.min_age_hours" type="number" variant="outlined" density="compact" hide-details :aria-describedby="'f-age-' + i + '-note'" />
              <p :id="'f-age-' + i + '-note'" class="note">ex. 72 keeps three days on the source pool. Default 0: any age</p>
            </div>
          </div>
          <div class="row">
            <div class="name"><label :for="'f-start-' + i">Start when the source pool is this full (%)</label> <Help :text="'Keeps files on the fast pool while there is room.'" /></div>
            <div class="control xs">
              <v-text-field :id="'f-start-' + i" v-model.number="m.start_percent" type="number" variant="outlined" density="compact" hide-details :aria-describedby="'f-start-' + i + '-note'" />
              <p :id="'f-start-' + i + '-note'" class="note">ex. 80: nothing moves while the pool is less full. Default 0: move at every run</p>
            </div>
          </div>
          <div class="row">
            <div class="name"><label :for="'f-stop-' + i">Stop when it is down to (%)</label> <Help :text="'Keeps the newest files on the fast pool.'" /></div>
            <div class="control xs">
              <v-text-field :id="'f-stop-' + i" v-model.number="m.stop_percent" type="number" variant="outlined" density="compact" hide-details :aria-describedby="'f-stop-' + i + '-note'" />
              <p :id="'f-stop-' + i + '-note'" class="note">ex. 50 moves the oldest files until the pool is half full. Default 0: move all</p>
            </div>
          </div>
          <div class="row">
            <div class="name"><label :for="'f-not-' + i">Never move (one pattern per line)</label> <Help :text="'Matched against the path inside the pool. A matching folder covers all in it. * and ? do not cross a /.'" /></div>
            <div class="control l">
              <v-textarea :id="'f-not-' + i" v-model="m.excludeText" rows="2" variant="outlined" density="compact" hide-details :aria-describedby="'f-not-' + i + '-note'" />
              <p :id="'f-not-' + i + '-note'" class="note">ex. media/incomplete, because a program still writes there. Default none</p>
            </div>
          </div>
          <v-btn class="mt-2" variant="text" prepend-icon="mdi-delete" @click="settings.moves.splice(i, 1)">Remove move {{ i + 1 }}</v-btn>
        </v-card>
        <v-btn class="mb-4" variant="tonal" prepend-icon="mdi-plus" @click="add">Add a move</v-btn>

        <div class="row">
          <div class="name"><label for="f-free">Keep free on each target disk (GiB)</label> <Help :text="'A file that would leave less free than this is not moved there. File systems work badly when completely full. A pool\'s own minimum free space counts as well.'" /></div>
          <div class="control xs">
            <v-text-field id="f-free" v-model.number="settings.keep_free_gib" type="number" variant="outlined" density="compact" hide-details aria-describedby="f-free-note" />
            <p id="f-free-note" class="note">ex. 20. Default 5, also when left empty; 0 keeps nothing free</p>
          </div>
        </div>
        <div class="row">
          <div class="name"><label for="f-sched">Run on a schedule</label> <Help :text="'A scheduled run refuses to move until the plan of the saved moves has been shown once.'" /></div>
          <div class="control m">
            <v-switch id="f-sched" v-model="settings.schedule.enabled" color="primary" hide-details density="compact" aria-describedby="f-sched-note" />
            <p id="f-sched-note" class="note">Default off: files move only with Move now</p>
          </div>
        </div>
        <div class="row">
          <div class="name"><label for="f-cron">Schedule (cron)</label> <Help :text="'Five fields: minute, hour, day of month, month, weekday; numbers, *, ranges, lists and steps. Files in use are skipped, so a quiet hour moves more.'" /></div>
          <div class="control m">
            <v-text-field id="f-cron" v-model.trim="settings.schedule.cron" variant="outlined" density="compact" hide-details aria-describedby="f-cron-note" />
            <p id="f-cron-note" class="note">ex. 40 3 * * * (the default) is every night at 03:40</p>
          </div>
        </div>
        <div class="row">
          <div class="name"><label for="f-parity">Skip runs during a parity check</label> <Help :text="'Parity is the extra disk from which a failed disk is rebuilt. Moving files while it is checked or rebuilt slows both.'" /></div>
          <div class="control m">
            <v-switch id="f-parity" v-model="settings.skip_during_parity_check" color="primary" hide-details density="compact" aria-describedby="f-parity-note" />
            <p id="f-parity-note" class="note">Default on. Only matters for moves to or from a NonRAID pool</p>
          </div>
        </div>
        <div class="row">
          <div class="name"><label for="f-notify">Notify after a run that moved files</label> <Help :text="'A MOS notification with the number of files moved.'" /></div>
          <div class="control m">
            <v-switch id="f-notify" v-model="settings.notify_moved" color="primary" hide-details density="compact" aria-describedby="f-notify-note" />
            <p id="f-notify-note" class="note">Default off. Problems of scheduled runs and Move now are always notified</p>
          </div>
        </div>

        <h3 class="text-subtitle-1 mt-6">After a run</h3>
        <div class="row">
          <div class="name"><label for="f-after">Run a command after a run</label> <Help :text="'For what has to follow a move, ex. a SnapRAID sync, so that parity covers the files in their new place. The command runs as root, which is why only MOS administrators can save it. No other mover run starts while it runs; work it leaves going in the background, as mos-snapraid does with its sync, is not waited for.'" /></div>
          <div class="control m">
            <v-switch id="f-after" v-model="settings.after_run.enabled" color="primary" hide-details density="compact" aria-describedby="f-after-note" />
            <p id="f-after-note" class="note">Default off. It runs after a run that moved files and had no failed one</p>
          </div>
        </div>
        <template v-if="settings.after_run.enabled">
        <div class="row">
          <div class="name"><label for="f-command">Command</label> <Help :text="'A program with its full path and its arguments. No shell reads it, so quotes, pipes and ; do not work: put such lines into a script and start it with bash, ex. /bin/bash /boot/optional/scripts/after-mover.sh (a file on the boot stick cannot be started by itself). Do not put passwords here; they would be shown with the result.'" /></div>
          <div class="control l">
            <v-text-field id="f-command" v-model.trim="settings.after_run.command" variant="outlined" density="compact" hide-details aria-describedby="f-command-note" />
            <p id="f-command-note" class="note">ex. /usr/local/bin/mos-snapraid slow sync for the pool slow. It only starts the sync and returns at once: MOS notifies how the sync ended</p>
          </div>
        </div>
        <div class="row">
          <div class="name"><label for="f-limit">Time limit (minutes)</label> <Help :text="'A command still running after this long is ended, with everything it started, so that it cannot block later runs.'" /></div>
          <div class="control xs">
            <v-text-field id="f-limit" v-model.number="settings.after_run.limit_minutes" type="number" variant="outlined" density="compact" hide-details aria-describedby="f-limit-note" />
            <p id="f-limit-note" class="note">ex. 600 for a long script. Default 240 (4 hours), at most 2880</p>
          </div>
        </div>
        <div class="row">
          <div class="name"><label for="f-problems">Also after a run with failed files</label> <Help :text="'Failed means a file that could not be moved. A SnapRAID sync after that is usually still safe, but look at the failure first.'" /></div>
          <div class="control m">
            <v-switch id="f-problems" v-model="settings.after_run.also_after_problems" color="primary" hide-details density="compact" aria-describedby="f-problems-note" />
            <p id="f-problems-note" class="note">Default off. A stopped run never starts the command</p>
          </div>
        </div>
        <div class="row">
          <div class="name"><label for="f-empty">Also when nothing moved</label> <Help :text="'Ex. a script that reports each night, whether files moved or not.'" /></div>
          <div class="control m">
            <v-switch id="f-empty" v-model="settings.after_run.also_when_nothing_moved" color="primary" hide-details density="compact" aria-describedby="f-empty-note" />
            <p id="f-empty-note" class="note">Default off</p>
          </div>
        </div>
        </template>
      </v-card-text>
      <v-card-actions>
        <v-btn color="primary" :disabled="busy || !settings" @click="save">Save</v-btn>
        <span class="text-caption text-medium-emphasis ml-2">Saves the moves and the schedule. Moves no file.</span>
      </v-card-actions>
    </v-card>
  </v-container>
</template>

<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue';
import { getSettings, mover, saveSettings } from './api.js';
import { form, keepFree, limit, noCommand } from './form.js';
import Help from './Help.vue';

const settings = ref(null);
const pools = ref([]);
const result = ref(null);
const planOf = ref('');
const error = ref('');
const message = ref('');
const busy = ref(false);
const running = ref(false);
const state = ref('');
const command = ref(null);
let timer;
let left = false;

const poolItems = computed(() => pools.value.map((p) => ({ title: `${p.name} (${p.type}${p.mounted ? '' : ', not mounted'})`, value: p.name })));

const shown = computed(() => Boolean(settings.value) && planOf.value === JSON.stringify(form(settings.value)));
const canMove = computed(() => shown.value && !running.value && settings.value.moves.length > 0);
const why = computed(() => {
  if (running.value) return 'A run is going on.';
  if (canMove.value) return 'Move now runs these moves in the background. It looks again as it starts, so files that became ready since the plan below move too.';
  return 'Move now is off until the plan of what is on this page has been shown, so you see what moves before it does.';
});

const commandState = computed(() => {
  const c = command.value;
  if (c.running) return 'The command after the run is running.';
  if (c.error) return `The command after the run did not succeed, end code ${c.code}: ${c.error}.`;
  return `The command after the run ended with code ${c.code} after ${c.seconds < 10 ? c.seconds.toFixed(1) : Math.round(c.seconds)} s.`;
});

const size = (bytes) => (bytes >= 2 ** 30 ? `${(bytes / 2 ** 30).toFixed(1)} GiB` : `${(bytes / 2 ** 20).toFixed(1)} MiB`);

const notes = (list) => (list || []).map((n) => `${n.path}: ${n.reason}`);
const lists = computed(() => {
  const r = result.value || {};
  return [
    { title: 'To move', about: 'From, and the disk or pool they go to.', rows: (r.items || []).map((i) => `${i.from.path}/${i.rels[0]} to ${i.to.path}`) },
    { title: 'Conflicts', about: 'Present in two places. They stay until you remove one.', rows: notes(r.conflicts) },
    { title: 'No room', about: 'They stay because the target is too full.', rows: notes(r.no_space) },
    { title: 'Stay', about: 'Left where they are, for the reason given.', rows: notes(r.skipped) },
  ];
});

const attempt = async (fn) => {
  error.value = '';
  try {
    await fn();
  } catch (e) {
    error.value = e.message;
  }
};

const refresh = async () => {
  try {
    const s = await mover('status');
    running.value = Boolean(s.running);
    command.value = s.pid ? s.summary.after_run || null : null;
    if (!s.pid) state.value = 'No run since the server started.';
    else {
      const m = s.summary;
      const problems = ['failed', 'conflicts', 'no_space'].reduce((n, k) => n + (m[k]?.length || 0), 0);
      state.value = `${s.running ? 'Running' : 'Last run'}: ${m.moved} of ${m.planned} moved, ${problems >= 20 ? '20 or more' : problems} problems.${m.stop_reason ? ` It was ${m.stop_reason}.` : ''}`;
    }
  } catch (e) {
    state.value = `The state cannot be read: ${e.message}`;
  }
};

const store = async () => {
  settings.value.keep_free_gib = keepFree(settings.value.keep_free_gib);
  settings.value.after_run.limit_minutes = limit(settings.value.after_run.limit_minutes);
  // A shown plan is of what was saved then: saving something else voids it.
  if (planOf.value !== JSON.stringify(form(settings.value))) planOf.value = '';
  await saveSettings(form(settings.value));
  await mover('schedule');
};

// One save at a time: an earlier one must not land after a later one.
const save = () => attempt(async () => {
  busy.value = true;
  try {
    await store();
    message.value = 'Saved.';
  } finally {
    busy.value = false;
  }
});

const plan = () => attempt(async () => {
  busy.value = true;
  result.value = null;
  planOf.value = '';
  try {
    const sent = JSON.stringify(form(settings.value));
    await store();
    result.value = await mover('plan', '--brief');
    planOf.value = sent;
  } finally {
    busy.value = false;
  }
});

const startRun = () => attempt(async () => {
  const answer = await mover('start');
  message.value = answer.skipped ? `Nothing moved: ${answer.skipped}` : 'The run has started.';
  planOf.value = '';
  setTimeout(refresh, 1000);
});

const stopRun = () => attempt(async () => {
  const answer = await mover('stop');
  message.value = answer.stopping ? 'The run has been asked to stop.' : 'No run was going on.';
});

const add = () => settings.value.moves.push({ from: null, to: null, folder: '', min_age_hours: 0, start_percent: 0, stop_percent: 0, excludeText: '' });

onMounted(() => attempt(async () => {
  const s = await getSettings();
  s.moves = (s.moves || []).map((m) => ({ ...m, excludeText: (m.exclude || []).join('\n') }));
  s.schedule ||= { enabled: false, cron: '40 3 * * *' };
  s.keep_free_gib ??= 5;
  s.skip_during_parity_check ??= true;
  s.notify_moved ??= false;
  s.after_run = { ...noCommand, ...s.after_run };
  pools.value = (await mover('pools')).pools;
  settings.value = s;
  await refresh();
  if (!left) timer = setInterval(refresh, 5000);
}));
onUnmounted(() => {
  left = true;
  clearInterval(timer);
});
</script>

<style scoped>
/* Text in a tinted box: the tint, border and icon carry the colour, the words are read like any other. */
:deep(.v-alert--variant-tonal .v-alert__content) { color: rgb(var(--v-theme-on-surface)); }
.output { font-size: 0.75rem; white-space: pre-wrap; overflow-wrap: anywhere; max-height: 12rem; overflow: auto; padding: 8px; border: 1px solid color-mix(in srgb, rgb(var(--v-theme-on-surface)) 20%, transparent); border-radius: 4px; }
/* One setting a line: name left, field right, the explanation under the field. */
.row {
  display: grid;
  grid-template-columns: minmax(0, 19rem) minmax(0, 1fr);
  gap: 4px 24px;
  max-width: 62rem;
  margin: 0;
  padding: 10px 0;
  border-bottom: 1px solid color-mix(in srgb, rgb(var(--v-theme-on-surface)) 14%, rgb(var(--v-theme-surface)));
}
.name { font-size: 0.875rem; font-weight: 500; line-height: 1.35; padding-top: 7px; overflow-wrap: anywhere; }
.control { min-width: 0; }
/* the field is as wide as its content needs; the note under it may be wider */
.control.xs > .v-input { max-width: 9rem; }
.control.m > .v-input { max-width: 26rem; }
.control.l > .v-input { max-width: 36rem; }
.note {
  font-size: 0.8125rem;
  line-height: 1.45;
  margin-top: 4px;
  max-width: 36rem;
  overflow-wrap: anywhere;
  color: color-mix(in srgb, rgb(var(--v-theme-on-surface)) 74%, rgb(var(--v-theme-surface)));
}
@media (max-width: 960px) {
  .row { grid-template-columns: minmax(0, 1fr); gap: 2px; }
  .name { padding-top: 0; }
}
</style>
