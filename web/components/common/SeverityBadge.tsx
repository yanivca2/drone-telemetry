import { OctagonAlert, TriangleAlert } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import type { Alert } from "@/lib/api";
import { cn } from "@/lib/utils";

const view = {
  CRITICAL: { label: "Critical", Icon: OctagonAlert, className: "text-status-critical" },
  WARN: { label: "Warning", Icon: TriangleAlert, className: "text-status-warning" },
} satisfies Record<Alert["severity"], unknown>;

/** An alert's severity: a label and an icon in its colour, never colour alone. */
export function SeverityBadge({ severity }: { severity: Alert["severity"] }) {
  const { label, Icon, className } = view[severity];
  return (
    <Badge variant="outline" className={cn("gap-1", className)}>
      <Icon aria-hidden="true" />
      <span className="text-foreground">{label}</span>
    </Badge>
  );
}
