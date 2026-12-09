"use client";

import { LoaderCircle, RefreshCw, Wifi, WifiOff } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { type ConnectionState, useConnectionState } from "@/lib/connection";
import { cn } from "@/lib/utils";

const view = {
  idle: { label: "Not live", Icon: WifiOff, className: "text-muted-foreground" },
  connecting: { label: "Connecting…", Icon: LoaderCircle, className: "text-muted-foreground" },
  live: { label: "Live", Icon: Wifi, className: "text-status-nominal" },
  reconnecting: { label: "Reconnecting…", Icon: RefreshCw, className: "text-status-warning" },
} satisfies Record<ConnectionState, unknown>;

/** The live socket's state, with a label and an icon so it never relies on colour alone. */
export function ConnectionBadge() {
  const { label, Icon, className } = view[useConnectionState()];
  return (
    <Badge role="status" aria-label="Connection" variant="outline" className={cn("gap-1.5", className)}>
      <Icon aria-hidden="true" />
      <span className="text-foreground">{label}</span>
    </Badge>
  );
}
