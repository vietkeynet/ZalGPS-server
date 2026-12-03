import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';
export const metadata: Metadata = {title:'ZalGPS Manager | Bản mẫu',description:'Giao diện quản lý phương tiện, dữ liệu giả lập',robots:{index:false,follow:false}};
export default function RootLayout({children}:{children:ReactNode}) {
 return <html lang="vi"><body>{children}</body></html>;
}
