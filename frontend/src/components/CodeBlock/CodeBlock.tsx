import { Check, Copy } from "lucide-react";
import { useEffect, useState } from "react";

import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

/** Copies text to the clipboard and reports it for two seconds. */
export function useCopy() {
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (!copied) {
      return;
    }
    const timer = setTimeout(() => setCopied(false), 2000);
    return () => clearTimeout(timer);
  }, [copied]);

  async function copy(text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
    } catch {
      // The clipboard is unavailable outside a secure context; the text stays
      // selectable so it can be copied by hand.
    }
  }

  return { copied, copy };
}

/** Preformatted code with a copy button. `label` names it for screen readers. */
export function CodeBlock({
  code,
  label,
  className,
}: {
  code: string;
  label: string;
  className?: string;
}) {
  const { copied, copy } = useCopy();

  return (
    <figure
      aria-label={label}
      className={cn("relative m-0 rounded-md border border-border bg-muted", className)}
    >
      <pre className="overflow-x-auto p-4 pr-24 font-mono text-foreground text-xs leading-5">
        <code>{code}</code>
      </pre>
      <Button
        type="button"
        variant="secondary"
        size="sm"
        className="absolute top-2 right-2"
        aria-label={copied ? `Copied ${label}` : `Copy ${label}`}
        onClick={() => copy(code)}
      >
        {copied ? <Check className="size-4" /> : <Copy className="size-4" />}
        {copied ? "Copied" : "Copy"}
      </Button>
    </figure>
  );
}
