import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";

// Theme status tokens, as ModelStatusBadge uses.
const toneClass: Record<string, string> = {
  True: "bg-success text-success-foreground",
  False: "bg-destructive text-destructive-foreground",
  Unknown: "bg-warning text-warning-foreground",
};

const neutral = "bg-secondary text-secondary-foreground";

/**
 * A condition's status (True, False or Unknown) as a colored chip. With `off`,
 * for an endpoint the spec switched off, it reads "Off" in a neutral tone
 * instead of a red "False".
 */
export function ConditionStatusBadge({
  status,
  off = false,
  className,
}: {
  status: string;
  off?: boolean;
  className?: string;
}) {
  if (off) {
    return <Badge className={cn(neutral, className)}>Off</Badge>;
  }
  return <Badge className={cn(toneClass[status] ?? neutral, className)}>{status || "Unset"}</Badge>;
}
