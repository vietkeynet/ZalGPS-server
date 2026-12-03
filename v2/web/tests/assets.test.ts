// SPDX-License-Identifier: Apache-2.0
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { listMockAssets } from '../lib/assets.ts';
const fixtures = JSON.parse(readFileSync(new URL('../../contracts/api/v1/fixtures.json', import.meta.url),'utf8'));
test('matches reviewed API fixtures', () => {
  assert.deepEqual(listMockAssets({tenant:'tenant-a',limit:1}), fixtures.page);
  assert.deepEqual(listMockAssets({tenant:'tenant-a',limit:1,cursor:'cursor-page-2'}), fixtures.finalPage);
  assert.deepEqual(listMockAssets({tenant:'tenant-a',status:'active'}), fixtures.filtered);
  assert.deepEqual(listMockAssets({tenant:'tenant-a',status:'not-present'}), fixtures.empty);
});
test('mock rejects unknown and mismatched cursor scope', () => {
  for (const q of [{tenant:'tenant-b',limit:1,cursor:'cursor-page-2'},{tenant:'tenant-a',limit:2,cursor:'cursor-page-2'},{tenant:'tenant-a',limit:1,status:'active',cursor:'cursor-page-2'},{tenant:'tenant-a',limit:1,cursor:'unknown'},{tenant:'unknown'},{tenant:'__proto__'}]) assert.throws(()=>listMockAssets(q));
  assert.deepEqual(listMockAssets({tenant:'tenant-b',status:'active'}),{items:[{id:'asset-003',status:'active'}],nextCursor:null});
});
test('bounds and defensive copies', () => {
  for (const limit of [0,101,1.1,Infinity,NaN]) assert.throws(()=>listMockAssets({tenant:'tenant-a',limit}));
  for (const status of ['', ' active', '\u0000', 'đ'.repeat(33)]) assert.throws(()=>listMockAssets({tenant:'tenant-a',status}));
  const p=listMockAssets({tenant:'tenant-a'});p.items.pop();assert.equal(listMockAssets({tenant:'tenant-a'}).items.length,2);
});
