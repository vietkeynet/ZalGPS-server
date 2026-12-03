// SPDX-License-Identifier: Apache-2.0
import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';

const origin = 'http://127.0.0.1:18765';
async function isolated(page: Page) {
 const external: string[] = [];
 const errors: string[] = [];
 page.on('pageerror', err => errors.push(err.message));
 await page.route('**/*', route => {
  if (new URL(route.request().url()).origin === origin) return route.continue();
  external.push(route.request().url());
  return route.abort();
 });
 await page.goto('/');
 await expect(page.getByRole('heading', { name: 'Tổng quan đội xe' })).toBeVisible();
 await expect(page.getByText('DỮ LIỆU MÔ PHỎNG', { exact: true })).toBeVisible();
 return () => { expect(external, 'mock must not fetch external data').toEqual([]); expect(errors, 'browser errors').toEqual([]); };
}

test('desktop pagination, filters and tenant switch reset cursor', async ({ page }, info) => {
 await page.setViewportSize({ width: 1440, height: 900 });
 const verify = await isolated(page);
 const table = page.getByRole('table');
 const next = page.getByRole('button', { name: 'Trang sau' });
 const prev = page.getByRole('button', { name: 'Trang trước' });
 await expect(table.getByRole('cell', {name:'asset-001',exact:true})).toBeVisible();
 await expect(prev).toBeDisabled();
 await next.click();
 await expect(table.getByRole('cell',{name:'asset-002',exact:true})).toBeVisible();
 await expect(next).toBeDisabled();
 await prev.click();
 await expect(table.getByRole('cell',{name:'asset-001',exact:true})).toBeVisible();
 await next.click();
 await page.getByRole('combobox',{name:'Không gian mẫu',exact:true}).selectOption('tenant-b');
 await expect(prev).toBeDisabled();
 await expect(table.getByRole('cell',{name:'asset-001',exact:true})).toBeVisible();
 await expect(table.getByRole('cell',{name:'Không hoạt động',exact:true})).toBeVisible();
 await expect(table.getByRole('cell',{name:'asset-002',exact:true})).toHaveCount(0);
 await next.click();
 await expect(table.getByRole('cell',{name:'asset-003',exact:true})).toBeVisible();
 await page.getByRole('combobox',{name:'Trạng thái',exact:true}).selectOption('active');
 await expect(prev).toBeDisabled();
 await expect(next).toBeDisabled();
 await expect(table.getByRole('cell',{name:'asset-003',exact:true})).toBeVisible();
 await page.getByRole('combobox',{name:'Trạng thái',exact:true}).selectOption('not-present');
 await expect(table.getByText('Không có phương tiện phù hợp.')).toBeVisible();
 await page.getByRole('combobox',{name:'Trạng thái',exact:true}).selectOption('');
 await page.getByRole('combobox',{name:'Số dòng',exact:true}).selectOption('50');
 await expect(table.locator('tbody tr')).toHaveCount(2);
 await expect(next).toBeDisabled();
 await page.screenshot({path:info.outputPath('dashboard-desktop.png'),fullPage:true});
 verify();
});

test('mobile layout, accessible controls and keyboard navigation', async ({page},info) => {
 await page.setViewportSize({width:390,height:844});
 const verify=await isolated(page);
 expect(await page.evaluate(()=>document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
 const tenant=page.getByRole('combobox',{name:'Không gian mẫu',exact:true});
 await tenant.focus();
 await expect(tenant).toBeFocused();
 await page.keyboard.press('ArrowDown');
 await expect(tenant).toHaveValue('tenant-b');
 await expect(page.getByRole('table').getByRole('cell',{name:'Không hoạt động',exact:true})).toBeVisible();
 await page.getByRole('button',{name:'Trang sau'}).focus();
 await page.keyboard.press('Enter');
 await expect(page.getByRole('table').getByRole('cell',{name:'asset-003',exact:true})).toBeVisible();
 await expect(page.getByRole('status')).toContainText('trang 2');
 await page.screenshot({path:info.outputPath('dashboard-mobile.png'),fullPage:true});
 verify();
});
