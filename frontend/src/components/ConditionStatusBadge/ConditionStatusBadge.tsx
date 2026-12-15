import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";

// Theme status tokens, as ModelStatusBadge uses.
const toneClass: Record<string, string> = {
  True: "bg-success text-success-foreground",
  False: "bg-destructive text-destructive-foreground",
  Unknown: "bg-warning text-warning-foreground",
};

/** A condition's status (True, False or Unknown) as a colored chip. */
export function ConditionStatusBadge({
  status,
  className,
}: {
  status: string;
  className?: string;
}) {
  return (
    <Badge className={cn(toneClass[status] ?? "bg-secondary text-secondary-foreground", className)}>
      {status || "Unset"}
    </Badge>
  );
}
