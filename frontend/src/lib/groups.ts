// The servers compare groups after normalising both sides in the install's
// group form. The app does not know the form, so it matches if the names are
// equal as written or equal in path form (/org/team: empty segments dropped,
// one leading slash), which covers both forms; the server still decides.
function asPath(group: string): string {
  const segs = group
    .trim()
    .split("/")
    .filter((s) => s !== "");
  return segs.length === 0 ? "" : `/${segs.join("/")}`;
}

export function sameGroup(a: string, b: string): boolean {
  return a.trim() === b.trim() || (asPath(a) !== "" && asPath(a) === asPath(b));
}

/** Whether `have` holds one of `want`. */
export function inAnyGroup(have: string[], want: string[]): boolean {
  return have.some((h) => want.some((w) => sameGroup(h, w)));
}
