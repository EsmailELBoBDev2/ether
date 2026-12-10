import { collectionStatus } from "./collectionStatus";
import {
  Badge,
  Button,
  Checkbox,
  EmptyState,
  Input,
  Skeleton,
  toast,
  cn,
} from "@braedonsaunders/appkit-ui";
import {
  ArrowRight,
  ChevronDown,
  ChevronRight,
  Copy,
  ListChecks,
  Folder,
  Heart,
  LayoutGrid,
  LayoutTemplate,
  Pencil,
  Plus,
  Puzzle,
  RefreshCw,
  Search,
  Sparkles,
  Trash2,
  Undo2,
} from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import { PluginActionMenu } from "../../viewspec/slots/Slots";
import { Drawer } from "../../components/Drawer";
import { BulkBar } from "../../components/BulkBar";
import { Artwork } from "../../components/Artwork";
import { ErrorPanel } from "../../components/feedback";
import { ToolbarPicker } from "../../components/ToolbarPicker";
import { PanelHead, Workspace } from "../../components/workspace";
import { api, errorMessage, type CollectionBulkAction } from "../../lib/api";
import type { CollectionSpec } from "../../lib/contract";
import { t, tn } from "../../i18n";
import { relativeTime } from "../../lib/format";
import { clearDraft, draftKey, listDrafts } from "../../lib/history";
import { useAsync } from "../../lib/hooks";
import { addCollectionsToPageHref, addToPageHref } from "../../lib/recommendations";
import { confirmCollectionDeletion, runCollectionBulkAction } from "./bulk";
import { CollectionDetail } from "./CollectionDetail";
import { AddToPageButton } from "./UsedOn";
import { DescribeDialog } from "./DescribeDialog";
import { StremioImportDrawer } from "./StremioImportDrawer";
import { isBlankCollectionSpec, newCollectionHref } from "./links";
const byName = (a: CollectionSpec, b: CollectionSpec) => a.name.localeCompare(b.name);
const byFavorite = (a: CollectionSpec, b: CollectionSpec) =>
  Number(!!b.favorite) - Number(!!a.favorite) || byName(a, b);

type FavoriteControls = {
  pending: ReadonlyMap<string, boolean>;
  toggle: (collection: CollectionSpec) => void;
};

type Filter = "all" | "shown" | "hidden";

type CardSelection = {
  checked: Set<string>;
  busy: boolean;
  toggle: (id: string, range?: boolean) => void;
};

function CollectionCheckbox({
  collection,
  selection,
}: {
  collection: CollectionSpec;
  selection: CardSelection;
}) {
  const id = collection.id!;
  return (
    <Checkbox
      aria-label={t("Select {name}", { name: collection.name })}
      checked={selection.checked.has(id)}
      disabled={selection.busy}
      onChange={(e) => selection.toggle(id, (e.nativeEvent as MouseEvent).shiftKey)}
    />
  );
}

function loadUnsavedNewDrafts() {
  return listDrafts<CollectionSpec>("collection").filter((d) => {
    if (!d.id.startsWith("new-")) return false;
    if (isBlankCollectionSpec(d.draft.value)) {
      clearDraft(draftKey("collection", d.id));
      return false;
    }
    return true;
  });
}

export default function CollectionsGallery({
  browseSearch,
  active = true,
}: {
  browseSearch?: string;
  active?: boolean;
}) {
  const [routeParams, setParams] = useSearchParams();
  const params = browseSearch === undefined ? routeParams : new URLSearchParams(browseSearch);
  const [q, setQ] = useState("");
  const [filter, setFilter] = useState<Filter>("all");
  const [describe, setDescribe] = useState(false);
  const [importDrawer, setImportDrawer] = useState<{ open: boolean; addonId?: string }>({
    open: false,
  });
  const [collapsedFolders, setCollapsedFolders] = useState<Set<string>>(() => new Set());
  const [selecting, setSelecting] = useState(false);
  const [checked, setChecked] = useState<Set<string>>(() => new Set());
  const selectionAnchor = useRef<string | null>(null);
  const [busy, setBusy] = useState(false);
  const navigate = useNavigate();
  const favoriteWrites = useRef(new Map<string, { favorite: boolean }>());
  const collections = useAsync(async () => {
    const writesAtStart = new Map(favoriteWrites.current);
    const list = await api.collections();
    // A list request that overlapped a save may still contain the old heart.
    return list.map((c) => {
      if (!c.id) return c;
      const write = favoriteWrites.current.get(c.id);
      return write && write !== writesAtStart.get(c.id) ? { ...c, ...write } : c;
    });
  }, []);
  const viewers = useAsync(() => api.viewers(), []);
  const viewerNames = new Map(viewers.data?.map((v) => [v.id, v.title || v.username]));
  const viewerName = (id: number) => viewerNames.get(id) || t("Viewer {id}", { id });
  const [drafts, setDrafts] = useState(loadUnsavedNewDrafts);
  const importAddonParam = params.get("importAddon");
  useEffect(() => {
    if (importAddonParam) {
      setImportDrawer({ open: true, addonId: importAddonParam });
    }
  }, [importAddonParam]);
  const closeImportDrawer = () => {
    setImportDrawer({ open: false });
    if (params.has("importAddon")) {
      const p = new URLSearchParams(params);
      p.delete("importAddon");
      setParams(p, { replace: true });
    }
  };
  const wasActive = useRef(active);
  useEffect(() => {
    if (active && !wasActive.current) {
      void collections.reload();
      setDrafts(loadUnsavedNewDrafts());
    }
    wasActive.current = active;
  }, [active, collections.reload]);
  const [pendingFavorites, setPendingFavorites] = useState(new Map<string, boolean>());
  const favorites: FavoriteControls = {
    pending: pendingFavorites,
    toggle: async (c) => {
      const id = c.id!;
      if (pendingFavorites.has(id)) return;
      const favorite = !c.favorite;
      setPendingFavorites((previous) => new Map(previous).set(id, favorite));
      try {
        await api.setCollectionFavorite(id, favorite);
        favoriteWrites.current.set(id, { favorite });
        collections.setData((list) =>
          (list ?? []).map((item) => (item.id === id ? { ...item, favorite } : item)),
        );
      } catch (e) {
        toast.error(t("That didn't work"), { description: errorMessage(e) });
      } finally {
        setPendingFavorites((previous) => {
          const next = new Map(previous);
          next.delete(id);
          return next;
        });
      }
    },
  };
  const mine = (collections.data ?? []).map((c) =>
    c.id && pendingFavorites.has(c.id) ? { ...c, favorite: pendingFavorites.get(c.id) } : c,
  );
  const needle = q.trim().toLowerCase();
  const match = (s: { name: string; description?: string; folder?: string }) =>
    !needle || `${s.name} ${s.description ?? ""} ${s.folder ?? ""}`.toLowerCase().includes(needle);
  const items = mine.filter(
    (c) => match(c) && (filter === "all" || c.browseInApps === (filter === "shown")),
  );
  const byPlugin = new Map<string, CollectionSpec[]>();
  for (const item of items) {
    if (!item.rowPluginId) continue;
    const group = byPlugin.get(item.rowPluginId) ?? [];
    group.push(item);
    byPlugin.set(item.rowPluginId, group);
  }
  const collectionGroups = [
    {
      key: "shared",
      label: t("Your library"),
      collections: items.filter((c) => !c.builtIn && !c.ownerUserId && !c.rowPluginId),
    },
    {
      key: "viewers",
      label: t("Viewers’ own collections"),
      collections: items.filter((c) => !c.builtIn && c.ownerUserId && !c.rowPluginId),
    },
    {
      key: "built-in",
      label: t("Built in"),
      collections: items.filter((c) => c.builtIn && !c.rowPluginId).sort(byName),
    },
    ...Array.from(byPlugin, ([key, collections]) => ({
      key,
      label: t("From {plugin}", { plugin: collections[0]!.rowPluginName || key }),
      collections: collections.sort(byName),
    })).sort((a, b) => a.label.localeCompare(b.label)),
  ];
  const ordered = collectionGroups.flatMap((group) => group.collections);
  const selected = ordered.find((c) => c.id === params.get("collection"));
  const selectMode = selecting;
  const visibleDrafts =
    filter !== "all"
      ? []
      : drafts.filter(({ draft }) =>
          match({ ...draft.value, name: draft.value.name || t("Untitled collection") }),
        );
  const sections = collectionGroups
    .filter((group) => group.collections.length)
    .map((group) => ({
      ...group,
      ...groupPosters(group.collections.toSorted(byFavorite)),
    }));
  const matchedIds = ordered.flatMap((c) => (c.id ? [c.id] : []));
  const visibleIds = sections.flatMap(({ key, loose, folders }) =>
    [
      ...loose,
      ...folders.flatMap((folder) =>
        collapsedFolders.has(folderId(key, folder.name)) ? [] : folder.items,
      ),
    ].flatMap((c) => (c.id ? [c.id] : [])),
  );
  const selectedItems = items.filter((c) => c.id && checked.has(c.id));
  const deletableItems = selectedItems.filter((c) => !c.builtIn);
  const clearSelection = () => {
    setSelecting(false);
    setChecked(new Set());
    selectionAnchor.current = null;
  };
  const resetSelection = () => {
    setChecked(new Set());
    selectionAnchor.current = null;
  };
  const toggleChecked = (id: string, order: string[], range = false) => {
    if (busy) return;
    const anchor = selectionAnchor.current;
    selectionAnchor.current = id;
    setChecked((old) => {
      const next = new Set(old);
      const include = !next.has(id);
      const first = range && anchor ? order.indexOf(anchor) : -1;
      const last = order.indexOf(id);
      const ids =
        first >= 0 && last >= 0
          ? order.slice(Math.min(first, last), Math.max(first, last) + 1)
          : [id];
      for (const key of ids) {
        if (include) next.add(key);
        else next.delete(key);
      }
      return next;
    });
  };
  const selection: CardSelection | undefined = selectMode
    ? {
        checked,
        busy,
        toggle: (id, range) => toggleChecked(id, visibleIds, range),
      }
    : undefined;
  const bulkAct = async (action: CollectionBulkAction) => {
    const targets = action === "delete" ? deletableItems : selectedItems;
    if (busy || !targets.length) return;
    setBusy(true);
    try {
      if (action === "delete" && !(await confirmCollectionDeletion(targets))) return;
      const failed = await runCollectionBulkAction(targets, action);
      setChecked(failed);
      selectionAnchor.current = null;
      if (action !== "rebuild") await collections.reload();
    } catch (e) {
      toast.error(t("That didn't work"), { description: errorMessage(e) });
    } finally {
      setBusy(false);
    }
  };
  const previewLabel = t("Collection preview");
  const select = (id?: string) => {
    const p = new URLSearchParams(params);
    p.delete("view");
    if (id) p.set("collection", id);
    else p.delete("collection");
    setParams(p);
  };
  const collectionContext: Record<string, string> = {};
  for (const key of ["fromLibrary", "page", "editing"] as const) {
    const value = params.get(key);
    if (value) collectionContext[key] = value;
  }
  const edit = (c: CollectionSpec, section?: "artwork") =>
    navigate(`/collections/${encodeURIComponent(c.id!)}${section ? `?section=${section}` : ""}`);
  const duplicate = (c: CollectionSpec) =>
    navigate(newCollectionHref(collectionContext), {
      state: {
        spec: {
          ...c,
          id: undefined,
          builtIn: false,
          addonSync: undefined,
          name: t("{name} (copy)", { name: c.name }),
          browseInApps: true,
        },
      },
    });
  const resetBuiltIn = async (c: CollectionSpec) => {
    if (!c.id || busy) return;
    setBusy(true);
    try {
      const reset = await api.resetEtherCollection(c.id);
      collections.setData((list) =>
        (list ?? []).map((item) =>
          item.id === reset.id ? { ...reset, favorite: item.favorite } : item,
        ),
      );
      toast.success(t("Ether’s default restored"));
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };
  const act = async (c: CollectionSpec, action: "rebuild" | "delete") => {
    if (!c.id || busy) return;
    setBusy(true);
    const progress = action === "rebuild" ? toast.loading(t("Rebuilding…")) : undefined;
    try {
      if (action === "delete") {
        if (!(await confirmCollectionDeletion([c]))) return;
        await api.deleteCollection(c.id);
        collections.setData((list) => (list ?? []).filter((x) => x.id !== c.id));
        toast.success(t("Collection deleted"));
      } else if (action === "rebuild") {
        const r = await api.rebuildCollection(c.id);
        collections.setData((list) =>
          (list ?? []).map((x) =>
            x.id === c.id ? { ...x, itemCount: r.itemCount, lastBuiltAt: r.lastBuiltAt } : x,
          ),
        );
        toast.success(t("Rebuilt"), {
          id: progress,
          description: tn(r.itemCount, "{name}: {count} title.", "{name}: {count} titles.", {
            name: c.name,
          }),
        });
      }
    } catch (e) {
      toast.error(t("That didn't work"), { id: progress, description: errorMessage(e) });
    } finally {
      setBusy(false);
    }
  };

  const renderPoster = (collection: CollectionSpec) => (
    <CollectionPoster
      key={collection.id}
      collection={collection}
      favorites={favorites}
      owner={collection.ownerUserId ? viewerName(collection.ownerUserId) : undefined}
      selected={selected?.id === collection.id}
      selection={selection}
      onSelect={select}
      onEditArtwork={() => edit(collection, "artwork")}
    />
  );

  return (
    <>
      <Workspace
        title={t("Collections")}
        actions={
          <>
            {!selectMode && (
              <>
                <Button variant="outline" size="sm" asChild>
                  <Link to="/collections/templates" state={collectionContext}>
                    <LayoutTemplate size={14} /> {t("Templates")}
                  </Link>
                </Button>
                <Button variant="outline" size="sm" onClick={() => setImportDrawer({ open: true })}>
                  <Puzzle size={14} /> {t("Import from Stremio")}
                </Button>
                <Button variant="outline" size="sm" onClick={() => setDescribe(true)}>
                  <Sparkles size={14} /> {t("Describe it")}
                </Button>
                <Button size="sm" onClick={() => navigate(newCollectionHref(collectionContext))}>
                  <Plus size={14} /> {t("New collection")}
                </Button>
              </>
            )}
          </>
        }
      >
        <div data-workspace-scroll="" className="app-scroll min-h-0 flex-1 overflow-y-auto">
          {selectMode && (
            <BulkBar
              count={selectedItems.length}
              busy={busy}
              label={t("Collection actions")}
              onClear={clearSelection}
            >
              <Button
                size="sm"
                variant="outline"
                disabled={busy || !selectedItems.length}
                onClick={() => void bulkAct("rebuild")}
              >
                <RefreshCw size={14} /> {t("Rebuild")}
              </Button>
              <Button
                size="sm"
                variant="outline"
                disabled={busy || !selectedItems.length}
                onClick={() =>
                  navigate(
                    selectedItems.length === 1
                      ? addToPageHref(selectedItems[0]!.id!)
                      : addCollectionsToPageHref(selectedItems.map((c) => c.id!)),
                  )
                }
              >
                <Plus size={14} /> {t("Add to a page…")}
              </Button>
              <Button
                size="sm"
                variant="destructive"
                disabled={busy || !deletableItems.length}
                onClick={() => void bulkAct("delete")}
              >
                <Trash2 size={14} /> {t("Delete")}
              </Button>
            </BulkBar>
          )}
          <PanelHead className="px-4 pt-3 sm:px-6">
            <div className="flex flex-wrap items-center gap-2 pb-3">
              <div className="relative min-w-44 flex-1 sm:max-w-xs">
                <Search
                  size={13}
                  className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-fg-subtle"
                  aria-hidden
                />
                <Input
                  type="search"
                  value={q}
                  disabled={selectMode && busy}
                  onChange={(e) => {
                    resetSelection();
                    setQ(e.currentTarget.value);
                    if (params.has("collection")) {
                      const next = new URLSearchParams(params);
                      next.delete("collection");
                      setParams(next, { replace: true });
                    }
                  }}
                  placeholder={t("Find a collection…")}
                  aria-label={t("Search collections")}
                  className="h-8 pl-7 text-sm"
                />
              </div>
              <ToolbarPicker
                ariaLabel={t("Collection visibility")}
                value={filter}
                disabled={selectMode && busy}
                onChange={(value) => {
                  resetSelection();
                  setFilter(value);
                }}
                options={[
                  { value: "all", label: t("All collections") },
                  { value: "shown", label: t("Shown in Collections") },
                  { value: "hidden", label: t("Hidden from Collections") },
                ]}
              />
              <Button
                variant={selectMode ? "secondary" : "outline"}
                size="sm"
                aria-pressed={selectMode}
                disabled={busy || !mine.length}
                onClick={() => (selectMode ? clearSelection() : setSelecting(true))}
              >
                <ListChecks size={14} /> {t("Select")}
              </Button>
              <Link
                to="/recommendations"
                className="ms-auto inline-flex items-center gap-2 text-xs font-medium text-fg-muted hover:text-primary"
              >
                {t("Place rows on Home Screens")} <ArrowRight size={13} />
              </Link>
            </div>
            {selectMode && (
              <label className="flex w-fit cursor-pointer items-center gap-2 pb-2 text-xs text-fg">
                <Checkbox
                  checked={matchedIds.length > 0 && selectedItems.length === matchedIds.length}
                  disabled={busy || matchedIds.length === 0}
                  ref={(el) => {
                    if (el)
                      el.indeterminate =
                        selectedItems.length > 0 && selectedItems.length < matchedIds.length;
                  }}
                  onChange={(e) => {
                    selectionAnchor.current = null;
                    setChecked(new Set(e.currentTarget.checked ? matchedIds : []));
                  }}
                />
                {t("Select all matches")}
              </label>
            )}
          </PanelHead>
          <div className={cn("space-y-6 p-4 sm:p-6", selectMode && "pb-40 sm:pb-24")}>
            {visibleDrafts.length ? (
              <section
                aria-label={t("Unsaved changes")}
                className="rounded-lg border border-dashed border-border-strong p-2.5"
              >
                <h2 className="mb-2 text-[11px] font-medium uppercase tracking-wide text-fg-subtle">
                  {t("Unsaved changes")}
                </h2>
                {visibleDrafts.map((d) => (
                  <div key={d.id} className="flex items-center gap-2 py-1">
                    <Link
                      to={`/collections/new?draft=${encodeURIComponent(d.id)}`}
                      className="min-w-0 flex-1 truncate text-xs font-medium text-fg hover:underline"
                    >
                      {d.draft.value.name || t("Untitled collection")}
                      <span className="block font-normal text-fg-subtle">
                        {relativeTime(d.draft.savedAt)}
                      </span>
                    </Link>
                    <Button
                      variant="ghost"
                      size="icon"
                      className="size-7"
                      aria-label={t("Discard unsaved changes to {name}", {
                        name: d.draft.value.name || t("Untitled"),
                      })}
                      onClick={() => {
                        clearDraft(draftKey("collection", d.id));
                        setDrafts((ds) => ds.filter((x) => x.id !== d.id));
                      }}
                    >
                      <Undo2 size={13} />
                    </Button>
                  </div>
                ))}
              </section>
            ) : null}
            {collections.error ? (
              <ErrorPanel error={collections.error} onRetry={() => void collections.reload()} />
            ) : !collections.data ? (
              <div role="status" aria-label={t("Loading collections")} className={POSTER_GRID}>
                {Array.from({ length: 5 }, (_, i) => (
                  <Skeleton key={i} className="aspect-[2/3] w-full rounded-lg" />
                ))}
              </div>
            ) : sections.length ? (
              <section className="space-y-7" aria-label={t("Collection posters")}>
                {sections.map(({ key, label, collections, loose, folders }) => (
                  <section key={key} className="space-y-4" aria-label={label}>
                    <div className="flex flex-wrap items-baseline justify-between gap-2">
                      <h2 className="text-sm font-semibold text-fg">{label}</h2>
                      <span className="text-xs text-fg-muted">
                        {tn(collections.length, "{count} collection", "{count} collections")}
                      </span>
                    </div>
                    {loose.length > 0 && <ul className={POSTER_GRID}>{loose.map(renderPoster)}</ul>}
                    {folders.map((folder) => {
                      const id = folderId(key, folder.name);
                      const collapsed = collapsedFolders.has(id);
                      return (
                        <section key={id} aria-label={folder.name} className="space-y-3">
                          <div className="flex items-center gap-2 rounded-lg border border-border bg-bg-subtle p-1">
                            <button
                              type="button"
                              aria-expanded={!collapsed}
                              onClick={() =>
                                setCollapsedFolders((prev) => {
                                  const next = new Set(prev);
                                  if (next.has(id)) next.delete(id);
                                  else next.add(id);
                                  return next;
                                })
                              }
                              className="flex min-w-0 flex-1 items-center gap-2 rounded-md p-2 text-left text-sm font-medium hover:bg-surface-hover"
                            >
                              {collapsed ? (
                                <ChevronRight size={14} aria-hidden />
                              ) : (
                                <ChevronDown size={14} aria-hidden />
                              )}
                              <Folder size={14} aria-hidden className="text-fg-muted" />
                              <span className="truncate">{folder.name}</span>
                              <span className="text-xs tabular-nums text-fg-muted">
                                {folder.count}
                              </span>
                              {folder.removed > 0 && (
                                <Badge variant="warning">
                                  {tn(folder.removed, "{count} removed", "{count} removed")}
                                </Badge>
                              )}
                            </button>
                            {folder.addonId && (
                              <Button
                                variant="ghost"
                                size="icon"
                                className="size-8"
                                aria-label={t("Manage {folder} import", { folder: folder.name })}
                                onClick={() =>
                                  setImportDrawer({ open: true, addonId: folder.addonId })
                                }
                              >
                                <RefreshCw size={14} />
                              </Button>
                            )}
                          </div>
                          {!collapsed && folder.items.length > 0 && (
                            <ul className={POSTER_GRID}>{folder.items.map(renderPoster)}</ul>
                          )}
                        </section>
                      );
                    })}
                  </section>
                ))}
              </section>
            ) : !visibleDrafts.length ? (
              <EmptyState
                title={t("No collections to show.")}
                description={
                  mine.length
                    ? undefined
                    : t(
                        "Start with a template, describe an idea, or build a collection from scratch.",
                      )
                }
                className="px-6 py-12"
                action={
                  mine.length ? undefined : (
                    <Button variant="outline" asChild>
                      <Link to="/collections/templates" state={collectionContext}>
                        <LayoutTemplate size={14} /> {t("Browse templates")}
                      </Link>
                    </Button>
                  )
                }
              />
            ) : null}
          </div>
        </div>
      </Workspace>
      {active && selected && !selectMode ? (
        <Drawer
          open
          onClose={() => select()}
          title={previewLabel}
          documentTitle={selected.name}
          size="2xl"
          bodyClassName="overflow-y-auto p-0"
        >
          <CollectionDetail
            key={selected.id}
            spec={selected}
            actions={
              <>
                <Button size="sm" onClick={() => edit(selected)}>
                  <Pencil size={14} /> {t("Edit collection")}
                </Button>
                <Button variant="outline" size="sm" onClick={() => edit(selected, "artwork")}>
                  <LayoutGrid size={14} /> {t("Artwork")}
                </Button>
                <AddToPageButton spec={selected} variant="button" />
                <PluginActionMenu
                  slot="actionMenu.collection"
                  recordId={String(selected.id)}
                  onRefresh={() => void collections.reload()}
                  label={t("Collection actions")}
                  items={[
                    {
                      key: "duplicate",
                      label: t("Duplicate"),
                      icon: Copy,
                      onSelect: () => duplicate(selected),
                    },
                    {
                      key: "rebuild",
                      label: t("Rebuild now"),
                      icon: RefreshCw,
                      disabled: busy,
                      onSelect: () => void act(selected, "rebuild"),
                    },
                    { key: "sep", separator: true as const },
                    ...(selected.builtIn && selected.id?.startsWith("ether-row-")
                      ? [
                          {
                            key: "reset-built-in",
                            label: t("Reset to Ether’s default"),
                            icon: Undo2,
                            disabled: busy,
                            onSelect: () => void resetBuiltIn(selected),
                          },
                        ]
                      : [
                          {
                            key: "delete",
                            label: t("Delete"),
                            icon: Trash2,
                            danger: true,
                            disabled: busy || selected.builtIn,
                            onSelect: () => void act(selected, "delete"),
                          },
                        ]),
                  ]}
                />
              </>
            }
          />
        </Drawer>
      ) : null}
      <DescribeDialog
        open={describe}
        onClose={() => setDescribe(false)}
        onSaved={(saved) =>
          navigate(`/collections/${encodeURIComponent(saved.id!)}`, {
            state: { savedCollection: saved.id, described: true },
          })
        }
      />
      <StremioImportDrawer
        open={importDrawer.open}
        initialAddonId={importDrawer.addonId}
        onClose={closeImportDrawer}
        onImported={() => void collections.reload()}
      />
    </>
  );
}

const POSTER_GRID = "grid grid-cols-[repeat(auto-fill,minmax(min(100%,9rem),1fr))] gap-x-4 gap-y-6";

function folderId(section: string, name: string) {
  return `${section}:${name.toLowerCase()}`;
}

function groupPosters(items: CollectionSpec[]) {
  const loose: CollectionSpec[] = [];
  const folders = new Map<
    string,
    { name: string; items: CollectionSpec[]; count: number; removed: number; addonId?: string }
  >();
  for (const item of items) {
    const name = item.folder?.trim();
    if (!name || item.favorite) loose.push(item);
    if (!name) continue;
    const key = name.toLowerCase();
    let folder = folders.get(key);
    if (!folder) {
      folder = { name, items: [], count: 0, removed: 0 };
      folders.set(key, folder);
    }
    folder.count++;
    if (item.addonSync?.removed) folder.removed++;
    folder.addonId ??= item.addonSync?.addonId;
    if (!item.favorite) folder.items.push(item);
  }
  return { loose, folders: [...folders.values()] };
}

function CollectionPoster({
  collection: c,
  favorites,
  owner,
  selected,
  selection,
  onSelect,
  onEditArtwork,
}: {
  collection: CollectionSpec;
  favorites: FavoriteControls;
  owner?: string;
  selected: boolean;
  selection?: CardSelection;
  onSelect: (id: string) => void;
  onEditArtwork: () => void;
}) {
  return (
    <li className="group relative min-w-0">
      {selection && (
        <label className="absolute end-2 top-2 z-10 grid size-8 cursor-pointer place-items-center rounded-md bg-surface shadow-sm">
          <CollectionCheckbox collection={c} selection={selection} />
        </label>
      )}
      <button
        type="button"
        aria-label={
          selection
            ? t("Select {name}", { name: c.name })
            : t("Open {name} preview", { name: c.name })
        }
        aria-current={!selection && selected ? "true" : undefined}
        aria-pressed={selection ? selection.checked.has(c.id!) : undefined}
        tabIndex={selection ? -1 : undefined}
        disabled={selection?.busy}
        onClick={(e) => (selection ? selection.toggle(c.id!, e.shiftKey) : onSelect(c.id!))}
        className="block w-full rounded-lg text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60"
      >
        <div
          className={cn(
            "relative aspect-[2/3] overflow-hidden rounded-lg ring-1 ring-border transition group-hover:ring-primary/50",
            (selection ? selection.checked.has(c.id!) : selected) && "ring-2 ring-primary",
          )}
        >
          <Artwork
            src={api.artworkUrl(c.id!, 450, [c.updatedAt, c.lastBuiltAt].filter(Boolean).join("-"))}
            alt={t("{name} collection poster", { name: c.name })}
            title={c.name}
            className="size-full"
          />
        </div>
        <span className="mt-2 block truncate text-sm font-medium text-fg">{c.name}</span>
        <span className="mt-0.5 block text-xs text-fg-muted">
          {collectionStatus(c)}
          {c.updates ? null : ` · ${mediaLabel(c)}`}
          {owner ? ` · ${owner}` : null}
        </span>
        {c.updates && c.description ? (
          <span className="mt-1 block truncate text-xs text-fg-muted">{t(c.description)}</span>
        ) : null}
        {c.addonSync?.removed && (
          <span className="mt-1 block text-xs text-warning">{t("Removed from add-on")}</span>
        )}
      </button>
      <Button
        variant="outline"
        size="icon"
        className={cn(
          "absolute start-2 top-2 size-8 bg-surface shadow-sm",
          c.favorite && "text-primary",
        )}
        aria-label={c.favorite ? t("Remove from favorites") : t("Add to favorites")}
        aria-disabled={favorites.pending.has(c.id!)}
        onClick={() => favorites.toggle(c)}
      >
        <Heart size={15} className={c.favorite ? "fill-current" : undefined} aria-hidden />
      </Button>
      {!selection && (
        <Button
          variant="ghost"
          size="sm"
          className="mt-1 h-7 px-0 text-xs text-fg-muted"
          aria-label={t("Customise {name} artwork", { name: c.name })}
          onClick={onEditArtwork}
        >
          <Pencil size={12} /> {t("Customise artwork")}
        </Button>
      )}
    </li>
  );
}

function mediaLabel(c: CollectionSpec) {
  return c.mediaType === "show"
    ? t("TV shows")
    : c.mediaType === "mixed"
      ? t("Movies & TV")
      : t("Movies");
}
