import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, resolve } from 'node:path';
import {
  createRate,
  addSample,
  addWork,
  jobWork,
  remainingMs,
  formatRemaining,
} from '../static/js/lib/speed.js';

const here = dirname(fileURLToPath(import.meta.url));
const vectorsPath = resolve(here, '../../../internal/progress/testdata/eta_vectors.json');
const vectorFile = JSON.parse(readFileSync(vectorsPath, 'utf8'));

function expandVectorItems(groups) {
  if (!Array.isArray(groups) || groups.length === 0) return [];
  const out = [];
  let index = 1;
  for (const g of groups) {
    for (let i = 0; i < g.count; i++) {
      out.push({
        index: index++,
        status: g.status,
        progress: {
          resolved: Boolean(g.resolved),
          download: g.download || 0,
          decrypt: g.decrypt || 0,
          remuxed: Boolean(g.remuxed),
          verified: Boolean(g.verified),
          tagged: Boolean(g.tagged),
          saved: Boolean(g.saved),
        },
      });
    }
  }
  return out;
}

for (const vec of vectorFile.vectors) {
  test(`shared ETA vector: ${vec.name}`, () => {
    const rate = createRate();
    for (let i = 0; i < vec.steps.length; i++) {
      const step = vec.steps[i];
      if (!step.skip_add) {
        const items = expandVectorItems(step.item_groups);
        const work = items.length > 0 ? jobWork(step.job, items) : jobWork(step.job);
        addWork(rate, step.at_ms, work);
      }
      const evalAt = typeof step.eval_at_ms === 'number' ? step.eval_at_ms : step.at_ms;
      const got = remainingMs(rate, evalAt);
      assert.ok(
        Math.abs(got - step.expect_ms) <= 2.0,
        `${vec.name} step ${i} (at=${step.at_ms}ms eval=${evalAt}ms): got ${got.toFixed(1)}ms, want ${step.expect_ms}ms (±2ms)`,
      );
    }
  });
}

test('scalar addSample preserves retry reset and sub-500ms coalescing base anchor', () => {
  const rate = createRate();
  addSample(rate, 0, 0.2);
  addSample(rate, 200, 0.204);
  addSample(rate, 400, 0.208);
  addSample(rate, 10000, 0.4);
  assert.ok(Math.abs(remainingMs(rate, 10000) - 30000) <= 2.0);
  assert.equal(formatRemaining(remainingMs(rate, 10000)), '~30 s');
  addSample(rate, 11000, 0.1); // retry went back
  assert.equal(remainingMs(rate, 11000), 0);
});
