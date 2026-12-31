import assert from 'node:assert/strict';
import test from 'node:test';
import { form } from '../src/form.js';

const saved = (keep_free_gib) => form({ keep_free_gib, moves: [] }).keep_free_gib;

test('an emptied keep free field is the default, not 0', () => {
  for (const empty of ['', null, undefined]) assert.equal(saved(empty), 5);
});

test('a typed 0 stays 0', () => {
  assert.equal(saved(0), 0);
  assert.equal(saved(20), 20);
});

test('the command after a run keeps its settings; an emptied time limit is the default', () => {
  const after_run = { enabled: true, command: '/bin/true', limit_minutes: '', also_after_problems: true, also_when_nothing_moved: false };
  assert.deepEqual(form({ after_run, moves: [] }).after_run, { ...after_run, limit_minutes: 240 });
  assert.equal(form({ after_run: { ...after_run, limit_minutes: 600 }, moves: [] }).after_run.limit_minutes, 600);
});
