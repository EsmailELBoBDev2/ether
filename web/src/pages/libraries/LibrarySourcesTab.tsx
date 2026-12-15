import { Button, confirmDialog } from "@braedonsaunders/appkit-ui";
import { Folder, Layers, Plus } from "lucide-react";
import { useState } from "react";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel, LoadingRows, MutationError } from "../../components/feedback";
import { t } from "../../i18n";
import type { Source } from "../../lib/contract";
import { useAsync, type AsyncState } from "../../lib/hooks";
import { isSourceComplete, newSourceFromDescriptor } from "../../lib/rules";
import { useStreamEvent } from "../../lib/stream";
import { librariesApi, type CatalogueSource, type CollectionSource, type Library } from "./api";
import { LibrarySourceIcon, SourceIcon, sourceLabel } from "./CatalogueSources";
import {
  BreakablePath,
  FolderSourceBrowserBody,
  FolderSourceBrowserFooter,
  useFolderSourceBrowser,
} from "./FolderSourceBrowser";
import { LibraryCollectionSourceRow, collectionSupportsKind } from "./LibraryCollectionSourceRow";
import { LibraryListSourceFields, libraryListSourceID } from "./LibraryListSource";
import { LibrarySourceChoices } from "./LibrarySourceChoices";
import { LibrarySourcePicker, LibrarySourceRow, pickerDescription } from "./LibrarySourceRow";
import { localFoldersApi } from "./localFoldersApi";

export function canEditLibrarySources(library: Library) {
  return (
    !library.presentations.adapterOnly &&
    !library.sources?.some((id) => id.startsWith("arr:")) &&
    (library.source === "builtin" ||
      library.source === "catalogue" ||
      library.source === "collection" ||
      (library.source === "plugin" && !!library.kind?.library.catalogueField))
  );
}

const isFolder = (id: string) => /^folder:[1-9]\d*$/.test(id);

export function LibrarySourcesTab({
  library,
  onSaved,
}: {
  library: Library;
  onSaved: (saved?: Library) => Promise<void>;
}) {
  const ids = library.sources ?? [];
  const fromCollection = library.source === "collection";
  const plugin = library.source === "plugin";
  const registry = useAsync(
    (signal) =>
      fromCollection
        ? Promise.resolve([])
        : librariesApi.catalogueSources(signal, { librarySources: plugin }),
    [JSON.stringify(ids), fromCollection, plugin],
  );
  const collections = useAsync(
    (signal) => (fromCollection ? librariesApi.listCollectionSources(signal) : Promise.resolve([])),
    [fromCollection],
  );
  useStreamEvent("plugins.changed", () => void registry.reload());
  useStreamEvent("livetv.changed", () => void registry.reload());

  const [editor, setEditor] = useState<{ id?: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const collection = collections.data?.find((item) => item.id === library.collectionId);
  const fixed =
    library.source === "builtin"
      ? library.mediaType === "show"
        ? "tmdb-tv"
        : "tmdb-movies"
      : undefined;
  const load = fromCollection ? collections : registry;

  const remove = async (id: string) => {
    if (busy || id === fixed || ids.length <= 1) return;
    setBusy(true);
    setError(null);
    try {
      if (isFolder(id)) {
        const confirmed = await confirmDialog({
          title: t("Remove folder"),
          message: t("Stop using “{path}” in this library?", {
            path: registry.data?.find((source) => source.id === id)?.name ?? t("Folder"),
          }),
          confirmLabel: t("Remove folder"),
          cancelLabel: t("Cancel"),
          tone: "danger",
        });
        if (!confirmed) return;
        await localFoldersApi.removeRoot(Number(id.slice("folder:".length)));
        await onSaved();
      } else {
        const saved = await librariesApi.patch(library.id, {
          sources: ids.filter((item) => item !== id),
        });
        await onSaved(saved);
      }
    } catch (error) {
      setError(error);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="space-y-3">
      {!fromCollection ? (
        <div className="flex justify-end">
          <Button variant="outline" disabled={busy} onClick={() => setEditor({})}>
            <Plus size={16} />
            {t("Add source")}
          </Button>
        </div>
      ) : null}
      <MutationError error={error} />
      {load.loading && !load.data ? <LoadingRows rows={2} /> : null}
      {load.error ? <ErrorPanel error={load.error} onRetry={() => void load.reload()} /> : null}
      {load.data && !fromCollection && ids.length === 0 ? (
        <p className="text-sm text-fg-muted">{t("No sources yet")}</p>
      ) : null}
      {load.data && (fromCollection || ids.length > 0) ? (
        <ul aria-label={t("Sources")} className="space-y-2">
          {fromCollection ? (
            <li>
              {collection ? (
                <LibraryCollectionSourceRow collection={collection} onClick={() => setEditor({})} />
              ) : (
                <LibrarySourceRow
                  icon={<Layers size={18} />}
                  title={t("Collection")}
                  description={t("Unavailable")}
                  onClick={() => setEditor({})}
                />
              )}
            </li>
          ) : (
            ids.map((id) => {
              const source = registry.data?.find((entry) => entry.id === id);
              const folder = isFolder(id);
              return (
                <li key={id} className="flex items-center gap-2">
                  <LibrarySourceRow
                    icon={
                      folder ? (
                        <Folder size={18} />
                      ) : source ? (
                        <SourceIcon source={source} />
                      ) : (
                        <LibrarySourceIcon library={library} />
                      )
                    }
                    title={
                      folder && source ? (
                        <BreakablePath path={source.name} />
                      ) : source ? (
                        sourceLabel(source)
                      ) : folder ? (
                        t("Folder")
                      ) : (
                        t("Unavailable")
                      )
                    }
                    description={
                      folder || !source ? "" : pickerDescription(source, library.mediaType)
                    }
                    disabled={busy || id === fixed}
                    onClick={() => setEditor({ id })}
                  />
                  {id !== fixed ? (
                    <Button
                      variant="ghost"
                      disabled={busy || ids.length <= 1}
                      onClick={() => void remove(id)}
                    >
                      {t("Remove")}
                    </Button>
                  ) : null}
                </li>
              );
            })
          )}
        </ul>
      ) : null}
      {load.data && (fromCollection || ids.length === 1) ? (
        <p className="text-sm text-fg-muted">{t("A library needs at least one source.")}</p>
      ) : null}
      {editor ? (
        <LibrarySourceDrawer
          library={library}
          sourceID={editor.id}
          source={registry.data?.find((entry) => entry.id === editor.id)}
          collections={collections}
          onClose={() => setEditor(null)}
          onSaved={async (saved) => {
            await onSaved(saved);
            await registry.reload();
          }}
        />
      ) : null}
    </div>
  );
}

function LibrarySourceDrawer({
  library,
  sourceID,
  source,
  collections,
  onClose,
  onSaved,
}: {
  library: Library;
  sourceID?: string;
  source?: CatalogueSource;
  collections: AsyncState<CollectionSource[]>;
  onClose: () => void;
  onSaved: (saved?: Library) => Promise<void>;
}) {
  const ids = library.sources ?? [];
  const plugin = library.source === "plugin";
  const fromCollection = library.source === "collection";
  const editingFolder = !!sourceID && isFolder(sourceID);
  const editing = !!sourceID || fromCollection;
  const preferredType = library.mediaType || source?.mediaTypes[0] || "movie";
  const [search, setSearch] = useState("");
  const [choice, setChoice] = useState(source?.parameters ? source : null);
  const [parameters, setParameters] = useState<Source | undefined>(source?.parameters);
  const [type, setType] = useState(preferredType);
  const [collection, setCollection] = useState(library.collectionId);
  const [browsing, setBrowsing] = useState(editingFolder);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const picker = useAsync(
    (signal) =>
      fromCollection || editingFolder
        ? Promise.resolve(undefined)
        : librariesApi.catalogueSourcesRegistry(signal, { picker: true, librarySources: plugin }),
    [fromCollection, editingFolder, plugin],
  );
  useStreamEvent("plugins.changed", () => void picker.reload());
  useStreamEvent("livetv.changed", () => void picker.reload());
  const nextID = choice && (parameters ? libraryListSourceID(type, parameters) : choice.id);
  const folderAllowed = !plugin && !fromCollection;
  const close = () => {
    if (!busy && !folderBrowser.saving) onClose();
  };
  const folderBrowser = useFolderSourceBrowser({
    active: browsing,
    initialPath: editingFolder ? (source?.name ?? "") : "",
    onClose,
    onSave: async (path) => {
      if (editingFolder) {
        await localFoldersApi.editRoot(Number(sourceID.slice("folder:".length)), path);
        await onSaved();
      } else {
        const saved = await librariesApi.patch(library.id, {
          sources: sourceID ? ids.filter((item) => item !== sourceID) : ids,
          folderPaths: [path],
        });
        await onSaved(saved);
      }
    },
  });
  const save = async () => {
    if (busy || (fromCollection ? !collection : !nextID)) return;
    setBusy(true);
    setError(null);
    try {
      const saved = await librariesApi.patch(
        library.id,
        fromCollection
          ? { collectionId: collection }
          : {
              sources: sourceID
                ? ids.map((id) => (id === sourceID ? nextID : id))
                : [...ids, nextID],
            },
      );
      await onSaved(saved);
      onClose();
    } catch (error) {
      setError(error);
    } finally {
      setBusy(false);
    }
  };
  const options = picker.data?.sources.filter((option) => {
    if (option.group === "folder" || option.group === "collection" || option.group === "arr")
      return false;
    if (plugin)
      return (
        option.selectable &&
        option.enabled &&
        option.pluginId === library.pluginId &&
        option.kindKey === library.kindKey
      );
    if (option.group === "plugin" && !option.descriptor) return false;
    return library.mediaType
      ? option.mediaTypes.includes(library.mediaType)
      : option.mediaTypes.some((kind) => kind === "movie" || kind === "show");
  });

  return (
    <Drawer
      open
      size="lg"
      title={editing ? t("Change source") : t("Add source")}
      onClose={close}
      footer={
        browsing ? (
          <FolderSourceBrowserFooter
            browser={folderBrowser}
            submitLabel={editing ? t("Save") : t("Add folder")}
            onBack={editingFolder ? undefined : () => setBrowsing(false)}
            onCancel={close}
          />
        ) : (
          <div className="flex w-full flex-wrap justify-end gap-2">
            {choice?.descriptor && !fromCollection ? (
              <Button
                variant="ghost"
                disabled={busy}
                onClick={() => {
                  setChoice(null);
                  setParameters(undefined);
                }}
              >
                {t("Back")}
              </Button>
            ) : null}
            <Button variant="ghost" disabled={busy} onClick={close}>
              {t("Cancel")}
            </Button>
            <Button
              disabled={
                busy ||
                (fromCollection
                  ? !collection || collection === library.collectionId
                  : !nextID ||
                    nextID === sourceID ||
                    ids.includes(nextID) ||
                    (!!parameters && !isSourceComplete(parameters)))
              }
              onClick={() => void save()}
            >
              {t("Save")}
            </Button>
          </div>
        )
      }
    >
      <MutationError error={error} />
      {browsing ? (
        <FolderSourceBrowserBody browser={folderBrowser} />
      ) : fromCollection ? (
        <LibrarySourcePicker search={search} onSearch={setSearch}>
          {collections.error ? (
            <ErrorPanel error={collections.error} onRetry={() => void collections.reload()} />
          ) : null}
          {collections.loading && !collections.data ? <LoadingRows rows={2} /> : null}
          <div className="space-y-2">
            {collections.data
              ?.filter(
                (item) =>
                  collectionSupportsKind(item, preferredType) &&
                  item.name.toLocaleLowerCase().includes(search.trim().toLocaleLowerCase()),
              )
              .map((item) => (
                <LibraryCollectionSourceRow
                  key={item.id}
                  collection={item}
                  current={item.id === collection}
                  disabled={busy}
                  onClick={() => setCollection(item.id)}
                />
              ))}
          </div>
        </LibrarySourcePicker>
      ) : choice?.descriptor && parameters ? (
        <LibraryListSourceFields
          choice={choice}
          source={parameters}
          onChange={setParameters}
          type={type}
          onType={library.mediaType ? undefined : setType}
          kinds={picker.data?.kinds}
        />
      ) : (
        <LibrarySourceChoices
          search={search}
          onSearch={setSearch}
          sources={options}
          loading={picker.loading}
          error={picker.error}
          onRetry={() => void picker.reload()}
          onClose={close}
          onFolders={folderAllowed ? () => setBrowsing(true) : undefined}
          busy={busy}
          picked={choice ? [choice] : []}
          isDisabled={(option) => ids.includes(option.id) || option.enabled === false}
          onPick={(option) => {
            const media =
              library.mediaType ||
              (option.mediaTypes.includes(preferredType)
                ? preferredType
                : (option.mediaTypes[0] ?? "movie"));
            setChoice(option);
            setType(media);
            setParameters(
              option.descriptor
                ? newSourceFromDescriptor(option.descriptor, media === "show" ? "show" : "movie")
                : undefined,
            );
          }}
        />
      )}
    </Drawer>
  );
}
