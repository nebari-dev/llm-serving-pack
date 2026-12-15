import { CreateKeyDialog } from "@/components/CreateKeyDialog";
import { ErrorBanner } from "@/components/ErrorBanner";
import { KeyCreatedDialog } from "@/components/KeyCreatedDialog";
import { KeysCard } from "@/components/KeysCard";
import { LimitCard } from "@/components/LimitCard";
import { RenameKeyDialog } from "@/components/RenameKeyDialog";
import { RevokeKeyDialog } from "@/components/RevokeKeyDialog";
import { useAccess } from "@/hooks/useAccess";

/** The signed-in person's API keys and, with limits on, their limit. */
export function KeysPage() {
  // With limits off the limits API answers 404, so do not mount the card (it
  // would still request /api/limits/me and show an error on any non-404
  // failure).
  const { limits } = useAccess();

  return (
    <>
      <div className="flex w-full flex-col gap-6 px-10 py-8">
        <header className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl tracking-tight">API keys</h1>
          <p className="text-muted-foreground text-sm">
            View and manage your API keys. Do not share your API keys with others or expose them in
            the browser or shared repositories.
          </p>
        </header>

        <ErrorBanner />

        {limits && <LimitCard className="pt-4" />}

        <KeysCard className="pt-4" />
      </div>

      <CreateKeyDialog />
      <KeyCreatedDialog />
      <RevokeKeyDialog />
      <RenameKeyDialog />
    </>
  );
}
