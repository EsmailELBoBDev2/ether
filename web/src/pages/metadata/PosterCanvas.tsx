import { Artwork } from "../../components/Artwork";
import { t } from "../../i18n";
import type { TitleCard } from "../../lib/contract";
import { inferOverlaysEnabled, previewURL, type Overlays } from "./model";

export type PreviewMode = "single" | "compare" | "shelf" | "landscape";

export function PosterCanvas({
  title,
  neighbours,
  mode,
  settings,
  user,
  lang,
  nonce,
  scopeLibrary = "",
  scopeClient = "",
  onSelectTitle,
}: {
  title: TitleCard;
  neighbours: TitleCard[];
  mode: PreviewMode;
  settings: Overlays;
  user: number | null;
  lang: string;
  nonce: number;
  scopeLibrary?: string;
  scopeClient?: string;
  onSelectTitle?: (card: TitleCard) => void;
}) {
  const active = inferOverlaysEnabled(settings);
  const scopeOpts = {
    library: scopeLibrary || undefined,
    client: scopeClient || undefined,
  };

  const poster = (
    item: TitleCard,
    label: string,
    opts: { original?: boolean; landscape?: boolean; clickable?: boolean } = {},
  ) => {
    const src = previewURL(
      opts.original ? { ...settings, enabled: false } : settings,
      item.key,
      user,
      lang,
      nonce,
      { ...scopeOpts, aspect: opts.landscape ? "landscape" : "portrait" },
    );
    const imgClass = opts.landscape
      ? "metadata-landscape-image rounded-lg"
      : "metadata-poster-image rounded-md";
    const body = (
      <>
        <Artwork
          src={src}
          alt={t("{title} {label}", { title: item.title, label })}
          title={t("Artwork unavailable. Try another title.")}
          eager
          className={imgClass}
          imgClassName="object-contain"
        />
        <figcaption title={label}>{label}</figcaption>
      </>
    );
    if (opts.clickable && onSelectTitle && item.key !== title.key) {
      return (
        <figure
          className="metadata-poster metadata-poster-clickable"
          key={`${item.key}-${label}`}
          onClick={() => onSelectTitle(item)}
        >
          {body}
        </figure>
      );
    }
    return (
      <figure
        className={`metadata-poster ${opts.landscape ? "metadata-poster-landscape" : ""}`}
        key={`${item.key}-${label}`}
      >
        {body}
      </figure>
    );
  };

  const shelfItems = [title, ...neighbours.filter((n) => n.key !== title.key).slice(0, 4)];
  const count = mode === "compare" ? 2 : mode === "shelf" ? shelfItems.length : 1;

  return (
    <div className={`metadata-stage metadata-stage-${mode}`}>
      <div
        className={`metadata-poster-grid ${mode === "shelf" ? "is-shelf" : ""} ${mode === "landscape" ? "is-landscape" : ""}`}
        style={{ gridTemplateColumns: `repeat(${count}, minmax(0, 1fr))` }}
      >
        {mode === "compare" ? (
          <>
            {poster(title, t("Original"), { original: true })}
            {poster(title, active ? t("Your design") : t("No overlays"))}
          </>
        ) : mode === "shelf" ? (
          shelfItems.map((item) => poster(item, item.title, { clickable: true }))
        ) : mode === "landscape" ? (
          poster(title, active ? t("16:9 landscape card") : t("Original backdrop"), {
            landscape: true,
          })
        ) : (
          poster(title, active ? t("Your design") : t("Original artwork"))
        )}
      </div>
    </div>
  );
}
