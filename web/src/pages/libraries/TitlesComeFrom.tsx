import { Folder } from "lucide-react";
import { FolderSourceBrowser } from "./FolderSourceBrowser";
import { FolderSourceRows } from "./FolderSourceRows";
import { LibrarySourcePicker, LibrarySourceRow, pickerDescription } from "./LibrarySourceRow";
import { LibraryListSourceFields, libraryListSourceID } from "./LibraryListSource";
import { isSourceComplete, newSourceFromDescriptor } from "../../lib/rules";
import type { Source } from "../../lib/contract";
import { sourceName, sourceLabel, tvdbSourceError } from "./CatalogueSources";
import {
  Button,
  Checkbox,
  SettingsSection,
  buttonVariants,
  toast,
} from "@braedonsaunders/appkit-ui";
import { useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { t } from "../../i18n";
import { formatNumber } from "../../lib/format";
import { errorMessage } from "../../lib/api";
import { useAsync, useInterval } from "../../lib/hooks";
import { librariesApi, type CatalogueSource, type Library } from "./api";
import {
  LibrarySourceIcon,
  SourceIcon,
  catalogueCapNote,
  catalogueCountLabel,
  sourceOwner,
} from "./CatalogueSources";
function arrStatus(source: CatalogueSource) {
  const counts = {
    count: formatNumber(source.itemCount ?? 0, 0),
    total: formatNumber(source.listed ?? 0, 0),
  };
  if (source.health === "loading")
    return source.listed ? t("Syncing… Added {count} of {total}", counts) : t("Syncing…");
  if (source.health === "ok")
    return source.listed
      ? t("Sync complete. Added {count} of {total}", counts)
      : t("Sync complete");
  return sourceOwner(source);
}

export function TitlesComeFrom({
  library,
  sources,
  onChange,
  children,
  onFoldersChanged,
  folders = [],
  onFolderPaths,
}: {
  library: Library;
  sources: string[];
  onChange: (sources: string[]) => void;
  children?: ReactNode;
  onFoldersChanged?: () => void;
  folders?: string[];
  onFolderPaths?: (paths: string[]) => void;
}) {
  const pluginCatalogue =
    library.source === "plugin" && Boolean(library.kind?.library.catalogueField);
  const registry = useAsync(
    (signal) => librariesApi.catalogueSources(signal, { librarySources: pluginCatalogue }),
    [JSON.stringify(sources), pluginCatalogue],
  );
  const [browsing, setBrowsing] = useState(false);
  const [draft, setDraft] = useState<string[] | null>(null);
  const [pending, setPending] = useState<string[]>([]);
  const editing = draft !== null;
  const picker = useAsync(
    (signal) =>
      editing
        ? librariesApi.catalogueSources(signal, { picker: true, librarySources: pluginCatalogue })
        : Promise.resolve(undefined),
    [editing, pluginCatalogue],
  );
  const [edited, setEdited] = useState<Record<string, Source>>({});
  const [search, setSearch] = useState("");
  const query = search.trim().toLocaleLowerCase();
  const [syncing, setSyncing] = useState(false);
  const ids = sources;
  const attached =
    registry.data?.filter((source) => source.group !== "folder" && ids.includes(source.id)) ?? [];
  const arr =
    ids.some((id) => id.startsWith("arr:")) || attached.some((source) => source.group === "arr");
  const arrRunning = attached.some(
    (source) => source.group === "arr" && source.health === "loading",
  );
  const listPending = attached.some((source) => source.parameters && source.health === "unknown");
  useInterval(() => void registry.reload(), arrRunning || listPending ? 3000 : arr ? 15000 : null);
  const sync = async () => {
    setSyncing(true);
    try {
      await librariesApi.sync(library.id);
      await registry.reload();
      toast.success(t("Sync started in the background."));
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setSyncing(false);
    }
  };
  const mediaType = String(library.mediaType ?? "movie");
  const canHaveFolders = !!onFolderPaths;
  const fixed = (id: string) =>
    library.source === "builtin" && id === (mediaType === "show" ? "tmdb-tv" : "tmdb-movies");
  const close = () => {
    setDraft(null);
    setBrowsing(false);
  };
  const save = () => {
    if (draft) {
      onFolderPaths?.(pending);
      onChange(draft.map((id) => (edited[id] ? libraryListSourceID(mediaType, edited[id]) : id)));
      setEdited({});
      setDraft(null);
    }
  };
  if (library.source === "collection")
    return <SettingsSection title={t("Titles come from")}>{children}</SettingsSection>;
  return (
    <>
      <SettingsSection>
        <div className="flex items-center justify-between gap-3 px-5 py-3">
          <h2 className="text-sm font-semibold">{t("Titles come from")}</h2>
          {(canHaveFolders || pluginCatalogue) && !arr ? (
            <Button
              size="sm"
              variant="outline"
              onClick={() => {
                setEdited({});
                setSearch("");
                setPending(folders);
                setDraft([...ids]);
              }}
            >
              {t("Change")}
            </Button>
          ) : null}
        </div>
        <FolderSourceRows
          libraryId={library.id}
          sources={library.sources ?? []}
          onChanged={onFoldersChanged}
        >
          {ids
            .filter((id) => !id.startsWith("folder:"))
            .map((id) => {
              const source = attached.find((item) => item.id === id);
              const isArr = source?.group === "arr";
              const running = source?.health === "loading";
              const status =
                source &&
                (isArr
                  ? arrStatus(source)
                  : [
                      running ? t("Syncing…") : null,
                      source.itemCount !== undefined || source.listed
                        ? catalogueCountLabel(source)
                        : null,
                    ]
                      .filter(Boolean)
                      .join(" · ") || sourceOwner(source));
              const cap = source && catalogueCapNote(source);
              const pluginHref = source?.pluginId
                ? `/plugins/installed?plugin=${encodeURIComponent(source.pluginId)}&tab=setup`
                : undefined;
              const manageHref =
                isArr && source.integrationId
                  ? `/services/overview?arr=${encodeURIComponent(source.integrationId)}`
                  : (pluginHref ??
                    (id === "tmdb-movies" || id === "tmdb-tv"
                      ? "/services/tmdb"
                      : "/services/overview"));
              return (
                <li
                  key={id}
                  className="flex flex-wrap items-center justify-between gap-3 px-5 py-3"
                >
                  <div className="flex min-w-0 flex-1 items-start gap-3">
                    <span className="mt-0.5 shrink-0">
                      {source ? (
                        <SourceIcon source={source} />
                      ) : (
                        <LibrarySourceIcon library={library} />
                      )}
                    </span>
                    <div className="min-w-0 space-y-0.5 [overflow-wrap:anywhere]">
                      <p className="font-medium">
                        {source ? sourceLabel(source) : library.pluginName || t("Unavailable")}
                      </p>
                      {source?.lastError ? (
                        <p className="text-sm text-danger">
                          {id === "tvdb"
                            ? tvdbSourceError(source.lastError)
                            : isArr
                              ? `${t("Sync failed")} — ${source.lastError === "Could not save changes" ? t("Could not save changes") : source.lastError}`
                              : source.lastError}
                        </p>
                      ) : source ? (
                        <p
                          className="text-sm text-fg-muted"
                          data-testid={cap ? "catalogue-cap-notes" : undefined}
                        >
                          {status}
                          {cap ? `. ${cap}` : null}
                        </p>
                      ) : null}
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    {isArr || source?.parameters ? (
                      <Button
                        size="sm"
                        variant="outline"
                        disabled={syncing || running}
                        onClick={() => void sync()}
                      >
                        {syncing || running ? t("Syncing…") : t("Sync now")}
                      </Button>
                    ) : null}
                    <Link
                      className={buttonVariants({ variant: "outline", size: "sm" })}
                      to={manageHref}
                    >
                      {pluginHref && source
                        ? t("Manage {app}", { app: source.owner })
                        : t("Manage in Integrations")}
                    </Link>
                  </div>
                </li>
              );
            })}
          {folders.map((path) => (
            <li key={path} className="flex items-center justify-between gap-3 px-5 py-3">
              <div className="flex min-w-0 items-center gap-3">
                <Folder size={18} className="shrink-0" aria-hidden />
                <span className="break-all font-medium">{path}</span>
              </div>
              <Button
                size="sm"
                variant="ghost"
                onClick={() => onFolderPaths?.(folders.filter((value) => value !== path))}
              >
                {t("Remove")}
              </Button>
            </li>
          ))}
        </FolderSourceRows>
        {children}
      </SettingsSection>
      {draft ? (
        <Drawer
          open
          onClose={close}
          title={t("Titles come from")}
          size="lg"
          footer={
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={close}>
                {t("Cancel")}
              </Button>
              <Button
                disabled={
                  browsing ||
                  (!draft.length && !pending.length) ||
                  draft.some((id) => edited[id] && !isSourceComplete(edited[id]))
                }
                onClick={() => void save()}
              >
                {t("Apply")}
              </Button>
            </div>
          }
        >
          {browsing ? (
            <FolderSourceBrowser
              submitLabel={t("Add folder")}
              onClose={() => setBrowsing(false)}
              onSave={async (path) => {
                if (
                  !pending.includes(path) &&
                  !registry.data?.some(
                    (source) =>
                      source.group === "folder" &&
                      draft.includes(source.id) &&
                      source.name === path,
                  )
                ) {
                  setPending([...pending, path]);
                }
              }}
            />
          ) : (
            <LibrarySourcePicker search={search} onSearch={setSearch}>
              {canHaveFolders && t("Folder on this server").toLocaleLowerCase().includes(query) ? (
                <LibrarySourceRow
                  icon={<Folder size={18} />}
                  title={t("Folder on this server")}
                  description=""
                  onClick={() => setBrowsing(true)}
                />
              ) : null}
              {pending
                .filter((path) => path.toLocaleLowerCase().includes(query))
                .map((path) => (
                  <LibrarySourceRow
                    key={path}
                    icon={<Folder size={18} />}
                    title={path}
                    description=""
                    current
                    onClick={() => setPending(pending.filter((item) => item !== path))}
                  />
                ))}
              {draft
                .filter((id) => id.startsWith("folder:"))
                .map((id) => {
                  const path =
                    registry.data?.find((source) => source.id === id)?.name ?? t("Folder");
                  return path.toLocaleLowerCase().includes(query) ? (
                    <LibrarySourceRow
                      key={id}
                      icon={<Folder size={18} />}
                      title={path}
                      description=""
                      current
                      disabled
                      onClick={() => {}}
                    />
                  ) : null;
                })}
              {registry.error ? (
                <ErrorPanel error={registry.error} onRetry={() => void registry.reload()} />
              ) : null}
              {(picker.data ?? registry.data)
                ?.filter((source) =>
                  pluginCatalogue
                    ? source.selectable &&
                      source.pluginId === library.pluginId &&
                      source.kindKey === library.kindKey &&
                      (source.enabled || ids.includes(source.id))
                    : source.group !== "plugin" &&
                      source.group !== "folder" &&
                      source.group !== "collection" &&
                      source.group !== "arr" &&
                      !source.parameters &&
                      (!library.mediaType
                        ? source.mediaTypes.some((kind) => kind === "movie" || kind === "show")
                        : source.mediaTypes.includes(mediaType)),
                )
                .filter((source) =>
                  `${sourceName(source)} ${pickerDescription(source)}`
                    .toLocaleLowerCase()
                    .includes(query),
                )
                .map((source) => (
                  <LibrarySourceRow
                    key={source.id}
                    icon={<SourceIcon source={source} />}
                    title={sourceName(source)}
                    description={
                      source.lastError
                        ? source.id === "tvdb"
                          ? tvdbSourceError(source.lastError)
                          : source.lastError
                        : pickerDescription(source)
                    }
                    disabled={fixed(source.id)}
                    current={draft.includes(source.id)}
                    onClick={() => {
                      const selected = draft.includes(source.id);
                      if (!selected && source.descriptor && !edited[source.id]) {
                        setEdited({
                          ...edited,
                          [source.id]: newSourceFromDescriptor(
                            source.descriptor,
                            mediaType === "show" ? "show" : "movie",
                          ),
                        });
                      }
                      setDraft(
                        selected ? draft.filter((id) => id !== source.id) : [...draft, source.id],
                      );
                    }}
                  />
                ))}
              {[
                ...attached,
                ...(picker.data ?? []).filter((source) => source.descriptor && !source.parameters),
              ].map((source) => {
                const fields = edited[source.id] ?? source.parameters;
                return fields && draft.includes(source.id) ? (
                  <div key={source.id} className="space-y-2">
                    <LibraryListSourceFields
                      choice={source}
                      source={fields}
                      type={mediaType === "show" ? "show" : "movie"}
                      onChange={(next) => setEdited({ ...edited, [source.id]: next })}
                    />
                    <Button
                      variant="ghost"
                      size="sm"
                      onClick={() => setDraft(draft.filter((id) => id !== source.id))}
                    >
                      {t("Remove")}
                    </Button>
                  </div>
                ) : null;
              })}
              {registry.data
                ? draft
                    .filter(
                      (id) =>
                        !id.startsWith("folder:") &&
                        !registry.data?.some((source) => source.id === id) &&
                        !picker.data?.some((source) => source.id === id),
                    )
                    .map((id) => (
                      <label
                        key={id}
                        className="flex items-center gap-3 rounded-xl border border-border p-4"
                      >
                        <Checkbox
                          checked
                          onChange={() => setDraft(draft.filter((value) => value !== id))}
                        />
                        {t("Unavailable")}
                      </label>
                    ))
                : null}
            </LibrarySourcePicker>
          )}
        </Drawer>
      ) : null}
    </>
  );
}
