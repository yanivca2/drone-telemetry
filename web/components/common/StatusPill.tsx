import { CircleCheck, CircleHelp, CircleOff } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import type { DroneState } from "@/lib/api";
import { cn } from "@/lib/utils";

type Presence = DroneState["status"];

const view = {
  ONLINE: { label: "Online", Icon: CircleCheck, className: "text-status-nominal" },
  OFFLINE: { label: "Offline", Icon: CircleOff, className: "text-status-offline" },
  UNKNOWN: { label: "Unknown", Icon: CircleHelp, className: "text-muted-foreground" },
} satisfies Record<Presence, unknown>;

/** A drone's presence: a label and an icon in its status colour, never colour alone. */
export function StatusPill({ status }: { status: Presence }) {
  const { label, Icon, className } = view[status];
  return (
    <Badge variant="outline" className={cn("gap-1", className)}>
      <Icon aria-hidden="true" />
      <span className="text-foreground">{label}</span>
    </Badge>
  );
}
