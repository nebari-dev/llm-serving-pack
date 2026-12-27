import { useEffect, useState } from "react";

/** Below Tailwind's `lg`, an open sidebar leaves the page too little room. */
const NARROW_QUERY = "(max-width: 1023px)";

/**
 * Whether the left nav is collapsed to its icons. It collapses when the window
 * gets narrow and returns to how the person left it when the window is wide
 * again. The collapse button works at either size.
 */
export function useSidebarCollapsed(): [boolean, (collapsed: boolean) => void] {
  const [narrow, setNarrow] = useState(() => window.matchMedia(NARROW_QUERY).matches);
  const [wideCollapsed, setWideCollapsed] = useState(false);
  const [narrowCollapsed, setNarrowCollapsed] = useState(true);

  useEffect(() => {
    const query = window.matchMedia(NARROW_QUERY);
    const onChange = (event: MediaQueryListEvent) => {
      setNarrow(event.matches);
      // Opening it on a narrow window lasts until the window is wide again.
      setNarrowCollapsed(true);
    };
    query.addEventListener("change", onChange);
    return () => query.removeEventListener("change", onChange);
  }, []);

  return narrow ? [narrowCollapsed, setNarrowCollapsed] : [wideCollapsed, setWideCollapsed];
}
