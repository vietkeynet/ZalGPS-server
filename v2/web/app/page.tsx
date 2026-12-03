'use client';
import { useState } from 'react';
import { demoTenants, listMockAssets } from '../lib/assets.ts';

export default function Dashboard() {
 const [tenant,setTenant]=useState<string>('tenant-a');
 const [status,setStatus]=useState('');
 const [limit,setLimit]=useState(1);
 const [cursor,setCursor]=useState<string|undefined>();
 const all=listMockAssets({tenant});
 const page=listMockAssets({tenant,status:status||undefined,limit,cursor});
 const active=all.items.filter(row=>row.status==='active').length;
 const inactive=all.items.filter(row=>row.status==='inactive').length;
 return <div className="shell">
  <aside className="sidebar"><div className="brand"><span className="mark">Z</span><div>ZalGPS <small>MANAGER / V2</small></div></div><p className="navLabel">QUẢN LÝ ĐỘI XE</p><nav aria-label="Điều hướng"><a href="#overview">Tổng quan</a><a href="#assets">Phương tiện</a></nav><div className="sidebarNote">Bản mẫu nội bộ<br/>Không kết nối GPS thật</div></aside>
  <main id="overview"><header className="topbar"><span>Quản lý / Đội xe</span><span className="mockTag">DỮ LIỆU MÔ PHỎNG</span></header><div className="content"><div className="hero"><div><p className="eyebrow">ZALGPS WEB MANAGER</p><h1>Tổng quan đội xe</h1><p className="muted">Theo dõi danh mục phương tiện và trạng thái trong phạm vi mẫu.</p></div><label><span id="tenant-label">Không gian mẫu</span><select aria-labelledby="tenant-label" value={tenant} onChange={e=>{setTenant(e.target.value);setCursor(undefined);}}>{demoTenants.map(t=><option key={t.id} value={t.id}>{t.label}</option>)}</select></label></div>
  <section className="stats" aria-label="Thống kê mẫu">{[['Tổng phương tiện',all.items.length],['Hoạt động',active],['Không hoạt động',inactive]].map(([label,value])=><article key={label}><p>{label}</p><strong>{value}</strong><small>Dữ liệu giả lập</small></article>)}</section>
  <section id="assets" className="panel"><div className="panelHead"><div><h2>Danh sách phương tiện</h2><p className="muted">Lọc và phân trang theo hợp đồng API V2.</p></div><div className="filters"><label><span id="status-label">Trạng thái</span><select aria-labelledby="status-label" value={status} onChange={e=>{setStatus(e.target.value);setCursor(undefined);}}><option value="">Tất cả</option><option value="active">Hoạt động</option><option value="inactive">Không hoạt động</option><option value="not-present">Không có kết quả</option></select></label><label><span id="limit-label">Số dòng</span><select aria-labelledby="limit-label" value={limit} onChange={e=>{setLimit(Number(e.target.value));setCursor(undefined);}}><option value={1}>1</option><option value={10}>10</option><option value={50}>50</option><option value={100}>100</option></select></label></div></div>
  <div className="tableWrap"><table><thead><tr><th scope="col">Mã phương tiện</th><th scope="col">Trạng thái</th></tr></thead><tbody>{page.items.length===0?<tr><td colSpan={2}>Không có phương tiện phù hợp.</td></tr>:page.items.map(row=><tr key={row.id}><td>{row.id}</td><td><span className={row.status==='active'?'status active':'status'}>{row.status==='active'?'Hoạt động':'Không hoạt động'}</span></td></tr>)}</tbody></table></div>
  <footer className="pagination"><span role="status">{page.items.length} bản ghi trên trang {cursor?2:1}</span><div><button disabled={!cursor} onClick={()=>setCursor(undefined)}>Trang trước</button><button disabled={!page.nextCursor} onClick={()=>setCursor(page.nextCursor??undefined)}>Trang sau</button></div></footer></section><p className="notice">Bản mẫu giao diện. Chọn đội xe ở đây không phải xác thực hay phân quyền. Chưa có API thật, bản đồ, vị trí GPS hoặc điều khiển thiết bị.</p></div></main>
 </div>;
}
