import { Component, type ReactNode } from "react";

import { Button } from "@/components/ui/button";

/**
 * Shown in place of a usage page when its data could not be loaded: the usage
 * API is down, or it refused this person. The rest of the app keeps working.
 * "Try again" calls `onRetry`, then renders the children again.
 */
export class UsageBoundary extends Component<
  { children: ReactNode; onRetry: () => void },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null };

  static getDerivedStateFromError(error: Error) {
    return { error };
  }

  retry = () => {
    this.props.onRetry();
    this.setState({ error: null });
  };

  render() {
    const { error } = this.state;
    if (!error) {
      return this.props.children;
    }
    return (
      <div className="flex w-full flex-col gap-3 px-10 py-8" role="alert">
        <h1 className="font-semibold text-2xl tracking-tight">Usage is unavailable</h1>
        <p className="text-muted-foreground text-sm">
          The usage pages could not load their data: {error.message}
        </p>
        <div>
          <Button variant="outline" onClick={this.retry}>
            Try again
          </Button>
        </div>
      </div>
    );
  }
}
