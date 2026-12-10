import type { Metadata } from "next";
import { Geist, Geist_Mono } from "next/font/google";

import { AppShell } from "@/components/shell/AppShell";
import { Providers } from "@/components/shell/Providers";

import "./globals.css";

const geistSans = Geist({
  variable: "--font-geist-sans",
  subsets: ["latin"],
});

const geistMono = Geist_Mono({
  variable: "--font-geist-mono",
  subsets: ["latin"],
});

export const metadata: Metadata = {
  // Each page names itself before the product: "drn-0007 · Drone Fleet".
  title: { default: "Fleet Dashboard · Drone Fleet", template: "%s · Drone Fleet" },
  description: "Live telemetry and logs from the drone fleet",
};

export default function RootLayout({ children }: LayoutProps<"/">) {
  return (
    // The theme class is set before hydration from the stored choice, so the
    // server's markup can differ from the browser's here.
    <html
      lang="en"
      suppressHydrationWarning
      className={`${geistSans.variable} ${geistMono.variable} h-full antialiased`}
    >
      <body className="min-h-full flex flex-col">
        <Providers>
          <AppShell>{children}</AppShell>
        </Providers>
      </body>
    </html>
  );
}
