import { apiFetch } from "../../lib/api";

export type ChannelTidy = { heading?: boolean; cleanName?: boolean; keepOriginal?: boolean };
export type TidyGroup = { ownerGroupId: string } | { sourceId: string; group: string };
export type Request = { groups?: TidyGroup[]; channel?: string; restore: boolean };
export type Rule = {
  revision: string;
  groups: TidyGroup[] | null;
  keep: Record<string, boolean> | null;
};
type Row = { id: string; number: string; name: string; nextName: string; hidden?: boolean };
export type Page = { total: number; changed: number; rows: Row[] | null };
export const limit = 100;

export function groupKey(g: TidyGroup) {
  return JSON.stringify("ownerGroupId" in g ? [g.ownerGroupId] : [g.sourceId, g.group ?? ""]);
}

export function editRule(rule: Rule, { channel, groups, restore }: Request): Rule {
  const keep = { ...rule.keep };
  const chosen = new Map(rule.groups?.map((g) => [groupKey(g), g]));
  if (channel) {
    if (restore) keep[channel] = true;
    else delete keep[channel];
  } else if (groups) {
    for (const g of groups) {
      if (restore) chosen.delete(groupKey(g));
      else chosen.set(groupKey(g), g);
    }
  } else if (restore) return { revision: rule.revision, groups: [], keep: {} };
  return { revision: rule.revision, groups: [...chosen.values()], keep };
}

export const tidy = {
  rule: (signal: AbortSignal, all = false) =>
    apiFetch<Rule>("/livetv/tidy" + (all ? "?all=1" : ""), { signal }),
  preview: (rule: Rule, offset: number, originals: boolean, signal: AbortSignal) =>
    apiFetch<Page>("/livetv/tidy/preview", {
      method: "POST",
      body: JSON.stringify({ ...rule, offset, limit, originals }),
      signal,
    }),
  apply: (rule: Rule) =>
    apiFetch<Page>("/livetv/tidy/apply", { method: "POST", body: JSON.stringify(rule) }),
};
