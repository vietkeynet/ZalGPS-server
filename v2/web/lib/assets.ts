// SPDX-License-Identifier: Apache-2.0
// Synthetic fixture adapter. UI-selected tenants are not authenticated scopes.
// Never import this as a real server authorization or persistence adapter.
export type Asset = Readonly<{ id: string; status: string }>;
export type AssetPage = { items: Asset[]; nextCursor: string | null };
export type AssetQuery = { tenant: string; status?: string; limit?: number; cursor?: string };
export const demoTenants = [
  { id: 'tenant-a', label: 'Đội xe mẫu A' },
  { id: 'tenant-b', label: 'Đội xe mẫu B' },
] as const;
const fixtures: Readonly<Record<string, readonly Asset[]>> = Object.freeze({
  'tenant-a': [{ id: 'asset-001', status: 'active' }, { id: 'asset-002', status: 'inactive' }],
  'tenant-b': [{ id: 'asset-001', status: 'inactive' }, { id: 'asset-003', status: 'active' }],
});
const encoder = new TextEncoder();
const fail = (): never => { throw new Error('Invalid mock asset query'); };
function rows(tenant: string, status?: string): Asset[] {
  if (!Object.hasOwn(fixtures, tenant)) return fail();
  return fixtures[tenant].filter(row => status === undefined || row.status === status).sort((a,b) => a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
}
// Fixed synthetic handles; this map is not secret, signed, or access control.
// The sole continuation matches the reviewed Go contract fixture.
export function listMockAssets({ tenant, status, limit = 50, cursor }: AssetQuery): AssetPage {
  if (!Number.isInteger(limit) || limit < 1 || limit > 100) return fail();
  if (status !== undefined && (status.length === 0 || encoder.encode(status).length > 64 || status.trim() !== status || /[\u0000\r\n\t]/.test(status))) return fail();
  const matched = rows(tenant, status);
  const next = tenant === 'tenant-a' ? 'cursor-page-2' : 'cursor-b-page-2';
  let offset = 0;
  if (cursor !== undefined) {
    if (cursor !== next || status !== undefined || limit !== 1 || matched.length !== 2) return fail();
    offset = 1;
  }
  const end = Math.min(offset + limit, matched.length);
  return { items: matched.slice(offset,end).map(row => ({...row})), nextCursor: end < matched.length ? next : null };
}
