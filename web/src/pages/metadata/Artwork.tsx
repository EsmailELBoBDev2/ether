import {
  Badge,
  Button,
  Checkbox,
  SearchSelect,
  Select,
  Spinner,
  Switch,
  cn,
  toast,
  type ContextMenuEntry,
} from "@braedonsaunders/appkit-ui";
import {
  Check,
  Folder,
  ImageIcon,
  Pin,
  Plus,
  RefreshCw,
  RotateCcw,
  SlidersHorizontal,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { ActionMenu } from "../../components/ActionMenu";
import { Artwork } from "../../components/Artwork";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel, MutationError } from "../../components/feedback";
import { ListInput } from "../../components/fields";
import { TitleSearch } from "../../components/pickers";
import { SaveBar, useDraft } from "../../components/SaveBar";
import { localized, t, tn } from "../../i18n";
import { searchSelectLabels } from "../../i18n/appkit-labels";
import { useLocale } from "../../i18n/react";
import { api, apiFetch, errorMessage } from "../../lib/api";
import type { TitleCard } from "../../lib/contract";
import { isPluginDescriptor, textOf, useRegistry } from "../../lib/extend";
import { useAsync, useDebouncedValue } from "../../lib/hooks";
import { blankSpec } from "../../lib/rules";
import { LANGUAGE_TAGS } from "../libraries/browser/CatalogPickers";
import { normalizePosters, posterPayload } from "../settings/PosterAccounts";
import { MetadataWorkspace } from "./MetadataWorkspace";
import {
  CLIENT_OPTIONS,
  STUDIO_PRESETS,
  applyPresetById,
  clientLabel,
  detectPresetId,
  explanationURL,
  formatCacheBytes,
  normalizeOverlays,
  resolveRuleSettings,
  type ArtworkExplanation,
  type ArtworkMode,
  type LogoSize,
  type OverlayCacheStats,
  type Overlays,
  type QualityStyle,
  type RatingLayout,
  type RatingPalette,
  type RibbonFinish,
  type RibbonShape,
  type StyleRule,
  type VignetteMode,
} from "./model";
import { PosterCanvas, type PreviewMode } from "./PosterCanvas";
import { PosterFolder } from "./PosterFolder";
import { PosterProviders } from "./PosterProviders";
import { StyleRuleDrawer, ruleDisplayName, ruleSummary } from "./StyleRuleDrawer";

type StudioSection = "presets" | "artwork" | "ratings" | "ribbons" | "badges" | "rules";

const DECK_SECTIONS = localized(() => [
  { key: "presets" as const, label: t("Presets") },
  { key: "artwork" as const, label: t("Artwork") },
  { key: "ratings" as const, label: t("Rating badges") },
  { key: "ribbons" as const, label: t("Ribbons") },
  { key: "badges" as const, label: t("Badges") },
  { key: "rules" as const, label: t("Rules") },
]);

function LayerExplanation({ layer }: { layer: ArtworkExplanation["layers"][number] }) {
  return (
    <>
      {layer.state !== "overflow" && (
        <p className={`metadata-layer-state is-${layer.state}`} title={layer.reason}>
          {layer.state === "ready" ? layer.labels.join(" · ") : layer.reason}
        </p>
      )}
      {layer.overflow?.length ? (
        <p className="metadata-layer-state is-unavailable">
          {t("No room on the poster for {badges}", { badges: layer.overflow.join(" · ") })}
        </p>
      ) : null}
    </>
  );
}

function displayLanguage(locale: string, code: string) {
  try {
    return new Intl.DisplayNames([locale], { type: "language" }).of(code) || code;
  } catch {
    return code;
  }
}

type PosterBadgeMeta = {
  key?: string;
  layerKey?: string;
  pluginName?: string;
};

function badgeSetAliases(pluginId: string, setKey: string): string[] {
  return [
    `${pluginId}:${setKey}`,
    `plugin:${pluginId}:${setKey}`,
    `${pluginId}/${setKey}`,
    `plugin:${pluginId}/${setKey}`,
  ];
}

function isBadgeSetDisabled(
  disabled: readonly string[] | undefined,
  pluginId: string,
  setKey: string,
): boolean {
  if (!disabled?.length) return false;
  const aliases = badgeSetAliases(pluginId, setKey);
  return disabled.some((entry) => aliases.includes(entry));
}

type Variant = { path: string; language?: string; tags?: string[] };
type Art = {
  posters: Variant[] | null;
  backdrops: Variant[] | null;
  pinnedPoster?: string;
  pinnedBackdrop?: string;
};

type ScopeOption = {
  value: string;
  label: string;
  library: string;
  client: string;
};

export function ArtworkSettings() {
  const { locale } = useLocale();
  const doc = useAsync(
    async () => normalizeOverlays(await apiFetch<Overlays>("/discovery/overlays/settings")),
    [],
  );
  const cacheStats = useAsync(
    async () => await apiFetch<OverlayCacheStats>("/discovery/overlays/cache"),
    [],
  );
  const libraries = useAsync(async () => {
    try {
      const res = await apiFetch<{ libraries?: { id: string; name: string }[] }>(
        "/libraries/list",
        { method: "POST", body: "{}" },
      );
      return (res.libraries ?? []).map((l) => l.name).filter(Boolean);
    } catch {
      return [] as string[];
    }
  }, []);
  const users = useAsync(() => api.users(), []);
  const posterBadgesRegistry = useRegistry<PosterBadgeMeta>("posterBadge");
  const { draft, setDraft, dirty, reset } = useDraft(doc.data);
  const [section, setSection] = useState<StudioSection>("presets");
  const [saving, setSaving] = useState(false);
  const [clearingCache, setClearingCache] = useState(false);
  const [error, setError] = useState<unknown>(null);

  // Use the same catalogue and image pipeline as the Collection Studio.
  // A bounded pool keeps refresh instant and avoids refetching the catalogue.
  const samples = useAsync(async (signal) => {
    const result = await api.previewCollection(
      { ...blankSpec("mixed"), name: "Artwork preview", limit: 60 },
      signal,
    );
    const titles = [
      ...new Map(
        (result.items ?? [])
          .filter((card) => card.poster && (card.type === "movie" || card.type === "show"))
          .map((card) => [card.key, card]),
      ).values(),
    ];
    for (let i = titles.length - 1; i > 0; i--) {
      const j = Math.floor(Math.random() * (i + 1));
      [titles[i], titles[j]] = [titles[j]!, titles[i]!];
    }
    return titles;
  }, []);

  const [pickedTitle, setPickedTitle] = useState<TitleCard | null>(null);
  const title = pickedTitle ?? samples.data?.[0] ?? null;
  const alternatives = (samples.data ?? []).filter((card) => card.key !== title?.key);
  const refreshTitle = () => {
    if (alternatives.length) {
      setPickedTitle(alternatives[Math.floor(Math.random() * alternatives.length)]!);
    }
  };

  const [lang, setLang] = useState("en");
  const languages = useMemo(() => {
    const options = [...new Set(LANGUAGE_TAGS.map((tag) => tag.split("-")[0]!))]
      .map((value) => ({ value, label: displayLanguage(locale, value) }))
      .sort((a, b) => a.label.localeCompare(b.label, locale));
    if (lang && !options.some((o) => o.value === lang)) {
      options.unshift({ value: lang, label: displayLanguage(locale, lang) });
    }
    return options;
  }, [locale, lang]);

  const [viewer, setViewer] = useState<number | null>(null);
  const [nonce, setNonce] = useState(0);
  const [mode, setMode] = useState<PreviewMode>("single");
  const previewToolbar = useRef<HTMLDivElement>(null);
  const [scopeKey, setScopeKey] = useState("default");

  // Drawers (records & rare actions)
  const [pinDrawerOpen, setPinDrawerOpen] = useState(false);
  const [pinning, setPinning] = useState<TitleCard | null>(null);
  const [folderDrawerOpen, setFolderDrawerOpen] = useState(false);
  const [ruleDrawerOpen, setRuleDrawerOpen] = useState(false);
  const [editingRule, setEditingRule] = useState<StyleRule | null>(null);

  const scopeOptions = useMemo<ScopeOption[]>(() => {
    const list: ScopeOption[] = [
      { value: "default", label: t("Default"), library: "", client: "" },
    ];
    const seen = new Set<string>(["|"]);
    for (const r of draft?.rules ?? []) {
      const lib = r.library?.trim() ?? "";
      const cli = r.client?.trim() ?? "";
      const key = `${lib}|${cli}`;
      if (seen.has(key)) continue;
      seen.add(key);
      list.push({
        value: `rule:${r.id}`,
        label: ruleDisplayName(r),
        library: lib,
        client: cli,
      });
    }
    for (const lib of libraries.data ?? []) {
      const key = `${lib}|`;
      if (seen.has(key)) continue;
      seen.add(key);
      list.push({ value: `lib:${lib}`, label: lib, library: lib, client: "" });
    }
    for (const cli of CLIENT_OPTIONS) {
      if (!cli.value) continue;
      const key = `|${cli.value}`;
      if (seen.has(key)) continue;
      seen.add(key);
      list.push({ value: `cli:${cli.value}`, label: cli.label, library: "", client: cli.value });
    }
    return list;
  }, [draft?.rules, libraries.data, locale]);

  const activeScope = scopeOptions.find((o) => o.value === scopeKey) ?? scopeOptions[0]!;

  const preview = useDebouncedValue(draft, 180);
  const previewUser = viewer ?? (users.data?.find((u) => u.isOwner) ?? users.data?.[0])?.id ?? null;

  const explanationRequest =
    title && preview && previewUser != null
      ? explanationURL(preview, title.key, previewUser, lang, nonce, {
          library: activeScope.library || undefined,
          client: activeScope.client || undefined,
        })
      : null;

  const explanation = useAsync(
    async (signal) => {
      if (!explanationRequest) return null;
      const report = await apiFetch<ArtworkExplanation>(explanationRequest, { signal });
      return { request: explanationRequest, report };
    },
    [explanationRequest],
  );

  // useAsync keeps old data during reloads. Never attribute a previous title's
  // or viewer's evidence to the newly selected preview, even before effects run.
  const explanationData =
    !explanation.loading && !explanation.error && explanation.data?.request === explanationRequest
      ? explanation.data?.report
      : null;

  const titleOptions = useMemo(() => {
    const map = new Map<string, TitleCard>();
    if (title) map.set(title.key, title);
    for (const card of samples.data ?? []) map.set(card.key, card);
    return [...map.values()].map((c) => ({
      value: c.key,
      label: c.year ? `${c.title} (${c.year})` : c.title,
    }));
  }, [title, samples.data]);

  if (doc.error) {
    return (
      <MetadataWorkspace
        aside={<ErrorPanel error={doc.error} onRetry={() => void doc.reload()} />}
        main={null}
      />
    );
  }
  if (!draft || !preview) {
    return (
      <MetadataWorkspace
        aside={<Spinner size={20} label={t("Loading artwork settings")} />}
        main={null}
      />
    );
  }

  const set = (patch: Partial<Overlays>) => setDraft({ ...draft, ...patch });
  const appearanceDisabled = !draft.enabled || saving;
  const activePresetId = detectPresetId(draft);
  const effectivePreview = resolveRuleSettings(preview, activeScope.library, activeScope.client);

  const pluginBadgeSets = posterBadgesRegistry.descriptors.filter(isPluginDescriptor).map((d) => {
    const pluginId = d.owner;
    const setKey = d.meta?.key || (d.id.includes("/") ? d.id.slice(d.id.indexOf("/") + 1) : d.id);
    const entryKey = `${pluginId}:${setKey}`;
    const layerKey = d.meta?.layerKey || `plugin:${pluginId}:${setKey}`;
    const setLabel = textOf(d.label) || setKey;
    const pluginName = d.meta?.pluginName || d.group || pluginId;
    return {
      pluginId,
      setKey,
      entryKey,
      layerKey,
      fullLabel: `${setLabel} · ${pluginName}`,
      hint: textOf(d.hint),
      enabled: !isBadgeSetDisabled(draft.disabledBadgeSets, pluginId, setKey),
    };
  });

  const toggleBadgeSet = (pluginId: string, setKey: string, checked: boolean) => {
    const aliases = new Set(badgeSetAliases(pluginId, setKey));
    const kept = (draft.disabledBadgeSets ?? []).filter((entry) => !aliases.has(entry));
    const nextDisabled = checked ? kept : [...kept, `${pluginId}:${setKey}`];
    set({ disabledBadgeSets: nextDisabled });
  };

  const upsertRule = (rule: StyleRule) => {
    const exists = draft.rules.some((r) => r.id === rule.id);
    const nextRules = exists
      ? draft.rules.map((r) => (r.id === rule.id ? rule : r))
      : [...draft.rules, rule];
    set({ rules: nextRules });
  };

  const deleteRule = (id: string) => {
    set({ rules: draft.rules.filter((r) => r.id !== id) });
    if (scopeKey === `rule:${id}`) setScopeKey("default");
  };

  const clearCache = async () => {
    setClearingCache(true);
    try {
      const nextStats = await apiFetch<OverlayCacheStats>("/discovery/overlays/cache", {
        method: "DELETE",
      });
      cacheStats.setData(nextStats);
      setNonce((n) => n + 1);
      toast.success(t("Rendered poster cache cleared"));
    } catch (e) {
      toast.error(t("Couldn't clear cache"), { description: errorMessage(e) });
    } finally {
      setClearingCache(false);
    }
  };

  const save = async () => {
    setSaving(true);
    setError(null);
    try {
      const next = await apiFetch<Overlays>("/discovery/overlays/settings", {
        method: "PUT",
        body: JSON.stringify(draft),
      });
      doc.setData(normalizeOverlays(next));
      setNonce((n) => n + 1);
      void cacheStats.reload();
      toast.success(t("Artwork settings saved"), {
        description: t("Clients pick up the new artwork automatically on next browse."),
      });
    } catch (e) {
      setError(e);
    } finally {
      setSaving(false);
    }
  };

  const menuItems: ContextMenuEntry[] = [
    {
      key: "pin-artwork",
      label: t("Pin artwork for title…"),
      icon: Pin,
      onSelect: () => {
        setPinning(title);
        setPinDrawerOpen(true);
      },
    },
    {
      key: "poster-folder",
      label: t("Poster folder…"),
      icon: Folder,
      onSelect: () => setFolderDrawerOpen(true),
    },
    {
      key: "reset-defaults",
      label: t("Reset to defaults"),
      icon: RotateCcw,
      disabled: saving,
      onSelect: () => setDraft(applyPresetById(draft, STUDIO_PRESETS[0]!.id)),
    },
  ];

  const layerFor = (key: string) =>
    explanationData?.layers.find((l) => l.key === key && l.state !== "off");

  return (
    <>
      <MetadataWorkspace
        fitPreview
        aside={
          <div className="metadata-artwork-controls">
            <Button
              size="sm"
              variant="ghost"
              className="self-end lg:hidden"
              onClick={() => previewToolbar.current?.scrollIntoView({ block: "start" })}
            >
              {t("Preview ↓")}
            </Button>
            <div className="metadata-enable">
              <div>
                <label htmlFor="overlay-enabled">{t("Ether posters")}</label>
              </div>
              <div className="flex shrink-0 items-center gap-2">
                <Switch
                  id="overlay-enabled"
                  aria-label={t("Ether posters")}
                  checked={draft.enabled}
                  disabled={saving}
                  onChange={(e) => set({ enabled: e.currentTarget.checked })}
                />
                <ActionMenu
                  items={menuItems}
                  variant="outline"
                  label={t("Poster studio actions")}
                />
              </div>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-x-2 text-sm text-fg-muted">
              <div className="flex flex-wrap items-baseline gap-x-2">
                <span>{t("Rendered cache")}</span>
                <span aria-live="polite" className="tabular-nums">
                  {cacheStats.data
                    ? formatCacheBytes(cacheStats.data.diskBytes + cacheStats.data.memoryBytes)
                    : "—"}
                </span>
              </div>
              <Button
                size="sm"
                variant="ghost"
                aria-label={clearingCache ? t("Clearing cache…") : t("Clear rendered cache")}
                disabled={clearingCache || cacheStats.loading}
                onClick={() => void clearCache()}
              >
                {clearingCache ? t("Clearing cache…") : t("Clear")}
              </Button>
            </div>

            <div className="md:hidden">
              <Select
                aria-label={t("Studio sections")}
                searchable={false}
                value={section}
                onChange={(event) => setSection(event.target.value as StudioSection)}
              >
                {DECK_SECTIONS.map((tab) => (
                  <option key={tab.key} value={tab.key}>
                    {tab.key === "rules" && draft.rules.length
                      ? `${tab.label} · ${draft.rules.length}`
                      : tab.label}
                  </option>
                ))}
              </Select>
            </div>
            <div
              className="metadata-deck-pills max-md:!hidden"
              role="tablist"
              aria-label={t("Studio sections")}
            >
              {DECK_SECTIONS.map((tab) => {
                const active = section === tab.key;
                const count =
                  tab.key === "rules" && draft.rules.length > 0 ? draft.rules.length : null;
                return (
                  <button
                    key={tab.key}
                    type="button"
                    role="tab"
                    aria-selected={active}
                    className={cn("metadata-deck-pill", active && "is-active")}
                    onClick={() => setSection(tab.key)}
                  >
                    <span>{tab.label}</span>
                    {count != null ? <span className="metadata-deck-count">{count}</span> : null}
                  </button>
                );
              })}
            </div>

            {section === "presets" ? (
              <section className="metadata-control-section" aria-label={t("Design presets")}>
                <div className="metadata-section-title">
                  <h3>{t("Preset")}</h3>
                  <span className="text-[11px] text-fg-muted">
                    {activePresetId
                      ? STUDIO_PRESETS.find((p) => p.id === activePresetId)?.name
                      : t("Custom")}
                  </span>
                </div>
                <div className="metadata-presets">
                  {STUDIO_PRESETS.map((p) => {
                    const selected = activePresetId === p.id;
                    return (
                      <button
                        key={p.id}
                        type="button"
                        className={cn("metadata-preset", selected && "selected")}
                        aria-pressed={selected}
                        disabled={saving}
                        onClick={() => setDraft(applyPresetById(draft, p.id))}
                      >
                        <span className={`metadata-preset-art preset-${p.id}`}>
                          <span className="preset-accent" />
                          <span className="preset-mark" />
                          {selected ? (
                            <span className="preset-check">
                              <Check size={11} />
                            </span>
                          ) : null}
                        </span>
                        <strong>{p.name}</strong>
                        <small>{p.description}</small>
                      </button>
                    );
                  })}
                </div>
              </section>
            ) : null}

            {section === "artwork" ? (
              <div className="space-y-4">
                <PosterProviders onSaved={() => setNonce((n) => n + 1)} />
                <fieldset disabled={appearanceDisabled} className="metadata-control-section">
                  <div className="metadata-section-title">
                    <h3>{t("Artwork & clearlogo")}</h3>
                  </div>
                  <div className="metadata-field">
                    <label htmlFor="overlay-artwork-mode">{t("Artwork mode")}</label>
                    <SearchSelect
                      className="w-full"
                      id="overlay-artwork-mode"
                      ariaLabel={t("Artwork mode")}
                      disabled={appearanceDisabled}
                      value={draft.artworkMode || "original"}
                      options={[
                        { value: "textless", label: t("Textless + clearlogo") },
                        { value: "original", label: t("Original art") },
                      ]}
                      onChange={(v) => set({ artworkMode: v as ArtworkMode })}
                      {...searchSelectLabels()}
                    />
                  </div>
                  {draft.artworkMode === "textless" ? (
                    <div className="metadata-field">
                      <label htmlFor="overlay-logo-size">{t("Clearlogo size")}</label>
                      <SearchSelect
                        className="w-full"
                        id="overlay-logo-size"
                        ariaLabel={t("Clearlogo size")}
                        disabled={appearanceDisabled}
                        value={draft.logoSize || "medium"}
                        options={[
                          { value: "small", label: t("Small") },
                          { value: "medium", label: t("Medium") },
                          { value: "large", label: t("Large") },
                        ]}
                        onChange={(v) => set({ logoSize: v as LogoSize })}
                        {...searchSelectLabels()}
                      />
                    </div>
                  ) : null}
                  <div className="metadata-field">
                    <label htmlFor="overlay-vignette">{t("Backdrop vignette")}</label>
                    <SearchSelect
                      className="w-full"
                      id="overlay-vignette"
                      ariaLabel={t("Backdrop vignette")}
                      disabled={appearanceDisabled}
                      value={draft.vignette || "none"}
                      options={[
                        { value: "tinted", label: t("Poster tint") },
                        { value: "dark", label: t("Dark scrim") },
                        { value: "none", label: t("None") },
                      ]}
                      onChange={(v) => set({ vignette: v as VignetteMode })}
                      {...searchSelectLabels()}
                    />
                  </div>
                  <div className="metadata-toggle mt-2">
                    <div>
                      <label htmlFor="overlay-landscape">{t("16:9 landscape cards")}</label>
                      <p>{t("Style wide backdrop cards for Jellyfin, Emby, Vela and Silo.")}</p>
                    </div>
                    <Switch
                      id="overlay-landscape"
                      aria-label={t("16:9 landscape cards")}
                      checked={draft.landscape}
                      disabled={appearanceDisabled}
                      onChange={(e) => set({ landscape: e.currentTarget.checked })}
                    />
                  </div>
                  <div className="metadata-toggle">
                    <div>
                      <label htmlFor="overlay-personalize">{t("Match posters to taste")}</label>
                      <p>{t("Choose tagged artwork for each viewer.")}</p>
                    </div>
                    <Switch
                      id="overlay-personalize"
                      aria-label={t("Match posters to taste")}
                      checked={draft.personalize}
                      disabled={appearanceDisabled}
                      onChange={(e) => set({ personalize: e.currentTarget.checked })}
                    />
                  </div>
                  <div className="metadata-toggle">
                    <div>
                      <label htmlFor="overlay-localize">{t("Localized artwork")}</label>
                      <p>{t("Follow the language requested by the client app.")}</p>
                    </div>
                    <Switch
                      id="overlay-localize"
                      aria-label={t("Localized artwork")}
                      checked={draft.localize}
                      disabled={appearanceDisabled}
                      onChange={(e) => set({ localize: e.currentTarget.checked })}
                    />
                  </div>
                </fieldset>
                <section className="metadata-control-section" aria-label={t("Preview context")}>
                  <div className="metadata-section-title">
                    <h3>{t("Preview context")}</h3>
                  </div>
                  <div className="metadata-field">
                    <label htmlFor="overlay-preview-viewer">{t("Preview as")}</label>
                    <SearchSelect
                      className="w-full"
                      id="overlay-preview-viewer"
                      ariaLabel={t("Preview as")}
                      value={previewUser != null ? String(previewUser) : ""}
                      options={(users.data ?? []).map((u) => ({
                        value: String(u.id),
                        label: u.title || u.username,
                      }))}
                      onChange={(v) => setViewer(Number(v))}
                      {...searchSelectLabels()}
                      placeholder={t("Select a viewer")}
                    />
                  </div>
                  <div className="metadata-field">
                    <label htmlFor="overlay-preview-language">{t("Preview language")}</label>
                    <SearchSelect
                      className="w-full"
                      id="overlay-preview-language"
                      ariaLabel={t("Preview language")}
                      value={lang}
                      options={languages}
                      onChange={setLang}
                      searchable
                      {...searchSelectLabels()}
                    />
                  </div>
                  {users.error ? (
                    <ErrorPanel error={users.error} onRetry={() => void users.reload()} />
                  ) : null}
                </section>
              </div>
            ) : null}

            {section === "ratings" ? (
              <fieldset disabled={appearanceDisabled} className="metadata-control-section">
                <div className="metadata-section-title">
                  <h3>{t("Ratings & footer")}</h3>
                </div>
                <div className="metadata-toggle">
                  <div>
                    <label htmlFor="overlay-ratings">{t("Rating badges")}</label>
                    <p>{t("TMDB by default; cached provider scores when configured.")}</p>
                    {layerFor("ratings") ? <LayerExplanation layer={layerFor("ratings")!} /> : null}
                  </div>
                  <Switch
                    id="overlay-ratings"
                    aria-label={t("Rating badges")}
                    checked={draft.ratings}
                    disabled={appearanceDisabled}
                    onChange={(e) => set({ ratings: e.currentTarget.checked })}
                  />
                </div>
                {draft.ratings ? (
                  <>
                    <div className="metadata-field">
                      <label htmlFor="overlay-rating-layout">{t("Ratings display")}</label>
                      <SearchSelect
                        className="w-full"
                        id="overlay-rating-layout"
                        ariaLabel={t("Ratings display")}
                        disabled={appearanceDisabled}
                        value={draft.ratingLayout || "pills"}
                        options={[
                          { value: "frosted_bar", label: t("Frosted bar") },
                          { value: "score_bar", label: t("Score bar") },
                          { value: "minimalist", label: t("Minimalist") },
                          { value: "clean", label: t("Clean text") },
                          { value: "pills", label: t("Source pills") },
                        ]}
                        onChange={(v) => set({ ratingLayout: v as RatingLayout })}
                        {...searchSelectLabels()}
                      />
                    </div>
                    <div className="metadata-field">
                      <label htmlFor="overlay-rating-style">{t("Rating style")}</label>
                      <SearchSelect
                        className="w-full"
                        id="overlay-rating-style"
                        ariaLabel={t("Rating style")}
                        disabled={appearanceDisabled}
                        value={draft.ratingStyle}
                        options={[
                          { value: "combined", label: t("One combined score") },
                          { value: "sources", label: t("Each source") },
                        ]}
                        onChange={(ratingStyle) =>
                          set({ ratingStyle: ratingStyle as Overlays["ratingStyle"] })
                        }
                        {...searchSelectLabels()}
                      />
                    </div>
                    <div className="metadata-field">
                      <label htmlFor="overlay-rating-palette">{t("Color theme")}</label>
                      <SearchSelect
                        className="w-full"
                        id="overlay-rating-palette"
                        ariaLabel={t("Color theme")}
                        disabled={appearanceDisabled}
                        value={draft.ratingPalette || "tiered"}
                        options={[
                          { value: "tiered", label: t("Tiered (Gold / Silver / Bronze)") },
                          { value: "poster", label: t("Poster tint") },
                          { value: "accent", label: t("Custom accent") },
                        ]}
                        onChange={(v) => set({ ratingPalette: v as RatingPalette })}
                        {...searchSelectLabels()}
                      />
                    </div>
                    <div className="metadata-field">
                      <span>{t("Accent colour")}</span>
                      <div className="metadata-swatches">
                        {[
                          ["#d4a574", t("Sand")],
                          ["#a7c4b5", t("Sage")],
                          ["#9ab6d4", t("Glacier")],
                          ["#c0a6d8", t("Lavender")],
                          ["#e8e4dc", t("Pearl")],
                        ].map(([color, name]) => (
                          <button
                            type="button"
                            key={color}
                            aria-label={name}
                            aria-pressed={draft.accent === color}
                            onClick={() => set({ accent: color })}
                            style={{ background: color }}
                          >
                            {draft.accent === color && <Check size={15} />}
                          </button>
                        ))}
                        <label className="metadata-custom-color" title={t("Custom accent")}>
                          <input
                            type="color"
                            aria-label={t("Custom accent")}
                            value={draft.accent}
                            onChange={(e) => set({ accent: e.currentTarget.value })}
                          />
                          <SlidersHorizontal size={14} />
                        </label>
                        <code>{draft.accent}</code>
                      </div>
                    </div>
                    <label className="mt-2.5 flex items-center gap-2 text-xs text-fg">
                      <Checkbox
                        disabled={appearanceDisabled}
                        checked={!draft.hideDenominator}
                        onChange={(e) => set({ hideDenominator: !e.currentTarget.checked })}
                      />
                      {t("Show rating denominator")}
                    </label>
                    <label className="mt-2 flex items-center gap-2 text-xs text-fg">
                      <Checkbox
                        disabled={appearanceDisabled}
                        checked={!draft.hideDot}
                        onChange={(e) => set({ hideDot: !e.currentTarget.checked })}
                      />
                      {t("Show leading dot")}
                    </label>
                  </>
                ) : null}

                <div className="metadata-toggle mt-2 border-t border-border/60 pt-2">
                  <div>
                    <label htmlFor="overlay-details">{t("Title details")}</label>
                    <p>{t("Year, runtime and content rating from the catalogue.")}</p>
                    {layerFor("details") ? <LayerExplanation layer={layerFor("details")!} /> : null}
                  </div>
                  <Switch
                    id="overlay-details"
                    aria-label={t("Title details")}
                    checked={draft.details}
                    disabled={appearanceDisabled}
                    onChange={(e) => set({ details: e.currentTarget.checked })}
                  />
                </div>

                <div className="mt-2 border-t border-border/60 pt-2">
                  <div className="metadata-field">
                    <label htmlFor="overlay-style">{t("Badge finish")}</label>
                    <SearchSelect
                      className="w-full"
                      id="overlay-style"
                      ariaLabel={t("Badge finish")}
                      disabled={appearanceDisabled}
                      value={draft.style}
                      options={[
                        { value: "glass", label: t("Glass") },
                        { value: "solid", label: t("Solid") },
                        { value: "minimal", label: t("Minimal") },
                      ]}
                      onChange={(style) => set({ style: style as Overlays["style"] })}
                      {...searchSelectLabels()}
                    />
                  </div>
                  <div className="grid grid-cols-2 gap-2.5">
                    <div className="metadata-field">
                      <label htmlFor="overlay-position">{t("Placement")}</label>
                      <SearchSelect
                        className="w-full"
                        id="overlay-position"
                        ariaLabel={t("Placement")}
                        disabled={appearanceDisabled}
                        value={draft.position}
                        options={[
                          { value: "bottom", label: t("Bottom") },
                          { value: "top", label: t("Top") },
                        ]}
                        onChange={(position) => set({ position: position as Overlays["position"] })}
                        {...searchSelectLabels()}
                      />
                    </div>
                    <div className="metadata-field">
                      <label htmlFor="overlay-size">{t("Badge size")}</label>
                      <SearchSelect
                        className="w-full"
                        id="overlay-size"
                        ariaLabel={t("Badge size")}
                        disabled={appearanceDisabled}
                        value={draft.size}
                        options={[
                          { value: "small", label: t("Small") },
                          { value: "medium", label: t("Medium") },
                          { value: "large", label: t("Large") },
                          { value: "extra-large", label: t("Extra large") },
                        ]}
                        onChange={(size) => set({ size: size as Overlays["size"] })}
                        {...searchSelectLabels()}
                      />
                    </div>
                  </div>
                </div>
              </fieldset>
            ) : null}

            {section === "ribbons" ? (
              <fieldset disabled={appearanceDisabled} className="metadata-control-section">
                <div className="metadata-section-title">
                  <h3>{t("Ribbons & sashes")}</h3>
                </div>
                <div className="metadata-toggle">
                  <div>
                    <label htmlFor="overlay-status">{t("Release status badge")}</label>
                    <p>{t("Recent releases, unwatched new episodes and scheduled expiry.")}</p>
                    {layerFor("status") ? <LayerExplanation layer={layerFor("status")!} /> : null}
                  </div>
                  <Switch
                    id="overlay-status"
                    aria-label={t("Release status badge")}
                    checked={draft.status}
                    disabled={appearanceDisabled}
                    onChange={(e) => set({ status: e.currentTarget.checked })}
                  />
                </div>
                {draft.status ? (
                  <>
                    <div className="metadata-field">
                      <label htmlFor="overlay-ribbon-shape">{t("Ribbon shape")}</label>
                      <SearchSelect
                        className="w-full"
                        id="overlay-ribbon-shape"
                        ariaLabel={t("Ribbon shape")}
                        disabled={appearanceDisabled}
                        value={draft.ribbonShape || "notch"}
                        options={[
                          { value: "notch", label: t("Top notch") },
                          { value: "sash", label: t("Corner sash") },
                          { value: "pill", label: t("Corner pill") },
                        ]}
                        onChange={(v) => set({ ribbonShape: v as RibbonShape })}
                        {...searchSelectLabels()}
                      />
                    </div>
                    <div className="metadata-field">
                      <label htmlFor="overlay-ribbon-finish">{t("Ribbon finish")}</label>
                      <SearchSelect
                        className="w-full"
                        id="overlay-ribbon-finish"
                        ariaLabel={t("Ribbon finish")}
                        disabled={appearanceDisabled}
                        value={draft.ribbonFinish || "frosted"}
                        options={[
                          { value: "frosted", label: t("Frosted") },
                          { value: "filled", label: t("Filled") },
                        ]}
                        onChange={(v) => set({ ribbonFinish: v as RibbonFinish })}
                        {...searchSelectLabels()}
                      />
                    </div>
                  </>
                ) : null}
                <p className="mt-3 text-[11px] leading-relaxed text-fg-muted">
                  {t(
                    "Priority order: New Season or New Episode, then New Release, then Leaving Soon, then plugin ribbons.",
                  )}
                </p>
              </fieldset>
            ) : null}

            {section === "badges" ? (
              <section className="metadata-control-section" aria-label={t("Poster layers")}>
                <div className="metadata-section-title">
                  <h3>{t("Quality, age & plugins")}</h3>
                  <span className="text-[10px] text-fg-muted">
                    {explanation.loading || draft !== preview
                      ? t("Checking title…")
                      : t("Live title data")}
                  </span>
                </div>
                <div className="metadata-toggle">
                  <div>
                    <label htmlFor="overlay-quality">{t("Quality badge")}</label>
                    <p>{t("Last verified playback: resolution, HDR, Dolby Vision and Atmos.")}</p>
                    {layerFor("quality") ? <LayerExplanation layer={layerFor("quality")!} /> : null}
                  </div>
                  <Switch
                    id="overlay-quality"
                    aria-label={t("Quality badge")}
                    checked={draft.quality}
                    disabled={appearanceDisabled}
                    onChange={(e) => set({ quality: e.currentTarget.checked })}
                  />
                </div>
                {draft.quality ? (
                  <div className="metadata-field mb-2">
                    <label htmlFor="overlay-quality-style">{t("Quality & age mark")}</label>
                    <SearchSelect
                      className="w-full"
                      id="overlay-quality-style"
                      ariaLabel={t("Quality & age mark")}
                      disabled={appearanceDisabled}
                      value={draft.qualityStyle || "bookmark"}
                      options={[
                        { value: "bookmark", label: t("Corner bookmark") },
                        { value: "edge_pill", label: t("Edge pill") },
                        { value: "quality_age", label: t("Quality + age pill") },
                        { value: "icon_row", label: t("Badge row") },
                        { value: "age_only", label: t("Age rating only") },
                      ]}
                      onChange={(v) => set({ qualityStyle: v as QualityStyle })}
                      {...searchSelectLabels()}
                    />
                  </div>
                ) : null}
                <div className="metadata-toggle">
                  <div>
                    <label htmlFor="overlay-age-rating">{t("Content rating")}</label>
                    <p>{t("Show age certification such as PG-13 or TV-MA once per poster.")}</p>
                  </div>
                  <Switch
                    id="overlay-age-rating"
                    aria-label={t("Content rating")}
                    checked={draft.ageRating}
                    disabled={appearanceDisabled}
                    onChange={(e) => set({ ageRating: e.currentTarget.checked })}
                  />
                </div>
                <div className="metadata-toggle">
                  <div>
                    <label htmlFor="overlay-episodeBadges">{t("Badges on episodes")}</label>
                    <p>{t("Show badges on individual episode artwork.")}</p>
                  </div>
                  <Switch
                    id="overlay-episodeBadges"
                    aria-label={t("Badges on episodes")}
                    checked={draft.episodeBadges}
                    disabled={appearanceDisabled}
                    onChange={(e) => set({ episodeBadges: e.currentTarget.checked })}
                  />
                </div>
                {explanationData?.episodeBadgesOff ? (
                  <p className="text-xs text-fg-muted">{t("Episode badges are off")}</p>
                ) : null}
                {pluginBadgeSets.length > 0 ? (
                  <div
                    role="group"
                    aria-label={t("From plugins")}
                    className="mt-2.5 border-t border-border/60 pt-2.5"
                  >
                    <div className="metadata-section-title">
                      <h4 className="text-[11px] font-semibold text-fg-muted">
                        {t("From plugins")}
                      </h4>
                    </div>
                    {pluginBadgeSets.map((b) => {
                      const layer = layerFor(b.layerKey);
                      const inputId = `overlay-plugin-${b.pluginId}-${b.setKey}`;
                      return (
                        <div className="metadata-toggle" key={b.entryKey}>
                          <div>
                            <label htmlFor={inputId}>{b.fullLabel}</label>
                            {b.hint ? <p>{b.hint}</p> : null}
                            {layer ? <LayerExplanation layer={layer} /> : null}
                          </div>
                          <Switch
                            id={inputId}
                            aria-label={b.fullLabel}
                            checked={b.enabled}
                            disabled={appearanceDisabled}
                            onChange={(e) =>
                              toggleBadgeSet(b.pluginId, b.setKey, e.currentTarget.checked)
                            }
                          />
                        </div>
                      );
                    })}
                  </div>
                ) : null}
              </section>
            ) : null}

            {section === "rules" ? (
              <section className="metadata-control-section" aria-label={t("Style rules")}>
                <div className="metadata-section-title">
                  <h3>{t("Library & client rules")}</h3>
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={saving}
                    onClick={() => {
                      setEditingRule(null);
                      setRuleDrawerOpen(true);
                    }}
                  >
                    <Plus size={13} /> {t("Add rule")}
                  </Button>
                </div>
                {draft.rules.length > 0 ? (
                  <ul className="divide-y divide-border rounded-lg border border-border bg-bg-subtle/40">
                    {draft.rules.map((rule) => (
                      <li key={rule.id}>
                        <button
                          type="button"
                          className="flex w-full items-center justify-between gap-2 px-3 py-2.5 text-left transition-colors hover:bg-bg-subtle"
                          onClick={() => {
                            setEditingRule(rule);
                            setRuleDrawerOpen(true);
                          }}
                        >
                          <div className="min-w-0 flex-1">
                            <div className="truncate text-xs font-semibold text-fg">
                              {ruleDisplayName(rule)}
                            </div>
                            <div className="truncate text-[11px] text-fg-muted">
                              {ruleSummary(rule)}
                            </div>
                          </div>
                          <Badge variant="outline" className="shrink-0">
                            {rule.client ? clientLabel(rule.client) : rule.library || t("Scoped")}
                          </Badge>
                        </button>
                      </li>
                    ))}
                  </ul>
                ) : (
                  <div className="space-y-2 py-2">
                    <p className="text-xs leading-relaxed text-fg-muted">
                      {t(
                        "Your default style applies to every library and client app. Add an override for Kids, Anime, Stremio, or Jellyfin.",
                      )}
                    </p>
                  </div>
                )}
              </section>
            ) : null}
          </div>
        }
        main={
          <>
            <div className="metadata-preview-toolbar" ref={previewToolbar}>
              <div className="metadata-toolbar-left">
                <div className="metadata-toolbar-control metadata-toolbar-title">
                  <SearchSelect
                    {...searchSelectLabels()}
                    ariaLabel={t("Preview title")}
                    searchable
                    disabled={!titleOptions.length}
                    value={title?.key ?? ""}
                    options={titleOptions}
                    placeholder={t("Preview title")}
                    onChange={(key) => {
                      const next = samples.data?.find((c) => c.key === key);
                      if (next) setPickedTitle(next);
                    }}
                  />
                </div>
                <Button
                  size="icon"
                  variant="outline"
                  className="size-8 shrink-0"
                  aria-label={t("Try another artwork")}
                  title={t("Try another artwork")}
                  disabled={!alternatives.length || samples.loading}
                  onClick={refreshTitle}
                >
                  <RefreshCw size={14} />
                </Button>
                <div className="metadata-toolbar-control metadata-toolbar-scope">
                  <SearchSelect
                    ariaLabel={t("Preview scope")}
                    searchable={false}
                    value={activeScope.value}
                    options={scopeOptions.map((o) => ({ value: o.value, label: o.label }))}
                    onChange={setScopeKey}
                    {...searchSelectLabels()}
                  />
                </div>
              </div>
              <div className="metadata-view-switch" role="group" aria-label={t("Preview view")}>
                {(
                  [
                    ["single", t("Single")],
                    ["compare", t("Compare")],
                    ["shelf", t("Shelf")],
                    ["landscape", "16:9"],
                  ] as const
                ).map(([key, label]) => (
                  <button
                    type="button"
                    aria-pressed={mode === key}
                    key={key}
                    onClick={() => setMode(key)}
                  >
                    {label}
                  </button>
                ))}
              </div>
            </div>

            {title ? (
              <PosterCanvas
                title={title}
                neighbours={alternatives}
                mode={mode}
                settings={preview}
                user={previewUser}
                lang={lang}
                nonce={nonce}
                scopeLibrary={activeScope.library}
                scopeClient={activeScope.client}
                onSelectTitle={setPickedTitle}
              />
            ) : (
              <div className="metadata-stage metadata-artwork-empty">
                {samples.loading ? (
                  <Spinner size={22} label={t("Loading catalogue artwork")} />
                ) : samples.error ? (
                  <ErrorPanel error={samples.error} onRetry={() => void samples.reload()} />
                ) : (
                  <>
                    <ImageIcon size={28} />
                    <h2>{t("No catalogue artwork yet")}</h2>
                    <p>
                      {t(
                        "Refresh after your catalogue has synced to preview posters on real movies and shows.",
                      )}
                    </p>
                    <Button size="sm" variant="outline" onClick={() => void samples.reload()}>
                      {t("Reload catalogue artwork")}
                    </Button>
                  </>
                )}
              </div>
            )}

            <div className="metadata-preview-caption">
              <span className="metadata-live-dot" />
              {explanation.error && !explanation.loading ? (
                <span>
                  {t("Preview data unavailable.")}{" "}
                  <button
                    type="button"
                    className="underline max-md:inline-flex max-md:min-h-10 max-md:items-center"
                    onClick={() => void explanation.reload()}
                  >
                    {t("Retry title data")}
                  </button>
                </span>
              ) : mode === "shelf" ? (
                <span>
                  {tn(
                    Math.min(5, (samples.data ?? []).length || 1),
                    "Shelf preview · {count} title",
                    "Shelf preview · {count} titles",
                  )}
                </span>
              ) : explanationData &&
                effectivePreview.enabled &&
                explanationData.labels.length > 0 ? (
                <span className="truncate">{explanationData.labels.join(" · ")}</span>
              ) : !explanation.loading &&
                explanationData &&
                effectivePreview.enabled &&
                explanationData.labels.length === 0 ? (
                <span>{t("No selected badges available for this title")}</span>
              ) : (
                <span>{t("Originals preserved · truthful facts only")}</span>
              )}
              <Badge variant="outline" className="ml-auto shrink-0">
                {activeScope.value !== "default"
                  ? activeScope.label
                  : effectivePreview.enabled
                    ? (STUDIO_PRESETS.find((p) => p.id === detectPresetId(effectivePreview))
                        ?.name ?? t("Ether design"))
                    : t("Original artwork")}
              </Badge>
            </div>
          </>
        }
      />

      <StyleRuleDrawer
        open={ruleDrawerOpen}
        rule={editingRule}
        libraries={libraries.data ?? []}
        onClose={() => setRuleDrawerOpen(false)}
        onSave={upsertRule}
        onDelete={deleteRule}
      />

      <TitleArtworkDrawer
        open={pinDrawerOpen}
        title={pinning}
        lang={lang}
        onPickTitle={setPinning}
        onClose={() => setPinDrawerOpen(false)}
        onSaved={() => setNonce((n) => n + 1)}
      />

      <PosterFolderDrawer
        open={folderDrawerOpen}
        onClose={() => setFolderDrawerOpen(false)}
        onSaved={() => setNonce((n) => n + 1)}
      />

      <SaveBar
        dirty={dirty}
        saving={saving}
        error={error}
        onSave={save}
        onDiscard={() => {
          reset();
          setError(null);
        }}
      />
    </>
  );
}

/** Poster folder rare action drawer: reuses PosterFolder + /config/posters. */
function PosterFolderDrawer({
  open,
  onClose,
  onSaved,
}: {
  open: boolean;
  onClose: () => void;
  onSaved: () => void;
}) {
  const config = useAsync(
    async () => (open ? normalizePosters((await api.getConfig()).posters) : null),
    [open],
  );
  return (
    <Drawer open={open} onClose={onClose} title={t("Poster folder")} size="md">
      {config.error ? (
        <ErrorPanel error={config.error} onRetry={() => void config.reload()} />
      ) : !config.data ? (
        <div className="py-8 text-center">
          <Spinner size={20} label={t("Loading poster folder")} />
        </div>
      ) : (
        <div className="space-y-4">
          <p className="text-sm text-fg-muted">
            {t(
              "Local artwork overrides matching {id}.jpg or Title (Year)/poster.jpg are served before TMDB.",
              { id: "{tmdb_id}" },
            )}
          </p>
          <PosterFolder
            value={config.data.assetFolder ?? ""}
            save={async (assetFolder) => {
              const latest = normalizePosters((await api.getConfig()).posters);
              const result = await apiFetch<{ value: typeof latest }>("/config/posters", {
                method: "PUT",
                body: JSON.stringify(posterPayload({ ...latest, assetFolder })),
              });
              config.setData(normalizePosters(result.value));
              onSaved();
              toast.success(t("Poster folder saved"));
            }}
          />
        </div>
      )}
    </Drawer>
  );
}

/** One title's artwork choices: a record, edited in a drawer (with title search built in). */
function TitleArtworkDrawer({
  open,
  title,
  lang,
  onPickTitle,
  onClose,
  onSaved,
}: {
  open: boolean;
  title: TitleCard | null;
  lang: string;
  onPickTitle: (card: TitleCard) => void;
  onClose: () => void;
  onSaved: () => void;
}) {
  const { locale } = useLocale();
  const [art, setArt] = useState<Art>({ posters: [], backdrops: [] });
  const [choices, setChoices] = useState<Art | null>(null);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [saveError, setSaveError] = useState<unknown>(null);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (!open || !title) return;
    const ctl = new AbortController();
    setChoices(null);
    setLoadError(null);
    setSaveError(null);
    void Promise.all([
      apiFetch<Art>(`/discovery/overlays/artwork/${title.key}`, { signal: ctl.signal }),
      apiFetch<Art>(`/discovery/overlays/variants/${title.key}?lang=${encodeURIComponent(lang)}`, {
        signal: ctl.signal,
      }),
    ])
      .then(([current, loaded]) => {
        if (ctl.signal.aborted) return;
        setChoices(loaded);
        setArt({
          ...current,
          posters: (loaded.posters ?? []).map((v) => ({
            ...v,
            tags: current.posters?.find((p) => p.path === v.path)?.tags ?? [],
          })),
          backdrops: loaded.backdrops,
        });
      })
      .catch((e) => {
        if (!ctl.signal.aborted) setLoadError(e);
      });
    return () => ctl.abort();
  }, [open, title?.key]);

  const save = async () => {
    if (!title) return;
    setSaving(true);
    setSaveError(null);
    try {
      await apiFetch(`/discovery/overlays/artwork/${title.key}`, {
        method: "PUT",
        body: JSON.stringify(art),
      });
      toast.success(t("Artwork saved"), { description: title.title });
      onSaved();
      onClose();
    } catch (e) {
      setSaveError(e);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Drawer
      open={open}
      onClose={onClose}
      title={title?.title ?? t("Title artwork")}
      size="xl"
      footer={
        <div className="flex w-full flex-wrap items-center justify-between gap-2">
          <Button
            variant="ghost"
            disabled={!choices}
            onClick={() => setArt({ ...art, pinnedPoster: "", pinnedBackdrop: "" })}
          >
            <RotateCcw size={14} /> {t("Use automatic choices")}
          </Button>
          <div className="flex flex-wrap gap-2">
            <Button variant="outline" onClick={onClose}>
              {t("Cancel")}
            </Button>
            <Button disabled={!choices || saving} onClick={() => void save()}>
              {saving ? t("Saving…") : t("Save title artwork")}
            </Button>
          </div>
        </div>
      }
    >
      <div className="space-y-6">
        <div>
          <TitleSearch
            placeholder={t("Find another movie or show…")}
            onPick={(picked) => onPickTitle(picked)}
          />
        </div>
        {!title ? (
          <p className="py-6 text-center text-sm text-fg-muted">
            {t("Search for a movie or show above to pin a poster or backdrop.")}
          </p>
        ) : loadError ? (
          <ErrorPanel error={loadError} />
        ) : !choices ? (
          <div className="py-10 text-center">
            <Spinner size={20} label={t("Loading artwork choices")} />
          </div>
        ) : (
          <>
            {saveError ? <MutationError error={saveError} /> : null}
            <section className="space-y-3" aria-label={t("Posters")}>
              <div>
                <h3 className="text-sm font-semibold text-fg">{t("Poster")}</h3>
              </div>
              {choices.posters?.length ? (
                <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
                  {choices.posters.map((variant) => {
                    const pinned = art.pinnedPoster === variant.path;
                    return (
                      <div key={variant.path} className="space-y-2">
                        <button
                          type="button"
                          aria-pressed={pinned}
                          aria-label={
                            variant.language
                              ? t("Pin poster ({language})", { language: variant.language })
                              : t("Pin poster (textless)")
                          }
                          className={cn(
                            "relative block w-full overflow-hidden rounded-lg border-2",
                            pinned ? "border-primary" : "border-transparent",
                          )}
                          onClick={() =>
                            setArt({ ...art, pinnedPoster: pinned ? "" : variant.path })
                          }
                        >
                          <Artwork
                            src={`https://image.tmdb.org/t/p/w185${variant.path}`}
                            alt={
                              variant.language
                                ? t("Poster ({language})", { language: variant.language })
                                : t("Poster (textless)")
                            }
                            className="aspect-[2/3]"
                          />
                          {pinned ? (
                            <span className="absolute left-1.5 top-1.5 inline-flex items-center gap-1 rounded bg-primary px-1.5 py-0.5 text-[11px] font-medium text-primary-fg">
                              <Pin size={11} /> {t("Pinned")}
                            </span>
                          ) : null}
                        </button>
                        <ListInput
                          ariaLabel={t("Focus tags for {path}", { path: variant.path })}
                          placeholder={t("Drama, actor name")}
                          value={art.posters?.find((p) => p.path === variant.path)?.tags ?? []}
                          onChange={(tags) =>
                            setArt((current) => ({
                              ...current,
                              posters:
                                current.posters?.map((p) =>
                                  p.path === variant.path ? { ...p, tags: tags.map(String) } : p,
                                ) ?? [],
                            }))
                          }
                        />
                      </div>
                    );
                  })}
                </div>
              ) : (
                <p className="flex items-center gap-2 text-sm text-fg-muted">
                  <ImageIcon size={14} /> {t("TMDB has no alternate posters for this title.")}
                </p>
              )}
            </section>
            <section className="space-y-2">
              <label htmlFor="pinned-backdrop" className="block text-sm font-semibold text-fg">
                {t("Backdrop")}
              </label>
              <div className="metadata-backdrops">
                {choices.backdrops?.map((v, index) => (
                  <button
                    type="button"
                    key={v.path}
                    aria-label={
                      v.language
                        ? t("Pin backdrop {number} ({language})", {
                            number: index + 1,
                            language: v.language,
                          })
                        : t("Pin backdrop {number} (textless)", { number: index + 1 })
                    }
                    aria-pressed={art.pinnedBackdrop === v.path}
                    onClick={() =>
                      setArt({
                        ...art,
                        pinnedBackdrop: art.pinnedBackdrop === v.path ? "" : v.path,
                      })
                    }
                    className={cn(
                      "overflow-hidden rounded-lg border-2",
                      art.pinnedBackdrop === v.path ? "border-primary" : "border-transparent",
                    )}
                  >
                    <Artwork
                      src={`https://image.tmdb.org/t/p/w300${v.path}`}
                      alt={t("Backdrop {number}", { number: index + 1 })}
                      className="aspect-video"
                    />
                  </button>
                ))}
              </div>
              <SearchSelect
                id="pinned-backdrop"
                ariaLabel={t("Backdrop")}
                value={art.pinnedBackdrop || ""}
                options={[
                  { value: "", label: t("Automatic textless backdrop") },
                  ...(art.pinnedBackdrop &&
                  !(choices.backdrops ?? []).some((v) => v.path === art.pinnedBackdrop)
                    ? [{ value: art.pinnedBackdrop, label: t("Pinned") }]
                    : []),
                  ...(choices.backdrops ?? []).map((v, index) => ({
                    value: v.path,
                    label: t("Backdrop {number}", { number: index + 1 }),
                    hint: v.language ? displayLanguage(locale, v.language) : t("Textless"),
                  })),
                ]}
                onChange={(pinnedBackdrop) => setArt({ ...art, pinnedBackdrop })}
                {...searchSelectLabels()}
              />
            </section>
          </>
        )}
      </div>
    </Drawer>
  );
}
