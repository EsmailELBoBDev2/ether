import {
  Badge,
  Button,
  Input,
  Select,
  Spinner,
  toast,
  type ContextMenuEntry,
} from "@braedonsaunders/appkit-ui";
import { Pencil, RotateCcw, Search, Tv } from "lucide-react";
import { useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { ActionMenu } from "../../components/ActionMenu";
import { Artwork } from "../../components/Artwork";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { Field } from "../../components/fields";
import { getLocale, localized, t, tn } from "../../i18n";
import { api, apiFetch, errorMessage } from "../../lib/api";
import type { ShowOrderCard } from "../../lib/contract";
import { useAsync, useMediaQuery } from "../../lib/hooks";
import {
  builtinMetadataSources,
  metadataSources,
  type EpisodeOrder,
  type EpisodeOrderDetails,
  type EpisodeOrderProvenance,
  type MetadataSource,
} from "../../lib/metadataSources";
import type { EtherUser } from "../../lib/types";
import { episodeOrderReason } from "../libraries/browser/TitleEpisodeOrder";
import { TitleInspector } from "../libraries/browser/TitleInspector";
import { MetadataWorkspace } from "./MetadataWorkspace";

type Group = {
  id: string;
  name: string;
  type: number;
  description: string;
  episode_count: number;
  group_count: number;
};
type Preference = { groupId: string; specials: string; inherited?: boolean };
type Episode = {
  key: string;
  title: string;
  canonicalSeason: number;
  canonicalEpisode: number;
  group: string;
  index: number;
};
const KIND: Record<number, string> = localized(() => ({
  1: t("Original air date"),
  2: t("Absolute"),
  3: t("DVD"),
  4: t("Digital"),
  5: t("Story arc"),
  6: t("Production"),
  7: t("TV"),
}));
const viewerLabel = (u: EtherUser) => u.title || u.username;

function sourceNameFor(sourceId: string, sources?: MetadataSource[]) {
  if (sourceId === "tmdb" || sourceId === "tvdb") {
    return builtinMetadataSources[sourceId].name;
  }
  return sources?.find((entry) => entry.id === sourceId)?.name;
}

function orderLabel(order: EpisodeOrder, sources?: MetadataSource[]) {
  if (order.source === "tmdb") {
    if (order.kind === "aired") return t("TMDB aired order");
    if (order.kind.startsWith("group:")) {
      return order.label
        ? t("TMDB episode group ({group})", { group: order.label })
        : t("TMDB episode group");
    }
  }
  if (order.source === "tvdb") {
    if (order.kind === "aired" || order.kind === "official") return t("TheTVDB official (aired)");
    if (order.kind === "dvd") return t("TheTVDB DVD");
    if (order.kind === "absolute") return t("TheTVDB absolute");
  }
  const name = sourceNameFor(order.source, sources);
  if (name) {
    const kindLabel =
      order.label && order.label !== name
        ? order.label
        : order.kind === "aired" || order.kind === "official"
          ? t("Aired order")
          : order.kind === "dvd"
            ? t("DVD")
            : order.kind === "absolute"
              ? t("Absolute")
              : order.kind;
    return [name, kindLabel].join(" · ");
  }
  return order.label ?? order.source;
}

function sourceLabel(order: EpisodeOrder, sources?: MetadataSource[]) {
  return sourceNameFor(order.source, sources) ?? order.label ?? order.source;
}

function libraryReason(details: EpisodeOrderProvenance, sources?: MetadataSource[]) {
  const order = orderLabel(details.libraryDefault, sources);
  if (!order) return t("No source configured");
  return details.libraryName
    ? t("{order}, from the {library} library", { order, library: details.libraryName })
    : t("Library default ({source})", { source: order });
}

function orderKey(order: EpisodeOrder | null | undefined) {
  return order ? JSON.stringify([order.source, order.kind]) : "";
}

function differsFromDefault(order: EpisodeOrderProvenance | undefined): boolean {
  if (!order) return false;
  return (
    orderKey(order.effective) !== orderKey(order.libraryDefault) ||
    Boolean(order.override && orderKey(order.override) !== orderKey(order.libraryDefault))
  );
}

function isInteractiveTarget(target: EventTarget | null): boolean {
  return (
    target instanceof Element &&
    Boolean(
      target.closest(
        "a, button, input, select, textarea, [role='menu'], [role='menuitem'], [data-ui-overlay]",
      ),
    )
  );
}

/** Find a show, then edit its episode order (a record) in a single drawer. */
export function EpisodeOrders() {
  const compact = useMediaQuery("(max-width: 767px)");
  const sources = useAsync(metadataSources, []);
  const tmdbAvailable = sources.data?.some((source) => source.id === "tmdb" && source.configured);
  const [params, setParams] = useSearchParams();
  const titleKey = params.get("title");
  const [query, setQuery] = useState("");
  const [submitted, setSubmitted] = useState("");
  const [results, setResults] = useState<ShowOrderCard[] | null>(null);
  const [show, setShow] = useState<ShowOrderCard | null>(null);
  const [busy, setBusy] = useState(false);

  const search = async (term: string) => {
    if (!term.trim()) return;
    setSubmitted(term);
    setBusy(true);
    try {
      const searchParams = new URLSearchParams({
        q: term.trim(),
        type: "show",
        limit: "15",
        episodeOrder: "1",
      });
      const response = await apiFetch<{ items: ShowOrderCard[] | null }>(
        `/catalog/search?${searchParams}`,
        { method: "POST" },
      );
      setResults(response.items ?? []);
    } catch (e) {
      toast.error(t("Search failed"), { description: errorMessage(e) });
    } finally {
      setBusy(false);
    }
  };

  const resetShowOrder = async (item: ShowOrderCard) => {
    setBusy(true);
    try {
      await apiFetch(`/catalog/title/${encodeURIComponent(item.key)}/episode-order`, {
        method: "PUT",
        body: JSON.stringify({ order: null }),
      });
      toast.success(t("Episode order saved"));
      if (submitted) await search(submitted);
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };

  const showPath = (key: string | null) => {
    const next = new URLSearchParams(params);
    if (key) next.set("title", key);
    else next.delete("title");
    return next;
  };

  const rowMenuItems = (item: ShowOrderCard): ContextMenuEntry[] => {
    const items: ContextMenuEntry[] = [
      {
        key: "edit",
        label: t("Edit"),
        icon: Pencil,
        onSelect: () => setShow(item),
      },
      {
        key: "details",
        label: t("Title details"),
        icon: Tv,
        onSelect: () => setParams(showPath(item.key)),
      },
    ];
    if (item.episodeOrder?.override) {
      items.push(
        { key: "sep", separator: true },
        {
          key: "reset",
          label: t("Reset to default"),
          icon: RotateCcw,
          disabled: busy,
          onSelect: () => void resetShowOrder(item),
        },
      );
    }
    return items;
  };

  return (
    <>
      <MetadataWorkspace
        fullWidth
        aside={null}
        main={
          <div className="mx-auto w-full max-w-4xl space-y-4 p-4 sm:p-6">
            <form
              className="flex items-center gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                void search(query);
              }}
            >
              <div className="min-w-0 flex-1">
                <Input
                  className="min-w-0 flex-1"
                  aria-label={t("Find a show")}
                  value={query}
                  onChange={(e) => setQuery(e.currentTarget.value)}
                  placeholder={t("Search shows to customise episode order…")}
                />
              </div>
              <Button
                type="submit"
                variant="outline"
                className="shrink-0"
                disabled={busy || !query.trim()}
              >
                <Search size={14} /> {t("Search")}
              </Button>
            </form>

            {tmdbAvailable === false ? (
              <p className="text-sm text-fg-muted">
                {t("TMDB episode groups need TMDB. Manage other orders from the show’s details.")}
              </p>
            ) : null}

            {results === null ? (
              <div className="metadata-empty">
                <Tv size={24} />
                <h2>{t("Select a show")}</h2>
                <p>
                  {t(
                    "Search for any TV series to switch between aired, DVD, absolute, or viewer-specific episode orders.",
                  )}
                </p>
              </div>
            ) : results.length ? (
              <div className="space-y-2">
                <p className="text-xs font-medium text-fg-muted">
                  {tn(results.length, "{count} series found", "{count} series found")}
                </p>
                {compact ? (
                  <ul className="divide-y divide-border rounded-lg border border-border bg-surface">
                    {results.map((item) => {
                      const order = item.episodeOrder;
                      const custom = differsFromDefault(order);
                      const ariaName = item.year
                        ? t("{title} ({year})", { title: item.title, year: item.year })
                        : item.title;
                      return (
                        <li
                          key={item.key}
                          className="flex cursor-pointer items-center gap-3 px-3 py-2.5 transition-colors hover:bg-surface-hover/50"
                          onClick={(e) => {
                            if (isInteractiveTarget(e.target)) return;
                            setShow(item);
                          }}
                        >
                          <button
                            type="button"
                            aria-label={ariaName}
                            onClick={() => setShow(item)}
                            className="flex min-w-0 flex-1 items-center gap-3 text-left focus-visible:outline-none focus-visible:underline"
                          >
                            <Artwork
                              src={item.poster}
                              alt=""
                              title={item.title}
                              className="aspect-[2/3] w-10 shrink-0 rounded"
                            />
                            <div className="min-w-0 flex-1 space-y-0.5">
                              <div className="flex items-center gap-2">
                                <span className="truncate text-sm font-medium text-fg">
                                  {item.title}
                                </span>
                                {item.year ? (
                                  <span className="shrink-0 text-xs text-fg-muted">
                                    {item.year}
                                  </span>
                                ) : null}
                              </div>
                              {order ? (
                                <div className="flex flex-wrap items-center gap-1.5">
                                  <span className="truncate text-xs text-fg-muted">
                                    {orderLabel(order.effective, sources.data ?? undefined)}
                                  </span>
                                  {custom ? <Badge variant="info">{t("Custom")}</Badge> : null}
                                </div>
                              ) : null}
                            </div>
                          </button>
                          <ActionMenu
                            label={t("More actions for {name}", { name: item.title })}
                            disabled={busy}
                            items={rowMenuItems(item)}
                          />
                        </li>
                      );
                    })}
                  </ul>
                ) : (
                  <div className="overflow-hidden rounded-lg border border-border bg-surface">
                    <table className="w-full text-left text-sm">
                      <thead className="bg-bg-subtle text-xs text-fg-muted">
                        <tr>
                          <th className="px-3 py-2 font-medium">{t("Show")}</th>
                          <th className="px-3 py-2 font-medium">{t("Episode order")}</th>
                          <th className="w-12 px-2 py-2">
                            <span className="sr-only">{t("Actions")}</span>
                          </th>
                        </tr>
                      </thead>
                      <tbody>
                        {results.map((item) => {
                          const order = item.episodeOrder;
                          const custom = differsFromDefault(order);
                          const ariaName = item.year
                            ? t("{title} ({year})", { title: item.title, year: item.year })
                            : item.title;
                          return (
                            <tr
                              key={item.key}
                              className="cursor-pointer border-t border-border transition-colors hover:bg-surface-hover/50"
                              onClick={(e) => {
                                if (isInteractiveTarget(e.target)) return;
                                setShow(item);
                              }}
                            >
                              <td className="px-3 py-2.5">
                                <button
                                  type="button"
                                  aria-label={ariaName}
                                  onClick={() => setShow(item)}
                                  className="flex min-w-0 max-w-full items-center gap-3 text-left focus-visible:outline-none focus-visible:underline"
                                >
                                  <Artwork
                                    src={item.poster}
                                    alt=""
                                    title={item.title}
                                    className="aspect-[2/3] w-9 shrink-0 rounded"
                                  />
                                  <span className="min-w-0">
                                    <span className="block truncate font-medium text-fg">
                                      {item.title}
                                    </span>
                                    {item.year ? (
                                      <span className="block text-xs text-fg-muted">
                                        {item.year}
                                      </span>
                                    ) : null}
                                  </span>
                                </button>
                              </td>
                              <td className="px-3 py-2.5">
                                {order ? (
                                  <div className="flex flex-wrap items-center gap-2">
                                    <span className="text-fg">
                                      {orderLabel(order.effective, sources.data ?? undefined)}
                                    </span>
                                    {custom ? <Badge variant="info">{t("Custom")}</Badge> : null}
                                  </div>
                                ) : (
                                  <span className="text-fg-muted">—</span>
                                )}
                              </td>
                              <td className="w-12 px-2 py-2.5 text-right">
                                <ActionMenu
                                  label={t("More actions for {name}", { name: item.title })}
                                  disabled={busy}
                                  items={rowMenuItems(item)}
                                />
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            ) : (
              <p className="py-6 text-center text-sm text-fg-muted">
                {t("No shows match “{query}”.", { query: submitted })}
              </p>
            )}
          </div>
        }
      />
      {show ? (
        <ShowOrderDrawer
          show={show}
          tmdbAvailable={Boolean(tmdbAvailable)}
          sources={sources.data ?? undefined}
          onClose={() => setShow(null)}
          onOrderChanged={() => {
            if (submitted) void search(submitted);
          }}
        />
      ) : null}
      {titleKey ? (
        <TitleInspector
          key={titleKey}
          titleKey={titleKey}
          onClose={() => setParams(showPath(null))}
          onMatch={(key) => setParams(showPath(key))}
          onEpisodeOrderSaved={() => {
            if (submitted) void search(submitted);
          }}
        />
      ) : null}
    </>
  );
}

function ShowOrderDrawer({
  show,
  tmdbAvailable,
  sources,
  onClose,
  onOrderChanged,
}: {
  show: ShowOrderCard | null;
  tmdbAvailable: boolean;
  sources?: MetadataSource[];
  onClose: () => void;
  onOrderChanged: () => void;
}) {
  const key = show?.key ?? null;
  const titleDetail = useAsync(() => (key ? api.title(key) : Promise.resolve(null)), [key]);
  const details =
    titleDetail.data && !titleDetail.data.manualType ? titleDetail.data.episodeOrder : undefined;
  const effectiveSource = details?.effective.source ?? show?.episodeOrder?.effective.source;
  const tmdbMode = Boolean(tmdbAvailable && effectiveSource === "tmdb");
  const groups = useAsync(
    (signal) =>
      key && tmdbMode
        ? apiFetch<Group[]>(`/metadata/shows/${key}/groups`, { signal })
        : Promise.resolve([]),
    [key, tmdbMode],
  );
  const users = useAsync(() => (tmdbMode ? api.users() : Promise.resolve([])), [tmdbMode]);
  const [viewer, setViewer] = useState<EtherUser | null>(null);
  // Bumped after any save so the override badges re-read.
  const [version, setVersion] = useState(0);
  useEffect(() => setViewer(null), [key]);

  return (
    <Drawer
      open={show !== null}
      onClose={onClose}
      title={show?.title ?? t("Episode order")}
      size="lg"
    >
      {!show ? null : (
        <div className="space-y-6">
          {details ? (
            <SourceOrderSection
              key={show.key}
              titleKey={show.key}
              details={details}
              sources={sources}
              onSaved={async () => {
                await titleDetail.reload();
                onOrderChanged();
              }}
            />
          ) : !tmdbMode && titleDetail.loading && !titleDetail.data ? (
            <div className="py-10 text-center">
              <Spinner size={20} label={t("Loading episode orders")} />
            </div>
          ) : !tmdbMode && titleDetail.error ? (
            <ErrorPanel error={titleDetail.error} onRetry={() => void titleDetail.reload()} />
          ) : null}

          {tmdbMode ? (
            groups.error ? (
              <ErrorPanel error={groups.error} onRetry={() => void groups.reload()} />
            ) : groups.loading && !groups.data ? (
              <div className="py-10 text-center">
                <Spinner size={20} label={t("Loading episode orders")} />
              </div>
            ) : (
              <div className={details ? "space-y-6 border-t border-border pt-5" : "space-y-6"}>
                <ReleaseNumberingEditor
                  key={show.key}
                  showKey={show.key}
                  groups={groups.data ?? []}
                />
                <section className="space-y-4" aria-label={t("Default order")}>
                  <div>
                    <h3 className="text-sm font-semibold text-fg">
                      {t("Default for every viewer")}
                    </h3>
                  </div>
                  <OrderEditor
                    showKey={show.key}
                    viewerId={0}
                    groups={groups.data ?? []}
                    onChanged={() => {
                      setVersion((v) => v + 1);
                      void titleDetail.reload();
                      onOrderChanged();
                    }}
                  />
                </section>
                <section
                  className="space-y-2 border-t border-border pt-5"
                  aria-label={t("Viewer overrides")}
                >
                  <div>
                    <h3 className="text-sm font-semibold text-fg">{t("Viewer overrides")}</h3>
                    <p className="text-xs text-fg-muted">
                      {t("Give one viewer a different order for this show.")}
                    </p>
                  </div>
                  {users.error ? (
                    <ErrorPanel error={users.error} />
                  ) : !users.data ? (
                    <Spinner size={16} label={t("Loading viewers")} />
                  ) : (
                    <ul className="divide-y divide-border rounded-lg border border-border">
                      {users.data.map((u) => (
                        <ViewerOverrideRow
                          key={u.id}
                          showKey={show.key}
                          user={u}
                          version={version}
                          onEdit={() => setViewer(u)}
                        />
                      ))}
                    </ul>
                  )}
                </section>
              </div>
            )
          ) : !titleDetail.loading ? (
            <p className="text-xs text-fg-muted">
              {tmdbAvailable
                ? t("Viewer overrides apply to TMDB-ordered shows.")
                : t("TMDB episode groups need TMDB. Manage other orders from the show’s details.")}
            </p>
          ) : null}
        </div>
      )}
      <Drawer
        open={viewer !== null}
        onClose={() => setViewer(null)}
        title={
          viewer
            ? t("{show} for {viewer}", {
                show: show?.title ?? t("Show"),
                viewer: viewerLabel(viewer),
              })
            : t("Viewer order")
        }
        size="lg"
      >
        {show && viewer ? (
          <OrderEditor
            showKey={show.key}
            viewerId={viewer.id}
            groups={groups.data ?? []}
            onChanged={() => setVersion((v) => v + 1)}
          />
        ) : null}
      </Drawer>
    </Drawer>
  );
}

function SourceOrderSection({
  titleKey,
  details,
  sources,
  onSaved,
}: {
  titleKey: string;
  details: EpisodeOrderDetails;
  sources?: MetadataSource[];
  onSaved: () => Promise<void>;
}) {
  const [selection, setSelection] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);
  const current = orderKey(details.override);
  const defaultSource = sourceLabel(details.libraryDefault, sources);
  const reason = episodeOrderReason(details, sources);
  const value = selection ?? current;
  const chosen = details.options.find((option) => orderKey(option) === value);
  const gap = details.gap && details.gap.count > 0 ? details.gap : null;

  async function save(order: EpisodeOrder | null) {
    setBusy(true);
    setError(false);
    try {
      await apiFetch(`/catalog/title/${encodeURIComponent(titleKey)}/episode-order`, {
        method: "PUT",
        body: JSON.stringify({ order: order ? { source: order.source, kind: order.kind } : null }),
      });
      setSelection(null);
      await onSaved();
      toast.success(t("Episode order saved"));
    } catch {
      setError(true);
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="space-y-3" aria-label={t("Source order")}>
      <div>
        <h3 className="text-sm font-semibold text-fg">{t("Source order")}</h3>
        <p className="text-xs text-fg-muted">{reason}</p>
      </div>
      {gap ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border bg-surface px-3 py-2 text-sm">
          <p>
            {t("{source} lists more episodes ({count}). Use this order for this show?", {
              source: sourceLabel(gap.order, sources),
              count: new Intl.NumberFormat(getLocale()).format(gap.count),
            })}
          </p>
          <Button variant="outline" size="sm" disabled={busy} onClick={() => void save(gap.order)}>
            {t("Use this order")}
          </Button>
        </div>
      ) : null}
      <Field
        label={t("Episode order")}
        htmlFor="source-episode-order"
        hint={details.override ? libraryReason(details, sources) : undefined}
      >
        <Select
          id="source-episode-order"
          searchable={false}
          sheetTitle={t("Episode order")}
          aria-label={t("Episode order")}
          value={value}
          disabled={busy}
          onChange={(event) => setSelection(event.currentTarget.value)}
        >
          <option value="">
            {defaultSource
              ? t("Library default ({source})", { source: defaultSource })
              : t("No source configured")}
          </option>
          {details.override && !details.options.some((option) => orderKey(option) === current) ? (
            <option value={current} disabled>
              {t("{source} (unavailable)", { source: orderLabel(details.override, sources) })}
            </option>
          ) : null}
          {details.options.map((option) => (
            <option key={orderKey(option)} value={orderKey(option)}>
              {orderLabel(option, sources)}
            </option>
          ))}
        </Select>
      </Field>
      {error ? (
        <p role="alert" className="text-xs text-danger">
          {t("Could not save the episode order")}
        </p>
      ) : null}
      <div className="flex flex-wrap gap-2">
        <Button
          disabled={busy || value === current || Boolean(value && !chosen)}
          onClick={() => void save(chosen ?? null)}
        >
          {t("Save")}
        </Button>
        {details.override ? (
          <Button variant="ghost" disabled={busy} onClick={() => void save(null)}>
            {t("Reset to default")}
          </Button>
        ) : null}
      </div>
    </section>
  );
}

function ViewerOverrideRow({
  showKey,
  user,
  version,
  onEdit,
}: {
  showKey: string;
  user: EtherUser;
  version: number;
  onEdit: () => void;
}) {
  const pref = useAsync(
    (signal) => apiFetch<Preference>(`/metadata/shows/${showKey}/users/${user.id}`, { signal }),
    [showKey, user.id, version],
  );
  const custom = pref.data ? !pref.data.inherited : null;
  return (
    <li className="flex items-center justify-between gap-3 px-3 py-2 max-sm:flex-wrap">
      <span className="min-w-0 truncate text-sm text-fg">{viewerLabel(user)}</span>
      <span className="flex shrink-0 items-center gap-2">
        {custom === null ? null : custom ? (
          <Badge variant="info">{t("Custom for this viewer")}</Badge>
        ) : (
          <Badge variant="secondary">{t("Uses default")}</Badge>
        )}
        <Button
          variant="outline"
          size="sm"
          aria-label={t("Edit order for {viewer}", { viewer: viewerLabel(user) })}
          onClick={onEdit}
        >
          {custom ? t("Edit") : t("Customise")}
        </Button>
      </span>
    </li>
  );
}

/** One scope's order: the owner default (viewer 0) or a single viewer's override. */
function OrderEditor({
  showKey,
  viewerId,
  groups,
  onChanged,
}: {
  showKey: string;
  viewerId: number;
  groups: Group[];
  onChanged: () => void;
}) {
  const compact = useMediaQuery("(max-width: 767px)");
  const path = `/metadata/shows/${showKey}/users/${viewerId}`;
  const saved = useAsync((signal) => apiFetch<Preference>(path, { signal }), [path]);
  const [pref, setPref] = useState<Preference>({ groupId: "", specials: "last" });
  const [episodes, setEpisodes] = useState<Episode[]>([]);
  const [busy, setBusy] = useState(false);
  // Adopt the stored preference in the render that delivers it; an effect
  // could replace a choice made before it ran.
  const [adopted, setAdopted] = useState<typeof saved.data>(undefined);
  if (saved.data && saved.data !== adopted) {
    setAdopted(saved.data);
    setPref(saved.data);
  }
  const perform = async (fn: () => Promise<void>) => {
    setBusy(true);
    try {
      await fn();
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };
  if (saved.error) return <ErrorPanel error={saved.error} onRetry={() => void saved.reload()} />;
  if (!saved.data)
    return (
      <div className="py-6 text-center">
        <Spinner size={18} label={t("Loading episode order")} />
      </div>
    );
  const scope = viewerId ? `order-${viewerId}` : "order-default";
  const chosen = groups.find((g) => g.id === pref.groupId);
  const inherited = viewerId !== 0 && saved.data.inherited;
  return (
    <div className="space-y-4">
      {inherited ? (
        <p className="text-sm text-fg-muted">
          {t("This viewer uses the default order. Saving makes a custom order for them.")}
        </p>
      ) : null}
      <div className="space-y-1.5">
        <label htmlFor={`${scope}-group`} className="block text-sm font-medium text-fg">
          {t("Episode order")}
        </label>
        <Select
          sheetTitle={t("Episode order")}
          aria-label={t("Episode order")}
          id={`${scope}-group`}
          value={pref.groupId}
          onChange={(e) => setPref({ ...pref, groupId: e.currentTarget.value })}
        >
          <option value="">{t("TMDB aired order")}</option>
          {groups.map((g) => (
            <option key={g.id} value={g.id}>
              {tn(
                g.episode_count,
                "{name} · {kind} · {count} episode",
                "{name} · {kind} · {count} episodes",
                { name: g.name, kind: KIND[g.type] || t("Alternate") },
              )}
            </option>
          ))}
        </Select>
        {groups.length === 0 ? (
          <p className="text-xs text-fg-muted">
            {t("TMDB has no alternate episode orders for this show.")}
          </p>
        ) : chosen?.description ? (
          <p className="text-xs text-fg-muted">{chosen.description}</p>
        ) : null}
      </div>
      <div className="space-y-1.5">
        <label htmlFor={`${scope}-specials`} className="block text-sm font-medium text-fg">
          {t("Specials not in this order")}
        </label>
        <Select
          sheetTitle={t("Specials not in this order")}
          aria-label={t("Specials not in this order")}
          id={`${scope}-specials`}
          value={pref.specials}
          onChange={(e) => setPref({ ...pref, specials: e.currentTarget.value })}
        >
          <option value="last">{t("After regular episodes")}</option>
          <option value="first">{t("Before regular episodes")}</option>
          <option value="hidden">{t("Hide specials")}</option>
        </Select>
        <p className="text-xs text-fg-muted">
          {t(
            "Specials the order places keep their spot. Hiding specials removes every season 0 episode from browse lists. Episodes the order leaves out appear under Other episodes.",
          )}
        </p>
      </div>
      <div className="flex flex-wrap gap-2">
        <Button
          disabled={busy}
          onClick={() =>
            void perform(async () => {
              const next = await apiFetch<Preference>(path, {
                method: "PUT",
                body: JSON.stringify({ groupId: pref.groupId, specials: pref.specials }),
              });
              saved.setData(next);
              setEpisodes(await apiFetch<Episode[]>(`${path}/preview`, { method: "POST" }));
              onChanged();
              toast.success(t("Episode order saved"));
            })
          }
        >
          {t("Save episode order")}
        </Button>
        <Button
          variant="outline"
          disabled={busy}
          onClick={() =>
            void perform(async () =>
              setEpisodes(await apiFetch<Episode[]>(`${path}/preview`, { method: "POST" })),
            )
          }
        >
          {t("Preview saved order")}
        </Button>
        {viewerId === 0 || !inherited ? (
          <Button
            variant="ghost"
            disabled={busy}
            onClick={() =>
              void perform(async () => {
                saved.setData(await apiFetch<Preference>(path, { method: "DELETE" }));
                setEpisodes([]);
                onChanged();
                toast.success(
                  viewerId ? t("Uses the default again") : t("Default reset to aired order"),
                );
              })
            }
          >
            {viewerId ? t("Use default") : t("Reset to aired order")}
          </Button>
        ) : null}
      </div>
      {episodes.length > 0 ? (
        compact ? (
          <ul className="divide-y divide-border rounded-lg border border-border bg-surface">
            {episodes.map((ep) => (
              <li key={ep.key} className="space-y-1 p-3 text-sm">
                <p className="font-medium text-fg [overflow-wrap:anywhere]">{ep.title}</p>
                <dl className="grid grid-cols-2 gap-2 text-xs text-fg-muted">
                  <div>
                    <dt className="text-fg-subtle">{t("Position")}</dt>
                    <dd className="text-fg">
                      {ep.group} · {ep.index}
                    </dd>
                  </div>
                  <div>
                    <dt className="text-fg-subtle">{t("Original number")}</dt>
                    <dd className="tabular-nums text-fg">
                      {t("S{season} E{episode}", {
                        season: ep.canonicalSeason,
                        episode: ep.canonicalEpisode,
                      })}
                    </dd>
                  </div>
                </dl>
              </li>
            ))}
          </ul>
        ) : (
          <div className="max-h-96 overflow-auto rounded-lg border border-border">
            <table className="w-full text-left text-sm">
              <thead className="sticky top-0 bg-bg-subtle text-xs text-fg-muted">
                <tr>
                  <th className="px-3 py-2 font-medium">{t("Position")}</th>
                  <th className="px-3 py-2 font-medium">{t("Episode")}</th>
                  <th className="px-3 py-2 font-medium">{t("Original number")}</th>
                </tr>
              </thead>
              <tbody>
                {episodes.map((ep) => (
                  <tr className="border-t border-border" key={ep.key}>
                    <td className="px-3 py-2">
                      {ep.group} · {ep.index}
                    </td>
                    <td className="px-3 py-2">{ep.title}</td>
                    <td className="px-3 py-2 tabular-nums">
                      {t("S{season} E{episode}", {
                        season: ep.canonicalSeason,
                        episode: ep.canonicalEpisode,
                      })}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      ) : null}
    </div>
  );
}

type ReleasePreference = { mode: "automatic" | "tmdb" | "group"; groupId: string };
function ReleaseNumberingEditor({ showKey, groups }: { showKey: string; groups: Group[] }) {
  const path = `/metadata/shows/${showKey}/release-numbering`;
  const saved = useAsync((signal) => apiFetch<ReleasePreference>(path, { signal }), [path]);
  const [pref, setPref] = useState<ReleasePreference>({ mode: "automatic", groupId: "" });
  const [adopted, setAdopted] = useState<typeof saved.data>(undefined);
  const [busy, setBusy] = useState(false);
  if (saved.data && saved.data !== adopted) {
    setAdopted(saved.data);
    setPref(saved.data);
  }
  if (saved.error) return <ErrorPanel error={saved.error} onRetry={() => void saved.reload()} />;
  return (
    <section className="space-y-3" aria-label={t("Release numbering")}>
      <label htmlFor="release-numbering" className="block text-sm font-semibold text-fg">
        {t("Release numbering")}
      </label>
      <p className="text-xs text-fg-muted">
        {t("Release numbering is automatic and separate from display order.")}
      </p>
      <Select
        sheetTitle={t("Release numbering")}
        aria-label={t("Release numbering")}
        id="release-numbering"
        disabled={!saved.data || busy}
        value={pref.mode === "group" ? `group:${pref.groupId}` : pref.mode}
        onChange={(e) => {
          const value = e.currentTarget.value;
          setPref(
            value.startsWith("group:")
              ? { mode: "group", groupId: value.slice(6) }
              : { mode: value as "automatic" | "tmdb", groupId: "" },
          );
        }}
      >
        <option value="automatic">{t("Automatic")}</option>
        <option value="tmdb">{t("TMDB as shown")}</option>
        {groups.map((g) => (
          <option key={g.id} value={`group:${g.id}`}>
            {g.name}
          </option>
        ))}
      </Select>
      <Button
        disabled={!saved.data || busy}
        onClick={() => {
          setBusy(true);
          void apiFetch<ReleasePreference>(path, { method: "PUT", body: JSON.stringify(pref) })
            .then((next) => {
              saved.setData(next);
              toast.success(t("Release numbering saved"));
            })
            .catch((e: unknown) => toast.error(errorMessage(e)))
            .finally(() => setBusy(false));
        }}
      >
        {t("Save")}
      </Button>
    </section>
  );
}
