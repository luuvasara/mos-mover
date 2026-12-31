<template>
  <v-container class="pa-0">
    <v-alert v-if="error" type="error" class="mb-4" closable @click:close="error = ''">{{ error }}</v-alert>
    <v-alert v-if="message" type="info" class="mb-4" closable @click:close="message = ''">{{ message }}</v-alert>

    <v-card class="mb-4">
      <v-card-title>Mover</v-card-title>
      <v-card-text>
        <p class="mb-2">{{ state }}
          <Help text="From the last run since the server started. Problems are failed files, files without room and files present on both pools. Details are in /var/log/mos-mover.log." /></p>
        <v-btn class="mr-2 mb-2" :loading="busy" :disabled="!settings" @click="plan">Save and show the plan</v-btn>
        <v-btn class="mr-2 mb-2" color="primary" :disabled="!canMove" @click="startRun">Move now</v-btn>
        <v-btn v-if="running" class="mb-2" color="warning" @click="stopRun">Stop</v-btn>
        <p class="text-caption text-medium-emphasis">{{ why }}</p>
        <p v-if="running" class="text-caption text-medium-emphasis">Stop ends the run within seconds. No file is lost:
          a half-made copy is removed and its original stays.</p>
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
          <p class="mb-3">Move {{ i + 1 }}</p>
          <v-select class="mb-3" v-model="m.from" :items="poolItems" label="From pool" persistent-hint
            hint="Where the files are now, ex. your SSD pool">
            <template #append><Help text="The pool that is emptied, usually the fast one where new files arrive." /></template>
          </v-select>
          <v-select class="mb-3" v-model="m.to" :items="poolItems" label="To pool" persistent-hint
            hint="Where they go, ex. your large disk pool">
            <template #append><Help text="The folder keeps its path there. On a mergerfs or NonRAID pool each file goes to the disk with most free space." /></template>
          </v-select>
          <v-text-field class="mb-3" v-model.trim="m.folder" label="Folder" persistent-hint hint="ex. media, or media/films">
            <template #append><Help text="A folder inside the pool, without slashes at the ends. A whole pool cannot be chosen. Do not choose folders of Docker, LXC or virtual machines." /></template>
          </v-text-field>
          <v-text-field class="mb-3" v-model.number="m.min_age_hours" type="number" label="Leave files changed in the last (hours)"
            persistent-hint hint="ex. 72 keeps three days on the source pool. Default 0: any age">
            <template #append><Help text="Counted from the time the content was last written. A download may keep the old date of its source." /></template>
          </v-text-field>
          <v-text-field class="mb-3" v-model.number="m.start_percent" type="number" label="Start when the source pool is this full (%)"
            persistent-hint hint="ex. 80: nothing moves while the pool is less full. Default 0: move at every run">
            <template #append><Help text="Keeps files on the fast pool while there is room." /></template>
          </v-text-field>
          <v-text-field class="mb-3" v-model.number="m.stop_percent" type="number" label="Stop when it is down to (%)"
            persistent-hint hint="ex. 50 moves the oldest files until the pool is half full. Default 0: move all">
            <template #append><Help text="Keeps the newest files on the fast pool." /></template>
          </v-text-field>
          <v-textarea class="mb-3" v-model="m.excludeText" rows="2" label="Never move (one pattern per line)" persistent-hint
            hint="ex. media/incomplete, because a program still writes there. Default none">
            <template #append><Help text="Matched against the path inside the pool. A matching folder covers all in it. * and ? do not cross a /." /></template>
          </v-textarea>
          <v-btn variant="text" @click="settings.moves.splice(i, 1)">Remove move {{ i + 1 }}</v-btn>
        </v-card>
        <v-btn class="mb-4" variant="tonal" @click="add">Add a move</v-btn>

        <v-text-field class="mb-3" v-model.number="settings.keep_free_gib" type="number" label="Keep free on each target disk (GiB)"
          persistent-hint hint="ex. 20. Default 5, also when left empty; 0 keeps nothing free">
          <template #append><Help text="A file that would leave less free than this is not moved there. File systems work badly when completely full." /></template>
        </v-text-field>
        <v-switch class="mb-3" v-model="settings.schedule.enabled" label="Run on a schedule" color="primary" persistent-hint
          hint="Default off: files move only with Move now">
          <template #append><Help text="A scheduled run refuses to move until the plan of the saved moves has been shown once." /></template>
        </v-switch>
        <v-text-field class="mb-3" v-model.trim="settings.schedule.cron" label="Schedule (cron)" persistent-hint
          hint="ex. 40 3 * * * (the default) is every night at 03:40">
          <template #append><Help text="Five fields: minute, hour, day of month, month, weekday; numbers, *, ranges, lists and steps. Files in use are skipped, so a quiet hour moves more." /></template>
        </v-text-field>
        <v-switch class="mb-3" v-model="settings.skip_during_parity_check" label="Skip runs during a parity check" color="primary"
          persistent-hint hint="Default on. Only matters for moves to or from a NonRAID pool">
          <template #append><Help text="Parity is the extra disk from which a failed disk is rebuilt. Moving files while it is checked or rebuilt slows both." /></template>
        </v-switch>
        <v-switch class="mb-3" v-model="settings.notify_moved" label="Notify after a run that moved files" color="primary"
          persistent-hint hint="Default off. Problems of scheduled runs and Move now are always notified">
          <template #append><Help text="A MOS notification with the number of files moved." /></template>
        </v-switch>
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
import { form, keepFree } from './form.js';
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
</style>
