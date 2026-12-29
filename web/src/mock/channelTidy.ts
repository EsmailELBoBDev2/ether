import {
  groupKey,
  policyIndex,
  type Policies,
  type Scope,
  type Request,
  type Proposal,
  type TidyGroup,
  type ChannelTidy,
} from "../pages/livetv/tidy";

type MockChannel = {
  id: string;
  number: string;
  name: string;
  kind: string;
  group?: string;
  sourceId?: string;
  providerName?: string;
  tidy?: ChannelTidy;
};
export function createTidyMock() {
  const policies: Policies = { clean: {} };
  let version = 0;
  const skipped = new Map<string, Set<string>>();
  const manual = new Set<string>();
  return (
    route: string,
    body: unknown,
    channels: MockChannel[],
    owners: (c: MockChannel) => string[],
  ) => {
    if (route === "GET /tidy") return { body: policies };
    const input = body as Request & {
      revision?: string;
      exclude?: string[];
      previousExclude?: string[];
      offset?: number;
      limit?: number;
    };
    const scope = policies[input.action];
    const groups = "groups" in input ? input.groups : [];
    const match = policyIndex({ groups, all: "all" in input });
    const reviewed = new Map<string, TidyGroup>();
    if ("all" in input && !input.restore) {
      for (const group of scope.groups ?? []) reviewed.set(groupKey(group), group);
      for (const c of channels) {
        if (c.kind !== "iptv" || !c.sourceId) continue;
        const group = { sourceId: c.sourceId, group: c.group ?? "" };
        reviewed.set(groupKey(group), group);
        for (const ownerGroupId of owners(c)) {
          const owner = { ownerGroupId };
          reviewed.set(groupKey(owner), owner);
        }
      }
    }
    const next: Scope =
      "all" in input
        ? { groups: [...reviewed.values()] }
        : {
            all: scope.all,
            groups: [
              ...(scope.groups ?? []).filter((g) => !match(g)),
              ...(!input.restore && !scope.all ? groups : []),
            ],
            except: [
              ...(scope.except ?? []).filter((g) => !match(g)),
              ...(input.restore && scope.all ? groups : []),
            ],
          };
    const enabled = policyIndex(next);
    const previous = policyIndex(scope);
    const pending = new Map(skipped);
    for (const group of scope.groups ?? []) {
      if (!enabled(group)) pending.delete(groupKey(group));
    }
    const excluded = new Set(input.exclude);
    for (const group of next.groups ?? []) {
      if (!match(group) || (!excluded.size && !input.include?.length)) continue;
      const key = groupKey(group);
      const skip = new Set(skipped.get(key));
      for (const id of input.include ?? []) skip.delete(id);
      for (const c of channels) {
        if (!excluded.has(c.id)) continue;
        const member =
          "ownerGroupId" in group
            ? owners(c).includes(group.ownerGroupId)
            : c.sourceId === group.sourceId && (c.group ?? "") === group.group;
        if (!previous(group) || !member) skip.add(c.id);
      }
      pending.set(key, skip);
    }
    const rows: Proposal[] = [];
    const edits = new Map<string, () => void>();
    for (const c of channels) {
      if (c.kind !== "iptv") continue;
      const raw = c.providerName ?? c.name;
      const membership: TidyGroup[] = [
        { sourceId: c.sourceId ?? "", group: c.group ?? "" },
        ...owners(c).map((ownerGroupId) => ({ ownerGroupId })),
      ];
      const single = "channelIds" in input;
      if (single ? !input.channelIds.includes(c.id) : !membership.some(match)) continue;
      if (single && !membership.some(enabled))
        return { status: 409, body: { error: { message: "Preview changed" } } };
      const state = { ...c.tidy };
      const active = single
        ? !input.restore
        : (!manual.has(c.id) || input.include?.includes(c.id) === true) &&
          membership.some((g) => enabled(g) && !pending.get(groupKey(g))?.has(c.id));
      state.keepOriginal = membership.some(enabled) && (manual.has(c.id) || !active);
      let name = c.name;
      if (!c.providerName || state.cleanName) {
        state.heading = active && raw === "=== Weekend ===";
        name = active ? raw.replace(/^US\| /, "").replace(/ FHD( VIP)?$/, "") : raw;
        state.cleanName = name !== raw;
      }
      rows.push({
        id: c.id,
        name: c.name,
        number: c.number,
        group: c.group ?? "",
        sourceId: c.sourceId ?? "",
        nextName: input.exclude?.includes(c.id) ? c.name : name,
        hidden: state.heading,
        excluded: !single && !input.restore && (excluded.has(c.id) || !active),
      });
      edits.set(c.id, () => {
        if (input.include?.includes(c.id)) manual.delete(c.id);
        if (input.exclude?.includes(c.id)) {
          if (!active) c.tidy = { ...c.tidy, keepOriginal: state.keepOriginal };
          return;
        }
        if (single) {
          state.keepOriginal = !!input.restore;
          if (input.restore) manual.add(c.id);
          else {
            manual.delete(c.id);
            pending.forEach((ids) => ids.delete(c.id));
          }
        }
        c.providerName = raw === name ? undefined : raw;
        c.name = name;
        c.tidy = state;
      });
    }
    const revisionFor = (ids?: string[]) => JSON.stringify([version, ids ?? []]);
    const revision = revisionFor(input.exclude);
    if (route === "POST /tidy/preview") {
      if (input.revision && input.revision !== revisionFor(input.previousExclude ?? input.exclude))
        return { status: 409, body: { error: { message: "Preview changed" } } };
      const offset = input.offset ?? 0;
      return {
        body: {
          revision,
          total: rows.length,
          selected: rows.filter((r) => !r.excluded).length,
          rows: rows.slice(offset, offset + (input.limit ?? 200)),
        },
      };
    }
    if (input.revision !== revision)
      return { status: 409, body: { error: { message: "Preview changed" } } };
    if (!("channelIds" in input)) policies[input.action] = next;
    edits.forEach((edit) => edit());
    skipped.clear();
    pending.forEach((ids, key) => skipped.set(key, ids));
    version++;
    return {
      body: {
        changed: rows.filter(
          (r) => !input.exclude?.includes(r.id) && (r.name !== r.nextName || r.hidden),
        ).length,
      },
    };
  };
}
