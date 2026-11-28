import { Button, Input, Select, SubtabNav, toast } from "@braedonsaunders/appkit-ui";
import { Film } from "lucide-react";
import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { Artwork } from "../../../components/Artwork";
import { Drawer } from "../../../components/Drawer";
import { t } from "../../../i18n";
import { useAsync } from "../../../lib/hooks";
import { api, apiFetch } from "../../../lib/api";
import type { TitleCard } from "../../../lib/contract";
import { initialFields, ManualTitleFields, ManualVideoType } from "./ManualTitleFields";

export type AttachedSource = { plugin: string; kind: "file" | "lazy"; ref: string };
export type ManualTitleSeed = {
  title?: string;
  year?: number;
  libraryId?: number;
  source?: AttachedSource;
};
type ArtKind = "poster" | "backdrop" | "logo";
type ArtValue = { url?: string; file?: File };
const kinds: ArtKind[] = ["poster", "backdrop", "logo"];

export function CreateTitleDrawer({
  seed,
  onClose,
  onCreated,
  importNFO,
  fillFromLink,
}: {
  seed: ManualTitleSeed;
  onClose: () => void;
  onCreated: (key: string, source?: AttachedSource) => void;
  importNFO?: ReactNode;
  fillFromLink?: ReactNode;
}) {
  const [tab, setTab] = useState("details");
  const [fields, setFields] = useState({
    ...initialFields,
    title: seed.title ?? "",
    year: seed.year ?? 0,
    contentRating: "Unrated",
  });
  const [type, setType] = useState<"movie" | "other">("movie");
  const [tags, setTags] = useState("");
  const [cast, setCast] = useState("");
  const [imdb, setImdb] = useState("");
  const [tmdb, setTmdb] = useState("");
  const [tvdb, setTvdb] = useState("");
  const [collectionIds, setCollectionIds] = useState<string[]>([]);
  const collections = useAsync(() => api.collections(), []);
  const collectionOptions =
    collections.data?.filter(
      (item) =>
        !item.builtIn &&
        !item.ownerUserId &&
        (item.mediaType === "movie" || item.mediaType === "mixed"),
    ) ?? [];
  const [source, setSource] = useState<AttachedSource>(
    seed.source ?? { plugin: "", kind: "file", ref: "" },
  );
  const [search, setSearch] = useState(false);
  const [art, setArt] = useState<Partial<Record<ArtKind, ArtValue>>>({});
  const [artSaved, setArtSaved] = useState<ArtKind[]>([]);
  const [created, setCreated] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [preview, setPreview] = useState("");
  const poster = art.poster?.file;
  useEffect(() => {
    if (!poster) {
      setPreview("");
      return;
    }
    const url = URL.createObjectURL(poster);
    setPreview(url);
    return () => URL.revokeObjectURL(url);
  }, [poster]);
  const tabs = [
    { key: "details", label: t("Details") },
    { key: "artwork", label: t("Artwork") },
    { key: "playback", label: t("Playback") },
  ];
  const labels = { poster: t("Poster"), backdrop: t("Backdrop"), logo: t("Logo") };
  const split = (value: string) =>
    value
      .split(",")
      .map((part) => part.trim())
      .filter(Boolean);

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy) return;
    if (!fields.title.trim()) {
      setTab("details");
      setError(t("Enter a title"));
      return;
    }
    if (search && !fields.searchTerms.trim()) {
      setTab("playback");
      return;
    }
    setError("");
    setBusy(true);
    let key = created;
    try {
      if (!key) {
        const title = await apiFetch<TitleCard>("/metadata/manual-titles", {
          method: "POST",
          body: JSON.stringify({
            ...fields,
            type,
            libraryId: seed.libraryId ?? 0,
            tags: split(tags),
            cast: split(cast),
            collections: collectionIds,
            ids: { imdb, tmdb: Number(tmdb), tvdb: Number(tvdb) },
            source: source.plugin || source.ref ? source : undefined,
            searchTerms: search ? fields.searchTerms : "",
          }),
        });
        key = title.key;
        setCreated(key);
      }
      for (const kind of kinds) {
        if (artSaved.includes(kind)) continue;
        const image = art[kind];
        if (!image?.file && !image?.url) continue;
        const query = image.url ? `?url=${encodeURIComponent(image.url)}` : "";
        await apiFetch(`/catalog/title/${encodeURIComponent(key)}/manual-artwork/${kind}${query}`, {
          method: "POST",
          headers: image.file ? { "Content-Type": "application/octet-stream" } : undefined,
          body: image.file,
        });
        setArtSaved((old) => [...old, kind]);
      }
      toast.success(t("Title created"));
      onCreated(key, source.plugin ? source : undefined);
    } catch {
      setError(key ? t("Could not save artwork") : t("Could not create title"));
      if (key) setTab("artwork");
    } finally {
      setBusy(false);
    }
  }

  return (
    <Drawer
      open
      title={t("Create title")}
      size="lg"
      onClose={() => {
        if (!busy) {
          if (created) onCreated(created, source.plugin ? source : undefined);
          else onClose();
        }
      }}
      subtabs={
        <SubtabNav ariaLabel={t("Title sections")} tabs={tabs} active={tab} onSelect={setTab} />
      }
      footer={
        <div className="flex w-full justify-end gap-2">
          <Button
            variant="outline"
            disabled={busy}
            onClick={() =>
              created ? onCreated(created, source.plugin ? source : undefined) : onClose()
            }
          >
            {created ? t("Done") : t("Cancel")}
          </Button>
          <Button type="submit" form="manual-title-create" disabled={busy}>
            {created ? t("Retry") : t("Create title")}
          </Button>
        </div>
      }
    >
      <form id="manual-title-create" onSubmit={(event) => void save(event)} className="space-y-5">
        {importNFO || fillFromLink ? (
          <div className="flex flex-wrap gap-2">
            {importNFO}
            {fillFromLink}
          </div>
        ) : null}
        <div className="flex gap-4 rounded-lg border border-border bg-surface p-3">
          <div className="grid aspect-[2/3] w-14 shrink-0 place-items-center overflow-hidden rounded bg-bg-subtle">
            {preview ? (
              <Artwork src={preview} alt="" className="size-full" />
            ) : (
              <Film size={22} aria-hidden="true" />
            )}
          </div>
          <div className="min-w-0 space-y-1">
            <p className="text-xs text-fg-muted">{t("Preview")}</p>
            <p className="break-words font-semibold">{fields.title || t("Untitled")}</p>
            <p className="text-xs text-fg-muted">
              {[
                type === "other" ? t("Other video") : t("Movie"),
                fields.year,
                fields.contentRating === "Unrated" ? t("Unrated") : fields.contentRating,
              ]
                .filter(Boolean)
                .join(" · ")}
            </p>
            {fields.summary ? (
              <p className="line-clamp-2 break-words text-sm">{fields.summary}</p>
            ) : null}
          </div>
        </div>
        {error ? (
          <p role="alert" className="text-sm text-danger">
            {error}
          </p>
        ) : null}
        {tab === "details" ? (
          <fieldset className="space-y-3" disabled={busy || !!created}>
            <ManualVideoType value={type} onChange={setType} />
            <ManualTitleFields
              fields={fields}
              onChange={(key, value) => setFields((old) => ({ ...old, [key]: value }))}
            />
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="grid gap-1 text-sm">
                {t("Tags")}
                <Input
                  value={tags}
                  onChange={(e) => setTags(e.target.value)}
                  placeholder={t("Separate with commas")}
                />
              </label>
              <label className="grid gap-1 text-sm">
                {t("Cast")}
                <Input
                  value={cast}
                  onChange={(e) => setCast(e.target.value)}
                  placeholder={t("Separate with commas")}
                />
              </label>
              {collectionOptions.length ? (
                <fieldset className="grid gap-1 text-sm sm:col-span-2">
                  <legend className="pb-1">{t("Collections")}</legend>
                  <div className="grid max-h-32 gap-1 overflow-auto rounded border border-border p-2 sm:grid-cols-2">
                    {collectionOptions.map((item) => {
                      const id = item.id!;
                      return (
                        <label key={id} className="flex min-w-0 items-center gap-2">
                          <input
                            type="checkbox"
                            checked={collectionIds.includes(id)}
                            onChange={(event) =>
                              setCollectionIds((current) =>
                                event.target.checked
                                  ? [...current, id]
                                  : current.filter((value) => value !== id),
                              )
                            }
                          />
                          <span className="truncate">{item.name}</span>
                        </label>
                      );
                    })}
                  </div>
                </fieldset>
              ) : null}
            </div>
            <div className="grid gap-3 sm:grid-cols-3">
              <label className="grid gap-1 text-sm">
                {t("IMDb ID")}
                <Input value={imdb} onChange={(e) => setImdb(e.target.value)} />
              </label>
              <label className="grid gap-1 text-sm">
                {t("TMDB ID")}
                <Input
                  type="number"
                  min={0}
                  value={tmdb}
                  onChange={(e) => setTmdb(e.target.value)}
                />
              </label>
              <label className="grid gap-1 text-sm">
                {t("TVDB ID")}
                <Input
                  type="number"
                  min={0}
                  value={tvdb}
                  onChange={(e) => setTvdb(e.target.value)}
                />
              </label>
            </div>
          </fieldset>
        ) : tab === "artwork" ? (
          <div className="grid gap-3">
            {kinds.map((kind) => (
              <fieldset
                key={kind}
                disabled={busy || artSaved.includes(kind)}
                className="grid gap-2 rounded-lg border border-border p-3"
              >
                <legend className="px-1 text-sm font-medium">{labels[kind]}</legend>
                <label className="grid gap-1 text-sm">
                  {t("Upload image")}
                  <Input
                    type="file"
                    accept="image/jpeg,image/png,image/webp"
                    onChange={(e) =>
                      setArt((old) => ({ ...old, [kind]: { file: e.target.files?.[0] } }))
                    }
                  />
                </label>
                <label className="grid gap-1 text-sm">
                  {t("Image URL")}
                  <Input
                    type="url"
                    value={art[kind]?.url ?? ""}
                    onChange={(e) => setArt((old) => ({ ...old, [kind]: { url: e.target.value } }))}
                  />
                </label>
              </fieldset>
            ))}
          </div>
        ) : (
          <fieldset disabled={busy || !!created} className="grid gap-3">
            <label className="grid gap-1 text-sm">
              {t("Source type")}
              <Select
                searchable={false}
                value={source.kind}
                onChange={(e) =>
                  setSource({
                    ...source,
                    kind: e.target.value === "lazy" ? "lazy" : "file",
                    ref: "",
                  })
                }
              >
                <option value="file">{t("Local file")}</option>
                <option value="lazy">{t("Plugin source")}</option>
              </Select>
            </label>
            <label className="grid gap-1 text-sm">
              {t("Plugin ID")}
              <Input
                value={source.plugin}
                onChange={(e) => setSource({ ...source, plugin: e.target.value })}
              />
            </label>
            <label className="grid gap-1 text-sm">
              {source.kind === "file" ? t("File path") : t("Stream ID")}
              <Input
                value={source.ref}
                onChange={(e) => setSource({ ...source, ref: e.target.value })}
              />
            </label>
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={search}
                onChange={(e) => setSearch(e.target.checked)}
              />
              {t("Enable release search")}
            </label>
            {search ? (
              <label className="grid gap-1 text-sm">
                {t("Search terms")}
                <Input
                  required
                  value={fields.searchTerms}
                  onChange={(e) => setFields({ ...fields, searchTerms: e.target.value })}
                />
              </label>
            ) : null}
          </fieldset>
        )}
      </form>
    </Drawer>
  );
}
