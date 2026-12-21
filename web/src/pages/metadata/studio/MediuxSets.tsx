import { Badge, Button, Checkbox, Spinner, Switch, Textarea, cn } from "@braedonsaunders/appkit-ui";
import { AlertTriangle, ChevronRight, RotateCcw, Search } from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { ErrorPanel, MutationError } from "../../../components/feedback";
import { t, tn } from "../../../i18n";
import { useLocale } from "../../../i18n/react";
import { ApiError } from "../../../lib/api";
import { useAsync, useDebouncedValue } from "../../../lib/hooks";
import {
  MEDIUX_GROUPS,
  ambiguousSetTypes,
  applicationSetKey,
  assetSlot,
  currentApplications,
  isPastedSet,
  mediuxApi,
  onePerSlot,
  parseSetFilter,
  type MediuxApplication,
  type MediuxAsset,
  type MediuxAssetKind,
  type MediuxAssetStatus,
  type MediuxConflict,
  type MediuxPreview,
  type MediuxSetCard,
  type MediuxSetType,
} from "../../../lib/mediux";
import { MediuxThumbnail, MediuxThumbnailScope } from "./MediuxThumbnail";

/**
 * A card in the list. `viewKey` separates cards that share no MediUX set:
 * each pasted YAML preview and each pasted YAML application stands alone.
 */
type SetCard = MediuxSetCard & { viewKey?: string };

/** A set card's identity in the list: imported and browsed cards share it. */
const cardKey = (card: SetCard) => card.viewKey ?? `${card.setType}:${card.setId}`;

function groupLabel(kind: MediuxAssetKind, count?: number): string {
  switch (kind) {
    case "poster":
      return t("Poster");
    case "backdrop":
      return t("Backdrop");
    case "logo":
      return t("ClearLogo");
    case "season_poster":
      return count == null
        ? t("Season Posters")
        : t("Season Posters ({count})", { count: String(count) });
    case "title_card":
      return count == null
        ? t("Episode Title Cards")
        : t("Episode Title Cards ({count})", { count: String(count) });
    case "collection_poster":
      return count == null
        ? t("Movie posters")
        : t("Movie posters ({count})", { count: String(count) });
  }
}

function setTypeLabel(type: MediuxSetType): string {
  return {
    movie: t("Movie set"),
    show: t("Show set"),
    collection: t("Collection set"),
    boxset: t("Boxset"),
  }[type];
}

function reasonLabel(reason: string | undefined): string {
  switch (reason) {
    case "not_in_library":
      return t("Not in your library");
    case "ambiguous_target":
      return t("Matches more than one item");
    case "edited_after":
      return t("Changed since this set was applied");
    case "pasted":
      return t("From pasted YAML");
    default:
      return t("Can't be applied here");
  }
}

function MediuxLoadError({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  const unreachable = error instanceof ApiError && error.code === "upstream_unavailable";
  return (
    <ErrorPanel
      error={error}
      messageAsTitle={unreachable}
      retryLabel={unreachable ? t("Retry") : undefined}
      onRetry={onRetry}
    />
  );
}

const absentFromCatalogue = (asset: MediuxAsset) => asset.reason === "not_in_library";

/** Chips for a collapsed card, from the card's own counts (before any preview loads). */
function countChips(card: MediuxSetCard): string[] {
  const c = card.counts ?? {};
  const chips: string[] = [];
  if (c.poster) chips.push(t("Poster"));
  if (c.backdrop) chips.push(t("Backdrop"));
  if (c.seasonPosters) chips.push(tn(c.seasonPosters, "{count} Season", "{count} Seasons"));
  if (c.titleCards) chips.push(tn(c.titleCards, "{count} Title Card", "{count} Title Cards"));
  if (c.collectionPosters)
    chips.push(tn(c.collectionPosters, "{count} Movie Poster", "{count} Movie Posters"));
  if (c.logo) chips.push(t("ClearLogo"));
  return chips;
}

/**
 * Default picks for a fresh preview: every eligible image except the
 * ClearLogo, one per slot, so two images never race for the same place.
 */
function defaultSelection(preview: MediuxPreview, app?: MediuxApplication): Set<string> {
  if (app) {
    const selected = appliedSelection(preview, app);
    if (selected.size) return selected;
  }
  return onePerSlot(
    preview.assets,
    preview.assets.filter((a) => a.allowed && a.kind !== "logo").map((a) => a.id),
  );
}

function appliedSelection(preview: MediuxPreview, app: MediuxApplication): Set<string> {
  const applied = new Set(app.assets.filter((a) => a.status === "applied").map((a) => a.assetId));
  return onePerSlot(
    preview.assets,
    preview.assets.filter((a) => a.allowed && applied.has(a.id)).map((a) => a.id),
  );
}

/** The owner's choices carried onto a newer preview of the same set. */
function keepSelection(preview: MediuxPreview, selected: Set<string>): Set<string> {
  return new Set(preview.assets.filter((a) => a.allowed && selected.has(a.id)).map((a) => a.id));
}

/** A pasted-YAML application can't be previewed again; show what it applied. */
function assetsFromApplication(app: MediuxApplication): MediuxAsset[] {
  return app.assets.map((a) => ({
    id: a.assetId,
    setId: app.setId,
    kind: a.kind,
    targetKey: a.targetKey,
    targetLabel: a.targetLabel,
    imageUrl: a.imageUrl,
    allowed: false,
    reason: "pasted",
    applied: a.status === "applied",
  }));
}

function cardFromApplication(app: MediuxApplication): SetCard {
  return {
    viewKey: isPastedSet(app.setId) ? applicationSetKey(app) : undefined,
    setId: app.setId,
    setType: app.setType,
    title: app.title,
    creator: app.creator,
    dateUpdated: app.dateUpdated,
    counts: {},
    application: { id: app.id, autoSync: app.autoSync, skipTitleOverlays: app.skipTitleOverlays },
  };
}

type Expanded = {
  key: string;
  card: SetCard;
  preview: MediuxPreview | null;
  /**
   * The preview can't be applied any more: it was used, or the artwork it was
   * checked against has changed. It stays on screen until a fresh one loads.
   */
  stale?: boolean;
  error: unknown;
  loading: boolean;
  selected: Set<string>;
  autoSync: boolean;
  skipTitleOverlays: boolean;
};

/**
 * MediUX Sets tab of the Title artwork drawer: browse or import a set, choose
 * the images to apply, and restore what was there before. Footer actions are
 * portalled into the drawer footer so they sit where every drawer's actions do.
 */
export function MediuxSets({
  targetKey,
  importOpen,
  onImportOpenChange,
  footer,
  onApplied,
}: {
  targetKey: string;
  importOpen: boolean;
  onImportOpenChange: (open: boolean) => void;
  footer: HTMLElement | null;
  onApplied: () => void;
}) {
  const filterId = useId();
  const [filter, setFilter] = useState("");
  const debounced = useDebouncedValue(filter, 250);
  const query = useMemo(() => parseSetFilter(debounced), [debounced]);
  const [extra, setExtra] = useState<MediuxSetCard[]>([]);
  const [cursor, setCursor] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [expanded, setExpanded] = useState<Expanded | null>(null);
  const [busy, setBusy] = useState<null | "apply" | "revert" | "sync">(null);
  const [actionError, setActionError] = useState<unknown>(null);
  const [notice, setNotice] = useState<{ message: string; detail?: string } | null>(null);
  const [conflicts, setConflicts] = useState<MediuxConflict[]>([]);
  const [imported, setImported] = useState<SetCard[]>([]);

  const sets = useAsync(
    async (signal) => {
      const res = await mediuxApi.sets({ targetKey, sort: "popular", ...query }, signal);
      return res;
    },
    [targetKey, query.q, query.creator, query.language],
    targetKey,
  );
  const apps = useAsync(
    async (signal) => (await mediuxApi.applications(targetKey, signal)) ?? [],
    [targetKey],
    targetKey,
  );

  useEffect(() => {
    setExtra([]);
    setCursor(sets.data?.nextCursor ?? null);
  }, [sets.data]);

  useEffect(() => {
    setExpanded(null);
    setImported([]);
    setActionError(null);
    setNotice(null);
    setConflicts([]);
  }, [targetKey]);

  // One current record per set: reapplying creates newer records, and fully
  // restored ones must not read as Applied.
  const appBySet = useMemo(() => currentApplications(apps.data ?? []), [apps.data]);

  // Applied sets first (they are this title's state), then imports, then browse results.
  const cards = useMemo(() => {
    const seen = new Set<string>();
    const out: MediuxSetCard[] = [];
    const push = (card: SetCard) => {
      const key = cardKey(card);
      if (seen.has(key)) return;
      seen.add(key);
      const app = appBySet.get(key);
      // The current record decides; a browse result's own flag may be stale.
      out.push({
        ...card,
        application: app
          ? { id: app.id, autoSync: app.autoSync, skipTitleOverlays: app.skipTitleOverlays }
          : undefined,
      });
    };
    for (const app of appBySet.values()) {
      const browsed = [...imported, ...(sets.data?.sets ?? []), ...extra].find(
        (c) => cardKey(c) === applicationSetKey(app),
      );
      push(browsed ?? cardFromApplication(app));
    }
    for (const card of imported) push(card);
    for (const card of sets.data?.sets ?? []) push(card);
    for (const card of extra) push(card);
    return out;
  }, [apps.data, appBySet, imported, sets.data, extra]);

  const previewCtl = useRef<AbortController | null>(null);
  const openCard = (
    card: SetCard,
    input?: { input: string; setType?: MediuxSetType },
    known?: MediuxPreview,
  ) => {
    const key = cardKey(card);
    setNotice(null);
    if (expanded?.key === key && !known) {
      setExpanded(null);
      return;
    }
    previewCtl.current?.abort();
    const app = appBySet.get(key);
    setActionError(null);
    setConflicts([]);
    const base: Expanded = {
      key,
      card,
      preview: known ?? null,
      error: null,
      loading: !known,
      selected: known ? defaultSelection(known, app) : new Set(),
      autoSync: app ? app.autoSync && app.syncAvailable : true,
      skipTitleOverlays: app ? app.skipTitleOverlays : true,
    };
    if (known && !known.syncAvailable) base.autoSync = false;
    // Pasted YAML isn't stored: there is no set to preview again ("0" is not a set).
    const pasted = isPastedSet(card.setId) && !input;
    if (pasted) {
      base.loading = false;
      base.autoSync = false;
    }
    setExpanded(base);
    if (known || pasted) return;
    loadPreview(
      key,
      { input: input?.input ?? card.setId, setType: input?.setType ?? card.setType },
      (preview) => defaultSelection(preview, app),
    );
  };
  const loadPreview = (
    key: string,
    source: { input: string; setType?: MediuxSetType },
    select: (preview: MediuxPreview, selected: Set<string>) => Set<string>,
  ) => {
    previewCtl.current?.abort();
    const ctl = new AbortController();
    previewCtl.current = ctl;
    mediuxApi
      .preview({ targetKey, ...source }, ctl.signal)
      .then((preview) => {
        if (ctl.signal.aborted) return;
        setExpanded((cur) =>
          cur?.key === key
            ? {
                ...cur,
                preview,
                stale: false,
                loading: false,
                selected: select(preview, cur.selected),
                autoSync: preview.syncAvailable ? cur.autoSync : false,
              }
            : cur,
        );
      })
      .catch((error) => {
        if (ctl.signal.aborted) return;
        setExpanded((cur) => (cur?.key === key ? { ...cur, error, loading: false } : cur));
      });
  };
  useEffect(() => () => previewCtl.current?.abort(), []);

  // The card open right now, for actions that finish after it changed.
  const openKey = useRef<string | null>(null);
  openKey.current = expanded?.key ?? null;

  /**
   * A preview ID is good for one apply, and only while the artwork it was
   * checked against stands. After either changes, get a new one for the set
   * and reconcile the picks for the action. A pasted YAML card becomes a
   * record of the applied images.
   */
  const renewPreview = (
    { key, card }: Expanded,
    select: (preview: MediuxPreview, selected: Set<string>) => Set<string> = keepSelection,
  ) => {
    if (isPastedSet(card.setId) || openKey.current !== key) return;
    setExpanded((cur) =>
      cur?.key === key
        ? {
            ...cur,
            stale: true,
            selected: cur.preview ? select(cur.preview, cur.selected) : cur.selected,
          }
        : cur,
    );
    loadPreview(key, { input: card.setId, setType: card.setType }, select);
  };

  const loadMore = async () => {
    if (!cursor) return;
    setLoadingMore(true);
    try {
      const res = await mediuxApi.sets({ targetKey, sort: "popular", ...query, cursor });
      setExtra((cur) => [...cur, ...(res.sets ?? [])]);
      setCursor(res.nextCursor ?? null);
    } catch (e) {
      setActionError(e);
    } finally {
      setLoadingMore(false);
    }
  };

  const expandedApp = expanded ? appBySet.get(expanded.key) : undefined;

  const refreshAfter = (app: MediuxApplication) => {
    // A pasted preview becomes its application's own card once applied.
    if (expanded?.preview && isPastedSet(expanded.card.setId)) {
      const viewKey = applicationSetKey(app);
      setImported((cur) => cur.filter((c) => cardKey(c) !== expanded.key));
      setExpanded((cur) =>
        cur?.key === expanded.key
          ? { ...cur, key: viewKey, card: { ...cur.card, viewKey }, preview: null, autoSync: false }
          : cur,
      );
    }
    // Newest first, as the server lists them.
    apps.setData((prev) =>
      prev?.some((a) => a.id === app.id)
        ? prev.map((a) => (a.id === app.id ? app : a))
        : [app, ...(prev ?? [])],
    );
    void apps.reload();
    onApplied();
  };

  const apply = async () => {
    if (!expanded?.preview || expanded.stale) return;
    setBusy("apply");
    setActionError(null);
    setNotice(null);
    setConflicts([]);
    try {
      const res = await mediuxApi.apply({
        previewId: expanded.preview.previewId,
        assetIds: [...expanded.selected],
        autoSync: expanded.autoSync,
        skipTitleOverlays: expanded.skipTitleOverlays,
      });
      refreshAfter(res.application);
      renewPreview(expanded);
      setNotice({
        message: t("MediUX set applied"),
        detail: t("by {creator}", { creator: expanded.card.creator.username }),
      });
    } catch (e) {
      const list = conflictList(e);
      if (list.length) {
        setConflicts(list);
        // Leave changed images unticked: replacing them takes a deliberate choice.
        const changed = new Set(list.map((c) => c.assetId));
        renewPreview(
          expanded,
          (preview, selected) =>
            new Set([...keepSelection(preview, selected)].filter((id) => !changed.has(id))),
        );
      }
      setActionError(e);
    } finally {
      setBusy(null);
    }
  };

  const revert = async (assetIds?: string[]) => {
    if (!expandedApp) return;
    setBusy("revert");
    setActionError(null);
    setNotice(null);
    try {
      const res = await mediuxApi.revert(expandedApp.id, assetIds);
      setConflicts(res.conflicts ?? []);
      refreshAfter(res.application);
      if (expanded) {
        const select = assetIds?.length
          ? (preview: MediuxPreview) => appliedSelection(preview, res.application)
          : keepSelection;
        renewPreview(expanded, select);
      }
      setNotice({
        message: tn(res.restored, "Restored {count} image", "Restored {count} images"),
        detail: res.conflicts?.length
          ? tn(
              res.conflicts.length,
              "{count} image changed since and was kept",
              "{count} images changed since and were kept",
            )
          : undefined,
      });
    } catch (e) {
      setActionError(e);
    } finally {
      setBusy(null);
    }
  };

  const syncNow = async () => {
    if (!expandedApp) return;
    setBusy("sync");
    setActionError(null);
    setNotice(null);
    try {
      const res = await mediuxApi.sync(expandedApp.id);
      setConflicts(res.conflicts ?? []);
      refreshAfter(res.application);
      if (expanded) renewPreview(expanded, (preview) => appliedSelection(preview, res.application));
      setNotice({
        message: res.changed
          ? tn(res.changed, "{count} new image from MediUX", "{count} new images from MediUX")
          : t("Already up to date"),
      });
    } catch (e) {
      setActionError(e);
    } finally {
      setBusy(null);
    }
  };

  const updateApp = async (patch: { autoSync?: boolean; skipTitleOverlays?: boolean }) => {
    setExpanded((cur) => (cur ? { ...cur, ...patch } : cur));
    if (!expandedApp) return;
    try {
      const res = await mediuxApi.update(expandedApp.id, patch);
      refreshAfter(res.application);
    } catch (e) {
      setExpanded((cur) =>
        cur
          ? {
              ...cur,
              autoSync: expandedApp.autoSync,
              skipTitleOverlays: expandedApp.skipTitleOverlays,
            }
          : cur,
      );
      setActionError(e);
    }
  };

  const footerButtons = (
    <div className="flex w-full flex-wrap items-center justify-between gap-2">
      <Button
        variant="outline"
        disabled={!expandedApp || busy != null}
        onClick={() => void revert()}
      >
        <RotateCcw size={14} aria-hidden="true" />
        {busy === "revert" ? t("Restoring…") : t("Revert set")}
      </Button>
      <div className="flex flex-wrap gap-2">
        {expandedApp ? (
          <Button
            variant="outline"
            disabled={!expandedApp.syncAvailable || busy != null}
            onClick={() => void syncNow()}
          >
            {busy === "sync" ? t("Checking…") : t("Sync now")}
          </Button>
        ) : null}
        <Button
          disabled={
            !expanded?.preview ||
            expanded.stale ||
            expanded.error != null ||
            expanded.selected.size === 0 ||
            busy != null
          }
          onClick={() => void apply()}
        >
          {busy === "apply" ? t("Applying…") : t("Apply set")}
        </Button>
      </div>
    </div>
  );

  const content = (
    <div className="space-y-3">
      {importOpen ? (
        <ImportPanel
          targetKey={targetKey}
          onCancel={() => onImportOpenChange(false)}
          onPreview={(preview, input) => {
            onImportOpenChange(false);
            const card: SetCard = isPastedSet(preview.set.setId)
              ? { ...preview.set, viewKey: `yaml:preview:${preview.previewId}` }
              : preview.set;
            setImported((cur) => [card, ...cur.filter((c) => cardKey(c) !== cardKey(card))]);
            openCard(card, input, preview);
          }}
        />
      ) : null}

      <div className="relative">
        <label htmlFor={filterId} className="sr-only">
          {t("Filter MediUX sets")}
        </label>
        <Search
          size={14}
          aria-hidden="true"
          className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-fg-subtle"
        />
        <input
          id={filterId}
          type="search"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          placeholder={t("Filter by creator, language, textless…")}
          className="h-9 w-full rounded-lg border border-border bg-surface pl-8 pr-3 text-sm text-fg shadow-xs placeholder:text-fg-subtle focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
        />
      </div>

      {actionError && !(actionError instanceof ApiError && actionError.code === "edited_after") ? (
        <MutationError error={actionError} />
      ) : null}
      {conflicts.length ? (
        <p
          role="alert"
          className="flex items-start gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-fg"
        >
          <AlertTriangle size={14} className="mt-0.5 shrink-0 text-amber-500" aria-hidden="true" />
          {tn(
            conflicts.length,
            "{count} image changed after you previewed it. Nothing was overwritten; review the marked image and try again.",
            "{count} images changed after you previewed them. Nothing was overwritten; review the marked images and try again.",
          )}
        </p>
      ) : null}

      {sets.error && !cards.length ? (
        <MediuxLoadError error={sets.error} onRetry={() => void sets.reload()} />
      ) : sets.loading && !cards.length ? (
        <div className="py-10 text-center">
          <Spinner size={20} label={t("Loading MediUX sets")} />
        </div>
      ) : !cards.length ? (
        <p className="py-8 text-center text-sm text-fg-muted">
          {debounced.trim()
            ? t("No MediUX sets match this filter.")
            : t("MediUX has no sets for this title yet.")}
        </p>
      ) : (
        <ul className="space-y-2" aria-label={t("MediUX sets")}>
          {cards.map((card) => {
            const key = cardKey(card);
            const open = expanded?.key === key;
            return (
              <li key={key}>
                {open && expanded ? (
                  <ExpandedSet
                    card={card}
                    state={expanded}
                    app={expandedApp}
                    conflicts={conflicts}
                    busy={busy != null}
                    onCollapse={() => {
                      setExpanded(null);
                      setNotice(null);
                    }}
                    onRetry={() => {
                      setExpanded({ ...expanded, error: null, loading: true });
                      loadPreview(
                        key,
                        { input: card.setId, setType: card.setType },
                        expanded.preview
                          ? keepSelection
                          : (preview) => defaultSelection(preview, expandedApp),
                      );
                    }}
                    onSelect={(selected) =>
                      setExpanded((cur) => (cur ? { ...cur, selected } : cur))
                    }
                    onAutoSync={(autoSync) => void updateApp({ autoSync })}
                    onSkipTitles={(skipTitleOverlays) => void updateApp({ skipTitleOverlays })}
                    onRevertAsset={(id) => void revert([id])}
                  />
                ) : (
                  <CollapsedSet card={card} onOpen={() => openCard(card)} />
                )}
              </li>
            );
          })}
        </ul>
      )}

      {cursor ? (
        <div className="flex justify-center">
          <Button variant="ghost" size="sm" disabled={loadingMore} onClick={() => void loadMore()}>
            {loadingMore ? t("Loading…") : t("Show more sets")}
          </Button>
        </div>
      ) : null}

      {footer
        ? createPortal(
            <div className="w-full">
              <div role="status" aria-atomic="true" className="text-xs text-fg-muted">
                {notice ? (
                  <p className="pb-2">
                    <span className="font-medium text-fg">{notice.message}</span>
                    {notice.detail ? <span> · {notice.detail}</span> : null}
                  </p>
                ) : null}
              </div>
              {footerButtons}
            </div>,
            footer,
          )
        : null}
    </div>
  );
  return <MediuxThumbnailScope>{content}</MediuxThumbnailScope>;
}

function conflictList(e: unknown): MediuxConflict[] {
  if (!(e instanceof ApiError) || e.status !== 409) return [];
  const details = (e.body as { error?: { details?: { conflicts?: unknown } } } | null)?.error
    ?.details?.conflicts;
  return Array.isArray(details)
    ? details.filter(
        (c): c is MediuxConflict =>
          typeof c === "object" && c !== null && typeof (c as MediuxConflict).assetId === "string",
      )
    : [{ assetId: "", reason: "edited_after" }];
}

function AppliedBadge({ application }: { application: MediuxSetCard["application"] }) {
  if (!application) return null;
  return (
    <Badge variant="success" className="shrink-0">
      {application.autoSync ? t("Applied · Auto-sync") : t("Applied")}
    </Badge>
  );
}

function CollapsedSet({ card, onOpen }: { card: SetCard; onOpen: () => void }) {
  return (
    <button
      type="button"
      aria-expanded={false}
      onClick={onOpen}
      className="flex w-full flex-wrap items-center gap-2 rounded-xl border border-border bg-surface px-4 py-3 text-left transition-colors hover:border-border-strong hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
    >
      <span className="text-sm text-fg-muted">
        {t("by")} <span className="font-semibold text-fg">{card.creator.username}</span>
      </span>
      <AppliedBadge application={card.application} />
      {card.setType === "collection" || card.setType === "boxset" ? (
        <Badge variant="info">{setTypeLabel(card.setType)}</Badge>
      ) : null}
      {card.textless ? <Badge variant="outline">{t("Textless")}</Badge> : null}
      {countChips(card).map((chip) => (
        <Badge key={chip} variant="outline" className="font-normal">
          {chip}
        </Badge>
      ))}
      <ChevronRight size={14} aria-hidden="true" className="ml-auto text-fg-subtle" />
    </button>
  );
}

function ExpandedSet({
  card,
  state,
  app,
  conflicts,
  busy,
  onCollapse,
  onRetry,
  onSelect,
  onAutoSync,
  onSkipTitles,
  onRevertAsset,
}: {
  card: SetCard;
  state: Expanded;
  app: MediuxApplication | undefined;
  conflicts: MediuxConflict[];
  busy: boolean;
  onCollapse: () => void;
  onRetry: () => void;
  onSelect: (selected: Set<string>) => void;
  onAutoSync: (on: boolean) => void;
  onSkipTitles: (on: boolean) => void;
  onRevertAsset: (assetId: string) => void;
}) {
  const { preview } = state;
  const headingId = useId();
  const pasted = isPastedSet(card.setId);
  const assets = preview?.assets ?? (pasted && app ? assetsFromApplication(app) : []);
  const groups = MEDIUX_GROUPS.map((kind) => ({
    kind,
    all: assets.filter((a) => a.kind === kind),
    allowed: assets.filter((a) => a.kind === kind && a.allowed),
  })).filter((g) => g.all.length > 0);
  const catalogueAssets = assets.filter((asset) => !absentFromCatalogue(asset));
  const thumbs = [
    catalogueAssets.find((a) => a.kind === "poster" || a.kind === "collection_poster"),
    catalogueAssets.find((a) => a.kind === "season_poster"),
    catalogueAssets.find((a) => a.kind === "title_card" || a.kind === "backdrop"),
  ].filter((asset): asset is MediuxAsset => Boolean(asset));
  const statusById = new Map(app?.assets.map((a) => [a.assetId, a.status]) ?? []);
  const conflictIds = new Set(conflicts.map((c) => c.assetId));
  const syncAvailable = preview
    ? preview.syncAvailable && (!app || app.syncAvailable)
    : (app?.syncAvailable ?? false);

  const toggleGroup = (ids: string[], on: boolean) => {
    const next = new Set(state.selected);
    for (const id of ids) {
      if (on) next.add(id);
      else next.delete(id);
    }
    onSelect(on ? onePerSlot(assets, next, state.selected) : next);
  };

  return (
    <section
      aria-labelledby={headingId}
      className="space-y-4 rounded-xl border border-primary/70 bg-surface p-4 shadow-sm ring-1 ring-primary/30"
    >
      <header className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          aria-expanded
          onClick={onCollapse}
          className="rounded text-left text-sm text-fg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
        >
          <span id={headingId}>
            {t("by")} <span className="font-semibold text-fg">{card.creator.username}</span>
          </span>
        </button>
        <AppliedBadge application={card.application} />
        {card.setType !== "show" && card.setType !== "movie" ? (
          <Badge variant="info">{setTypeLabel(card.setType)}</Badge>
        ) : null}
        <span className="ml-auto font-mono text-xs text-fg-subtle">
          {pasted ? t("Pasted YAML") : `#${card.setId}`}
        </span>
      </header>

      {thumbs.length ? (
        <div className="flex gap-2">
          {thumbs.slice(0, 3).map((thumb) => {
            const landscape = thumb.kind === "title_card" || thumb.kind === "backdrop";
            return (
              <figure
                key={thumb.id}
                className={cn(
                  "relative h-28 min-w-0 shrink overflow-hidden rounded-lg bg-bg-subtle sm:h-32",
                  landscape ? "aspect-video" : "aspect-[2/3]",
                )}
              >
                <MediuxThumbnail
                  src={thumb.imageUrl}
                  identity={thumb.id}
                  alt={thumb.targetLabel}
                  className="h-full w-full"
                  imgClassName="object-cover"
                />
                {thumb.kind !== "poster" && thumb.kind !== "collection_poster" ? (
                  <figcaption className="pointer-events-none absolute inset-x-0 bottom-0 bg-gradient-to-t from-black/80 to-transparent px-2 pb-1.5 pt-4 text-[11px] font-medium text-white">
                    {thumb.targetLabel}
                  </figcaption>
                ) : null}
              </figure>
            );
          })}
        </div>
      ) : null}

      {state.error ? <MediuxLoadError error={state.error} onRetry={onRetry} /> : null}
      {state.loading && !preview ? (
        <div className="py-4 text-center">
          <Spinner size={18} label={t("Loading set images")} />
        </div>
      ) : preview || !state.error ? (
        <>
          {pasted && !preview ? null : (
            <fieldset className="grid grid-cols-1 gap-x-4 gap-y-2.5 sm:grid-cols-2">
              <legend className="sr-only">{t("Images to apply")}</legend>
              {groups.map((g) => {
                const ids = g.allowed.map((a) => a.id);
                const picked = ids.filter((id) => state.selected.has(id)).length;
                const slots = new Set(g.allowed.map(assetSlot)).size;
                const plural =
                  g.kind === "season_poster" ||
                  g.kind === "title_card" ||
                  g.kind === "collection_poster";
                return (
                  <GroupCheckbox
                    key={g.kind}
                    label={groupLabel(g.kind, plural ? g.allowed.length : undefined)}
                    checked={picked > 0 && picked === slots}
                    indeterminate={picked > 0 && picked < slots}
                    disabled={ids.length === 0 || busy}
                    onChange={(on) => toggleGroup(ids, on)}
                  />
                );
              })}
            </fieldset>
          )}

          {pasted && !preview ? (
            <p className="text-xs text-fg-muted">
              {t("Pasted YAML isn't kept. Paste it again to change which images are applied.")}
            </p>
          ) : null}

          <AssetChooser
            assets={assets}
            currentRevision={preview?.previewId}
            previewStale={state.stale === true}
            selected={state.selected}
            statusById={statusById}
            conflictIds={conflictIds}
            busy={busy}
            canRevert={Boolean(app)}
            onSelect={onSelect}
            onRevert={onRevertAsset}
          />

          <div className="space-y-2.5 border-t border-border pt-3">
            <div className="flex items-center justify-between gap-3 text-sm text-fg">
              <label htmlFor={`${headingId}-sync`} className="cursor-pointer">
                {card.setType === "show" || card.setType === "boxset"
                  ? t("Auto-sync new seasons & episode cards")
                  : t("Auto-sync updates to this set")}
                {!syncAvailable ? (
                  <span className="block text-xs text-fg-muted">
                    {pasted
                      ? t("Pasted YAML can't be checked for new images.")
                      : t("This set can't be checked for new images.")}
                  </span>
                ) : null}
              </label>
              <Switch
                id={`${headingId}-sync`}
                checked={syncAvailable && state.autoSync}
                disabled={!syncAvailable || busy}
                onChange={(e) => onAutoSync(e.currentTarget.checked)}
              />
            </div>
            <div className="flex items-center justify-between gap-3 text-sm text-fg">
              <label htmlFor={`${headingId}-skip`} className="cursor-pointer">
                {t("Skip title/logo overlays on MediUX art")}
              </label>
              <Switch
                id={`${headingId}-skip`}
                checked={state.skipTitleOverlays}
                disabled={busy}
                onChange={(e) => onSkipTitles(e.currentTarget.checked)}
              />
            </div>
          </div>
        </>
      ) : null}
    </section>
  );
}

function GroupCheckbox({
  label,
  checked,
  indeterminate,
  disabled,
  onChange,
}: {
  label: string;
  checked: boolean;
  indeterminate: boolean;
  disabled: boolean;
  onChange: (on: boolean) => void;
}) {
  const ref = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = indeterminate;
  }, [indeterminate]);
  return (
    <label className={cn("flex items-center gap-2 text-sm text-fg", disabled && "opacity-60")}>
      <Checkbox
        ref={ref}
        checked={checked}
        disabled={disabled}
        aria-checked={indeterminate ? "mixed" : checked}
        onChange={(e) => onChange(e.currentTarget.checked)}
      />
      {label}
    </label>
  );
}

/** Per-image choice: every image in the set, by season, with what it replaces. */
function AssetChooser({
  assets,
  currentRevision,
  previewStale,
  selected,
  statusById,
  conflictIds,
  busy,
  canRevert,
  onSelect,
  onRevert,
}: {
  assets: MediuxAsset[];
  currentRevision?: string;
  previewStale: boolean;
  selected: Set<string>;
  statusById: Map<string, MediuxAssetStatus>;
  conflictIds: Set<string>;
  busy: boolean;
  canRevert: boolean;
  onSelect: (selected: Set<string>) => void;
  onRevert: (assetId: string) => void;
}) {
  const { locale } = useLocale();
  const [open, setOpen] = useState(false);
  const [showMissing, setShowMissing] = useState<Set<string>>(new Set());
  const panelId = useId();
  const sections = useMemo(() => {
    const out: { key: string; label: string; items: MediuxAsset[]; missing: MediuxAsset[] }[] = [];
    const add = (key: string, label: string, item: MediuxAsset) => {
      let s = out.find((x) => x.key === key);
      if (!s) out.push((s = { key, label, items: [], missing: [] }));
      (absentFromCatalogue(item) ? s.missing : s.items).push(item);
    };
    const sorted = [...assets].sort(
      (a, b) =>
        (a.seasonNumber ?? -1) - (b.seasonNumber ?? -1) ||
        (a.episodeNumber ?? -1) - (b.episodeNumber ?? -1),
    );
    for (const a of sorted) {
      if (a.kind === "season_poster" || a.kind === "title_card") {
        const n = a.seasonNumber ?? 0;
        add(`s${n}`, n === 0 ? t("Specials") : t("Season {number}", { number: String(n) }), a);
      } else if (a.kind === "collection_poster") add("movies", t("Movies"), a);
      else add("title", t("Title"), a);
    }
    return out;
  }, [assets, locale]);
  if (!assets.length || (assets.length === 1 && !absentFromCatalogue(assets[0]!))) return null;
  // Choosing an image replaces any other choice for the same slot.
  const toggle = (id: string) => {
    const next = new Set(selected);
    if (next.has(id)) next.delete(id);
    else {
      const asset = assets.find((a) => a.id === id);
      if (asset) {
        const slot = assetSlot(asset);
        for (const other of assets) if (assetSlot(other) === slot) next.delete(other.id);
      }
      next.add(id);
    }
    onSelect(next);
  };
  return (
    <div>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((v) => !v)}
        className="inline-flex items-center gap-1 rounded-md text-sm font-medium text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
      >
        <ChevronRight
          size={14}
          aria-hidden="true"
          className={cn("transition-transform", open && "rotate-90")}
        />
        {assets.every((a) => a.reason === "pasted")
          ? t("Applied images ({count})", { count: String(assets.length) })
          : t("Choose images ({selected} of {total})", {
              selected: String(selected.size),
              total: String(assets.filter((a) => a.allowed).length),
            })}
      </button>
      {open ? (
        <div id={panelId} className="mt-3 space-y-4">
          {sections.map((section) => {
            const missingOpen = showMissing.has(section.key);
            const missingId = `${panelId}-${section.key}-missing`;
            const tiles = (items: MediuxAsset[]) => (
              <ul className="grid grid-cols-4 gap-2 sm:grid-cols-6">
                {items.map((asset) => (
                  <AssetTile
                    key={asset.id}
                    asset={asset}
                    currentRevision={currentRevision}
                    previewStale={previewStale}
                    selected={selected.has(asset.id)}
                    status={statusById.get(asset.id)}
                    conflict={conflictIds.has(asset.id)}
                    busy={busy}
                    canRevert={canRevert}
                    onToggle={() => toggle(asset.id)}
                    onRevert={() => onRevert(asset.id)}
                  />
                ))}
              </ul>
            );
            return (
              <section key={section.key} aria-label={section.label} className="space-y-2">
                <h4 className="text-xs font-semibold uppercase tracking-wide text-fg-muted">
                  {section.label}
                </h4>
                {section.items.length ? tiles(section.items) : null}
                {section.missing.length ? (
                  <>
                    <button
                      type="button"
                      aria-expanded={missingOpen}
                      aria-controls={missingId}
                      className="rounded text-left text-xs text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
                      onClick={() =>
                        setShowMissing((prev) => {
                          const next = new Set(prev);
                          if (next.has(section.key)) next.delete(section.key);
                          else next.add(section.key);
                          return next;
                        })
                      }
                    >
                      {missingOpen
                        ? t("Hide {count} not in your library", {
                            count: String(section.missing.length),
                          })
                        : t("Show {count} not in your library", {
                            count: String(section.missing.length),
                          })}
                    </button>
                    <div id={missingId} hidden={!missingOpen}>
                      {missingOpen ? tiles(section.missing) : null}
                    </div>
                  </>
                ) : null}
              </section>
            );
          })}
        </div>
      ) : null}
    </div>
  );
}

function AssetTile({
  asset,
  currentRevision,
  previewStale,
  selected,
  status,
  conflict,
  busy,
  canRevert,
  onToggle,
  onRevert,
}: {
  asset: MediuxAsset;
  currentRevision?: string;
  previewStale: boolean;
  selected: boolean;
  status?: MediuxAssetStatus;
  conflict: boolean;
  busy: boolean;
  canRevert: boolean;
  onToggle: () => void;
  onRevert: () => void;
}) {
  const landscape =
    asset.kind === "title_card" || asset.kind === "backdrop" || asset.kind === "logo";
  const edited = conflict || status === "edited_after";
  const applied = status === undefined ? asset.applied : status === "applied";
  // Images of a pasted-YAML record: shown for restoring, not for choosing.
  const record = asset.reason === "pasted";
  return (
    <li className={cn("min-w-0 space-y-1", landscape && "col-span-2")}>
      <div
        className={cn(
          "relative block overflow-hidden rounded-lg border-2",
          record
            ? "border-transparent"
            : !asset.allowed
              ? "cursor-not-allowed border-transparent opacity-50"
              : selected
                ? "cursor-pointer border-primary"
                : "cursor-pointer border-transparent",
          edited && "border-amber-500",
        )}
        title={
          record
            ? undefined
            : !asset.allowed
              ? reasonLabel(asset.reason)
              : edited
                ? reasonLabel("edited_after")
                : undefined
        }
      >
        <MediuxThumbnail
          src={asset.imageUrl}
          identity={asset.id}
          alt={asset.targetLabel}
          className={landscape ? "aspect-video" : "aspect-[2/3]"}
          imgClassName={asset.kind === "logo" ? "object-contain" : "object-cover"}
        />
        {record ? null : (
          <label className="absolute inset-0 cursor-inherit">
            <Checkbox
              className="absolute left-1.5 top-1.5"
              checked={selected}
              disabled={!asset.allowed || busy}
              aria-label={t("Apply {image}", { image: asset.targetLabel })}
              onChange={onToggle}
            />
          </label>
        )}
      </div>
      <div className="flex min-w-0 flex-wrap items-start justify-between gap-x-2 gap-y-1">
        <p className="min-w-0 flex-1 basis-16 break-words text-[11px] text-fg-muted">
          {asset.targetLabel}
        </p>
        {!applied && !(previewStale && asset.applied) && asset.current?.imageUrl ? (
          <figure
            aria-label={t("Current image")}
            className="flex max-w-full items-center gap-1 rounded border border-border px-1 py-0.5"
          >
            <MediuxThumbnail
              src={asset.current.imageUrl}
              compact
              identity={`${currentRevision}:${asset.current.imageUrl}`}
              alt={t("Current image for {image}", { image: asset.targetLabel })}
              className={landscape ? "aspect-video w-9 shrink-0" : "aspect-[2/3] w-5 shrink-0"}
              imgClassName="object-cover"
            />
            <figcaption className="min-w-0 break-words text-[10px] leading-tight text-fg-muted">
              {t("Current")}
            </figcaption>
          </figure>
        ) : null}
      </div>
      {record ? (
        status === "reverted" ? (
          <p className="text-[11px] text-fg-subtle">{t("Restored")}</p>
        ) : null
      ) : !asset.allowed ? (
        <p className="text-[11px] text-fg-subtle">{reasonLabel(asset.reason)}</p>
      ) : edited ? (
        <p className="text-[11px] text-amber-600 dark:text-amber-400">
          {reasonLabel("edited_after")}
        </p>
      ) : null}
      {canRevert && status === "applied" ? (
        <button
          type="button"
          disabled={busy}
          onClick={onRevert}
          className="inline-flex items-center gap-1 rounded text-[11px] font-medium text-primary hover:underline disabled:opacity-50"
          aria-label={t("Restore previous {image}", { image: asset.targetLabel })}
        >
          <RotateCcw size={11} aria-hidden="true" />
          {t("Restore")}
        </button>
      ) : null}
    </li>
  );
}

/** "Import URL / YAML": a MediUX link, set or boxset ID, or a Kometa YAML export. */
function ImportPanel({
  targetKey,
  onCancel,
  onPreview,
}: {
  targetKey: string;
  onCancel: () => void;
  onPreview: (preview: MediuxPreview, input: { input: string; setType?: MediuxSetType }) => void;
}) {
  const id = useId();
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [choices, setChoices] = useState<MediuxSetType[] | null>(null);
  const submit = async (setType?: MediuxSetType) => {
    const input = value.trim();
    if (!input) return;
    setBusy(true);
    setError(null);
    try {
      const preview = await mediuxApi.preview({ targetKey, input, setType });
      setChoices(null);
      onPreview(preview, { input, setType });
    } catch (e) {
      const ambiguous = ambiguousSetTypes(e);
      if (ambiguous) setChoices(ambiguous);
      else setError(e);
    } finally {
      setBusy(false);
    }
  };
  return (
    <form
      className="space-y-2 rounded-xl border border-border bg-bg-subtle p-3"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <label htmlFor={id} className="block text-sm font-medium text-fg">
        {t("MediUX link, set ID, boxset ID or YAML")}
      </label>
      <Textarea
        id={id}
        autoFocus
        rows={3}
        value={value}
        onChange={(e) => {
          setValue(e.target.value);
          setChoices(null);
        }}
        placeholder="https://mediux.io/show-set/18492"
        className="font-mono text-xs"
      />
      {error ? <MutationError error={error} /> : null}
      {choices ? (
        <div role="group" aria-label={t("Which kind of set is this?")} className="space-y-1.5">
          <p className="text-xs text-fg-muted">
            {t("This ID matches more than one set. Pick one:")}
          </p>
          <div className="flex flex-wrap gap-2">
            {choices.map((type) => (
              <Button
                key={type}
                type="button"
                size="sm"
                variant="outline"
                disabled={busy}
                onClick={() => void submit(type)}
              >
                {setTypeLabel(type)}
              </Button>
            ))}
          </div>
        </div>
      ) : null}
      <div className="flex justify-end gap-2">
        <Button type="button" size="sm" variant="ghost" onClick={onCancel}>
          {t("Cancel")}
        </Button>
        <Button type="submit" size="sm" disabled={!value.trim() || busy}>
          {busy ? t("Loading…") : t("Preview set")}
        </Button>
      </div>
    </form>
  );
}
