import { OctagonAlert, TriangleAlert } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import type { Alert } from "@/lib/api";
import { cn } from "@/lib/utils";

import { severityTint } from "./AlertTypeBadge";

const view = {
  CRITICAL: { label: "Critical", Icon: OctagonAlert },
  WARN: { label: "Warning", Icon: TriangleAlert },
} satisfies Record<Alert["severity"], unknown>;

/** An alert's severity: a word and an icon, tinted in its colour, never colour alone. */
export function SeverityBadge({ severity, className }: { severity: Alert["severity"]; className?: string }) {
  const { label, Icon } = view[severity];
  return (
    <Badge variant="outline" data-severity={severity} className={cn("gap-1 rounded-md", severityTint[severity], className)}>
      <Icon aria-hidden="true" />
      {label}
    </Badge>
  );
}
