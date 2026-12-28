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
