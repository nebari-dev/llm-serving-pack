import { getAppConfig } from "@/app/config";
import { useCurrentUser } from "@/hooks/useCurrentUser";
import { inAnyGroup } from "@/lib/groups";

/**
 * Which optional parts of the app this person is offered. It decides what the
 * nav shows and which routes exist; the servers still decide who may read.
 *
 * - limits: the install has limits on (the chart writes limitsAdminGroups
 *   only then).
 * - limitsAdmin: limits are on and the person is in a limits admin group.
 * - modelsAdmin: the key manager says this person is an admin (GET /api/me
 *   `admin`), so its admin routes, such as model health, answer them.
 * - myUsage: the key manager serves the person's own spend (config.json
 *   `myUsage`), so My usage and spend per key are offered.
 * - usage: the install has the usage API, and the person is in one of its
 *   groups when it names any.
 * - ready: false while the person's groups are still loading, when a page
 *   that depends on them may yet be offered.
 */
export function useAccess(): {
  limits: boolean;
  limitsAdmin: boolean;
  modelsAdmin: boolean;
  myUsage: boolean;
  usage: boolean;
  ready: boolean;
} {
  const { data: me, isPending } = useCurrentUser();
  const config = getAppConfig();
  const groups = me?.groups ?? [];

  const limitsAdminGroups = config?.limitsAdminGroups;
  const usageGroups = config?.usage?.groups ?? [];

  return {
    limits: limitsAdminGroups !== undefined,
    limitsAdmin: limitsAdminGroups !== undefined && inAnyGroup(groups, limitsAdminGroups),
    modelsAdmin: me?.admin === true,
    myUsage: config?.myUsage === true,
    usage:
      config?.usage !== undefined && (usageGroups.length === 0 || inAnyGroup(groups, usageGroups)),
    ready: !isPending,
  };
}
