import { cn } from "@braedonsaunders/appkit-ui";
import { Check } from "lucide-react";
import { useMemo } from "react";
import { t } from "../../../i18n";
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
            : "from-[#49636b] via-[#243740] to-[#111b22]";

  return (
    <div className={cn("relative h-full w-full bg-gradient-to-b", palette)}>
      {id !== "clean_posters" ? (
        <span className="absolute inset-x-1.5 bottom-1.5 h-2 rounded-sm bg-white/25" />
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
  const activeId = useMemo(() => detectPresetId(settings), [settings]);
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
  }, [titleKey, user, lang, nonce, scopeLibrary, scopeClient, ratingSourcesKey]);

  return (
    <div
      role="region"
      aria-label={t("Ready-made looks")}
      className="flex shrink-0 items-center gap-2 overflow-x-auto border-b border-border bg-bg-subtle/70 px-3 py-2 app-scroll"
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
              "group flex shrink-0 flex-col items-center gap-1 rounded-lg border px-1.5 py-1.5 transition-all focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary",
              active
                ? "border-primary bg-primary/10 text-fg shadow-sm"
                : "border-transparent bg-surface/60 text-fg-muted hover:border-border hover:bg-surface hover:text-fg",
              disabled ? "cursor-not-allowed opacity-55" : "cursor-pointer",
            )}
          >
            <div
              className={cn(
                "relative h-[72px] w-[48px] overflow-hidden rounded-md bg-black/40 transition-transform",
                active
                  ? "ring-2 ring-primary ring-offset-1 ring-offset-bg"
                  : "ring-1 ring-white/10 group-hover:scale-[1.03]",
              )}
            >
              {url ? (
                <img
                  src={url}
                  alt={look.name}
                  loading="lazy"
                  draggable={false}
                  className="block h-full w-full select-none object-cover"
                />
              ) : (
                <LookPlaceholderThumb id={look.id} />
              )}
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
                "max-w-[58px] truncate text-[11px] leading-tight",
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
