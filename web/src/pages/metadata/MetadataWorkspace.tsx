import { Button } from "@braedonsaunders/appkit-ui";
import type { ComponentProps, ReactNode } from "react";
import { useNavigate, useParams } from "react-router-dom";
import { PageTabBar, SettingsViewBar, SettingsViewProvider } from "../../components/layout";
import { Workspace } from "../../components/workspace";
import { localized, t, tn } from "../../i18n";
import { api, apiFetch } from "../../lib/api";
import { useAsync } from "../../lib/hooks";
import { normalizePosters, POSTER_SERVICES } from "../settings/PosterAccounts";
import {
  STUDIO_PRESETS,
  detectPresetId,
  formatCacheBytes,
  normalizeOverlays,
  type OverlayCacheStats,
  type Overlays,
} from "./model";
import "./metadata.css";

export type MetadataTabKey = "posters" | "ratings" | "episodes" | "titles";

const sections = localized(() => [
  { key: "posters" as const, label: t("Posters") },
  { key: "ratings" as const, label: t("Ratings") },
  { key: "episodes" as const, label: t("Episode order") },
  { key: "titles" as const, label: t("Titles") },
]);

export function resolveMetadataTab(raw: string | undefined): MetadataTabKey {
  if (raw === "ratings") return "ratings";
  if (raw === "episodes") return "episodes";
  if (raw === "titles" || raw === "manual-titles") return "titles";
  return "posters";
}

export function MetadataWorkspace(props: ComponentProps<typeof MetadataWorkspaceBody>) {
  return (
    <SettingsViewProvider>
      <MetadataWorkspaceBody {...props} />
    </SettingsViewProvider>
  );
}

function MetadataKpiStrip({
  overlaysOverride,
  cacheOverride,
  version = 0,
}: {
  overlaysOverride?: Overlays | null;
  cacheOverride?: OverlayCacheStats | null;
  version?: number;
}) {
  const config = useAsync(
    async () => normalizePosters((await api.getConfig()).posters),
    [version],
  );
  const fetchedOverlays = useAsync(
    async () =>
      overlaysOverride
        ? null
        : normalizeOverlays(await apiFetch<Overlays>("/discovery/overlays/settings")),
    [Boolean(overlaysOverride), version],
  );
  const fetchedCache = useAsync(
    async () =>
      cacheOverride ? null : await apiFetch<OverlayCacheStats>("/discovery/overlays/cache"),
    [Boolean(cacheOverride), version],
  );

  const overlays = overlaysOverride ?? fetchedOverlays.data ?? null;
  const cache = cacheOverride ?? fetchedCache.data ?? null;
  const source = config.data?.source ?? "tmdb";

  const sourceLabel = (() => {
    if (!config.data && !overlays) return "—";
    if (source === "owner") return t("Your posters");
    if (source !== "tmdb") {
      return POSTER_SERVICES.find((s) => s.id === source)?.name ?? source;
    }
    return overlays?.enabled ? t("Ether Studio") : "TMDB";
  })();

  const sourceSub = (() => {
    if (!overlays) return t("Loading…");
    if (source !== "tmdb") return t("External provider");
    if (!overlays.enabled) return t("Overlays off");
    const presetId = detectPresetId(overlays);
    const preset = STUDIO_PRESETS.find((p) => p.id === presetId);
    return preset ? preset.name : t("Custom look");
  })();

  const cacheBytes = cache ? cache.diskBytes + cache.memoryBytes : null;
  const cacheEntries = cache ? cache.diskEntries + cache.memoryEntries : 0;
  const cacheSub = (() => {
    if (!cache) return t("On-demand LRU");
    const countText = tn(cacheEntries, "{count} image", "{count} images");
    if (cache.diskLimitBytes && cache.diskLimitBytes > 0) {
      return t("{count} · {limit} cap", {
        count: countText,
        limit: formatCacheBytes(cache.diskLimitBytes),
      });
    }
    return countText;
  })();

  const totalHits = cache ? cache.memoryHits + cache.diskHits : 0;
  const totalRequests = cache ? totalHits + cache.renders : 0;
  const hitRateValue =
    cache && totalRequests > 0 ? `${Math.round((totalHits / totalRequests) * 100)}%` : "—";
  const hitRateSub =
    cache && totalRequests > 0
      ? t("{hits} hits · {renders} renders", { hits: totalHits, renders: cache.renders })
      : t("No renders yet");

  const ruleCount = overlays ? overlays.rules.length : null;
  const rulesSub =
    ruleCount == null
      ? t("Loading…")
      : ruleCount === 0
        ? t("Default applies everywhere")
        : tn(ruleCount, "{count} library/client override", "{count} library/client overrides");

  return (
    <div className="metadata-kpi-strip" role="region" aria-label={t("Metadata status")}>
      <div className="metadata-kpi-item">
        <span className="metadata-kpi-label">{t("Poster source")}</span>
        <span className="metadata-kpi-value">{sourceLabel}</span>
        <span className="metadata-kpi-sub">{sourceSub}</span>
      </div>
      <div className="metadata-kpi-item">
        <span className="metadata-kpi-label">{t("Rendered cache")}</span>
        <span className="metadata-kpi-value">
          {cacheBytes != null ? formatCacheBytes(cacheBytes) : "—"}
        </span>
        <span className="metadata-kpi-sub">{cacheSub}</span>
      </div>
      <div className="metadata-kpi-item">
        <span className="metadata-kpi-label">{t("Cache hit rate")}</span>
        <span className="metadata-kpi-value">{hitRateValue}</span>
        <span className="metadata-kpi-sub">{hitRateSub}</span>
      </div>
      <div className="metadata-kpi-item">
        <span className="metadata-kpi-label">{t("Active style rules")}</span>
        <span className="metadata-kpi-value">{ruleCount != null ? String(ruleCount) : "—"}</span>
        <span className="metadata-kpi-sub">{rulesSub}</span>
      </div>
    </div>
  );
}

function MetadataWorkspaceBody({
  aside,
  main,
  actions,
  fitPreview = false,
  fullWidth = false,
  overlays,
  cacheStats,
  kpiVersion = 0,
}: {
  aside: ReactNode;
  main: ReactNode;
  actions?: ReactNode;
  fitPreview?: boolean;
  fullWidth?: boolean;
  overlays?: Overlays | null;
  cacheStats?: OverlayCacheStats | null;
  kpiVersion?: number;
}) {
  const { tab } = useParams();
  const active = resolveMetadataTab(tab);
  const navigate = useNavigate();
  return (
    <Workspace
      title={t("Metadata")}
      actions={actions}
      status={
        <MetadataKpiStrip
          overlaysOverride={overlays}
          cacheOverride={cacheStats}
          version={kpiVersion}
        />
      }
      tabs={
        <>
          <PageTabBar
            ariaLabel={t("Metadata sections")}
            active={active}
            onSelect={(next) => navigate(`/metadata/${next}`)}
            tabs={sections}
            actions={
              !fullWidth ? (
                <Button
                  size="sm"
                  variant="ghost"
                  className="lg:hidden"
                  onClick={() =>
                    document.querySelector(".metadata-canvas")?.scrollIntoView({ block: "start" })
                  }
                >
                  {t("Preview ↓")}
                </Button>
              ) : null
            }
          />
          <SettingsViewBar inline />
        </>
      }
      asideLabel={t("Metadata controls")}
      asideClassName={fitPreview ? "metadata-studio-aside" : undefined}
      mainLabel={t("Metadata preview")}
      mainClassName={`metadata-canvas ${fitPreview ? "metadata-canvas-fit" : ""}`}
      aside={<div className="metadata-controls">{aside}</div>}
      main={main}
      children={
        fullWidth ? (
          <div className="workspace-scroll-pane app-scroll flex-1 lg:min-h-0 lg:overflow-y-auto">
            {main}
          </div>
        ) : undefined
      }
    />
  );
}
