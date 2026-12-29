import { apiFetch } from "../../lib/api";

export type ChannelTidy = {
  heading?: boolean;
  cleanName?: boolean;
  cleanLogo?: boolean;
  keepOriginal?: boolean;
};
export type TidyGroup = { ownerGroupId: string } | { sourceId: string; group: string };
export type Scope = { all?: boolean; groups?: TidyGroup[]; except?: TidyGroup[] };
export type Policies = { clean: Scope };
export type Selection = { all: true } | { groups: TidyGroup[] } | { channelIds: string[] };
export type Request = Selection & {
  action: "clean";
  restore?: boolean;
  include?: string[];
  previousInclude?: string[];
  revisedOffset?: number;
};
export type Proposal = {
  id: string;
  number: string;
  name: string;
  group: string;
  sourceId: string;
  logo?: string;
  nextName: string;
  nextLogo?: string;
  hidden?: boolean;
  related?: boolean;
  excluded?: boolean;
};
export type Page = {
  revision: string;
  total: number;
  selected?: number;
  rows: Proposal[] | null;
  revised?: Proposal[];
  revisedTotal?: number;
};

export function groupKey(g: TidyGroup) {
  return JSON.stringify("ownerGroupId" in g ? [g.ownerGroupId] : [g.sourceId, g.group ?? ""]);
}
export function policyIndex(scope: Scope) {
  const included = new Set(scope.groups?.map(groupKey));
  const excluded = new Set(scope.except?.map(groupKey));
  return (group: TidyGroup) => {
    const key = groupKey(group);
    return !excluded.has(key) && (!!scope.all || included.has(key));
  };
}

export const previewPageSize = 100;

export const tidy = {
  policies: (signal: AbortSignal) => apiFetch<Policies>("/livetv/tidy", { signal }),
  preview: (
    request: Request,
    offset: number,
    signal: AbortSignal,
    revision?: string,
    exclude?: Set<string>,
    previousExclude?: string[],
  ) =>
    apiFetch<Page>("/livetv/tidy/preview", {
      method: "POST",
      body: JSON.stringify({
        ...request,
        offset,
        limit: previewPageSize,
        revision,
        exclude: exclude ? [...exclude] : [],
        previousExclude,
      }),
      signal,
    }),
  apply: (request: Request, revision: string, exclude: Set<string>) =>
    apiFetch<{ changed: number }>("/livetv/tidy/apply", {
      method: "POST",
      body: JSON.stringify({ ...request, revision, exclude: [...exclude] }),
    }),
};
