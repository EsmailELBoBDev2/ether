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
      const state = { ...c.tidy };
      const active = single ? !input.restore : membership.some(enabled) && !state.keepOriginal;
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
      });
      edits.set(c.id, () => {
        if (input.exclude?.includes(c.id)) {
          if (!membership.some(previous)) c.tidy = { ...c.tidy, keepOriginal: true };
          return;
        }
        if (single) state.keepOriginal = !!input.restore;
        c.providerName = raw === name ? undefined : raw;
        c.name = name;
        c.tidy = state;
      });
    }
    const revision = String(version);
    if (route === "POST /tidy/preview") {
      const offset = input.offset ?? 0;
      return {
        body: {
          revision,
          total: rows.length,
          rows: rows.slice(offset, offset + (input.limit ?? 200)),
        },
      };
    }
    if (input.revision !== revision)
      return { status: 409, body: { error: { message: "Preview changed" } } };
    if (!("channelIds" in input)) policies[input.action] = next;
    edits.forEach((edit) => edit());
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
