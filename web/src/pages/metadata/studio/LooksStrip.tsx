import { cn } from "@braedonsaunders/appkit-ui";
import { Check } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { useLocale } from "../../../i18n/react";
import { consoleImage, consoleImageNeedsFetch } from "../../../lib/api";
import {
  STUDIO_LOOKS,
  applyPresetById,
  detectPresetId,
  normalizeOverlays,
  previewURL,
} from "../model";
import type { LooksStripProps } from "./types";

function LookPlaceholderThumb({ id }: { id: string }) {
  const palette =
    id === "tinted_sash"
      ? "from-[#523d58] via-[#283148] to-[#181e2c]"
      : id === "scorebar_notch"
        ? "from-[#27534a] via-[#1d3532] to-[#101e1c]"
        : id === "clean_sash"
          ? "from-[#324964] via-[#1b2838] to-[#0e1620]"
          : id === "original_min"
            ? "from-[#475569] via-[#1e293b] to-[#0f172a]"
            : id === "spotlight_solid"
              ? "from-[#2d584d] via-[#1f3b33] to-[#101e19]"
              : id === "clean_posters"
                ? "from-[#4b6770] via-[#253b42] to-[#101b20]"
                : "from-[#49636b] via-[#243740] to-[#111b22]";

  const hasNotch = id === "frosted_notch" || id === "scorebar_notch";
  const hasSash = id === "tinted_sash" || id === "clean_sash";
  const hasScoreBar = id === "scorebar_notch";
  const hasFooter = id !== "clean_posters";

  return (
    <div
      aria-hidden="true"
      className={cn("relative h-full w-full overflow-hidden bg-gradient-to-b", palette)}
    >
      <span className="absolute left-1/2 top-3 h-5 w-5 -translate-x-1/2 rounded-full bg-white/15 blur-[2px]" />
      {hasNotch ? (
        <span className="absolute left-1/2 top-0 h-1.5 w-6 -translate-x-1/2 rounded-b-sm bg-white/35" />
      ) : null}
      {hasSash ? (
        <span className="absolute -left-3 top-2 h-2 w-10 -rotate-45 bg-[#d4a574]/85" />
      ) : null}
      {id === "original_min" ? (
        <span className="absolute right-1 top-0 h-3 w-2.5 rounded-b-[2px] bg-white/30" />
      ) : null}
      {hasScoreBar ? (
        <span className="absolute inset-x-1.5 bottom-1.5 h-2 rounded-sm bg-gradient-to-r from-[#eab308] via-[#eab308]/75 to-white/20" />
      ) : hasFooter ? (
        <span
          className={cn(
            "absolute inset-x-1.5 bottom-1.5 h-2 rounded-sm",
            id === "spotlight_solid" ? "bg-[#d4a574]/85" : "bg-white/25",
          )}
        />
      ) : null}
    </div>
  );
}

function LookPreviewThumb({ id, url }: { id: string; url: string | null }) {
  const needsFetch = consoleImageNeedsFetch(url);
  const [blobUrl, setBlobUrl] = useState<string | null>(null);
  const [loadedUrl, setLoadedUrl] = useState<string | null>(null);
  const [failedUrl, setFailedUrl] = useState<string | null>(null);

  useEffect(() => {
    if (!needsFetch || !url) {
      setBlobUrl(null);
      return;
    }
    let objectUrl: string | null = null;
    const ctl = new AbortController();
    consoleImage(url, ctl.signal)
      .then(async (response) => {
        const blob = await response.blob();
        if (ctl.signal.aborted) return;
        objectUrl = URL.createObjectURL(blob);
        setBlobUrl(objectUrl);
      })
      .catch(() => {
        if (!ctl.signal.aborted) setFailedUrl(url);
      });
    return () => {
      ctl.abort();
      if (objectUrl) URL.revokeObjectURL(objectUrl);
      setBlobUrl(null);
    };
  }, [needsFetch, url]);

  const resolvedSrc = needsFetch ? blobUrl : url;
  const failed =
    Boolean(url) && (failedUrl === url || (resolvedSrc !== null && failedUrl === resolvedSrc));
  const ready = Boolean(resolvedSrc) && !failed && loadedUrl === resolvedSrc;
  const imgRef = useCallback(
    (img: HTMLImageElement | null) => {
      if (img && resolvedSrc && img.complete && img.naturalWidth > 0) setLoadedUrl(resolvedSrc);
    },
    [resolvedSrc],
  );

  return (
    <div className="relative h-full w-full">
      <LookPlaceholderThumb id={id} />
      {resolvedSrc && !failed ? (
        <img
          ref={imgRef}
          src={resolvedSrc}
          alt=""
          aria-hidden="true"
          loading="eager"
          decoding="async"
          draggable={false}
          onLoad={() => setLoadedUrl(resolvedSrc)}
          onError={() => setFailedUrl(url ?? resolvedSrc)}
          className={cn(
            "absolute inset-0 block h-full w-full select-none object-cover transition-opacity duration-200",
            ready ? "opacity-100" : "opacity-0",
          )}
        />
      ) : null}
    </div>
  );
}

export function LooksStrip({
  settings,
  title,
  user,
  lang,
  nonce,
  scopeLibrary,
  scopeClient,
  disabled = false,
  onApplyLook,
}: LooksStripProps) {
  const { locale } = useLocale();
  const activeId = useMemo(() => detectPresetId(settings), [settings, locale]);
  const ratingSourcesKey = useMemo(
    () => (settings.ratingSources ? settings.ratingSources.join(",") : ""),
    [settings.ratingSources],
  );
  const titleKey = title?.key ?? "";

  const lookItems = useMemo(() => {
    const ratingSources = ratingSourcesKey ? ratingSourcesKey.split(",") : null;
    const base = normalizeOverlays({ ratingSources });
    const scopeOpts = {
      library: scopeLibrary || undefined,
      client: scopeClient || undefined,
    };

    return STUDIO_LOOKS.map((look) => ({
      look,
      url: titleKey
        ? previewURL(applyPresetById(base, look.id), titleKey, user, lang, nonce, scopeOpts)
        : null,
    }));
  }, [titleKey, user, lang, nonce, scopeLibrary, scopeClient, ratingSourcesKey, locale]);

  return (
    <div
      role="region"
      aria-label={t("Ready-made looks")}
      className="flex shrink-0 items-center gap-1.5 overflow-x-auto border-b border-border bg-bg-subtle/70 px-3 py-1.5 app-scroll"
    >
      {lookItems.map(({ look, url }) => {
        const active = activeId === look.id;
        return (
          <button
            key={look.id}
            type="button"
            disabled={disabled}
            title={look.description}
            aria-pressed={active}
            onClick={() => onApplyLook(look.id)}
            className={cn(
              "group flex shrink-0 flex-col items-center gap-1 rounded-lg border px-1.5 py-1 transition-all focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary",
              active
                ? "border-primary bg-primary/10 text-fg shadow-sm"
                : "border-transparent bg-surface/60 text-fg-muted hover:border-border hover:bg-surface hover:text-fg",
              disabled ? "cursor-not-allowed opacity-55" : "cursor-pointer",
            )}
          >
            <div
              className={cn(
                "relative h-[58px] w-[39px] overflow-hidden rounded-md bg-black/40 transition-transform",
                active
                  ? "ring-2 ring-primary ring-offset-1 ring-offset-bg"
                  : "ring-1 ring-white/10 group-hover:scale-[1.03]",
              )}
            >
              <LookPreviewThumb id={look.id} url={url} />
              {active ? (
                <span
                  aria-hidden="true"
                  className="absolute right-1 top-1 flex h-4 w-4 items-center justify-center rounded-full bg-primary text-primary-fg shadow"
                >
                  <Check size={10} strokeWidth={3} />
                </span>
              ) : null}
            </div>
            <span
              className={cn(
                "max-w-[60px] truncate text-[11px] leading-tight",
                active ? "font-semibold text-fg" : "font-medium",
              )}
            >
              {look.name}
            </span>
          </button>
        );
      })}
    </div>
  );
}
