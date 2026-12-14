import { LimitsAdmin } from "@/components/LimitsAdmin";

/** Admin > Limits: the default, group and personal spend limits. */
export function LimitsPage() {
  return (
    <div className="flex w-full flex-col gap-6 px-10 py-8">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl tracking-tight">Limits</h1>
        <p className="text-muted-foreground text-sm">
          How much each person may spend in a month: a default for everyone, and limits for a group
          or one person that replace it.
        </p>
      </header>

      <LimitsAdmin />
    </div>
  );
}
