import { Button, Select, Spinner } from "@braedonsaunders/appkit-ui";
import { FileVideo, Folder } from "lucide-react";
import { useState } from "react";
import { ErrorPanel } from "../../../components/feedback";
import { t } from "../../../i18n";
import { apiFetch } from "../../../lib/api";
import { useAsync } from "../../../lib/hooks";
import type { AttachedSource, ManualTitleSeed } from "./CreateTitleDrawer";
import { FixMatchDrawer } from "./TitleMetadataActions";

type Root = { plugin: string; name: string; root: string };
type FileEntry = { name: string; path: string; directory: boolean; source?: AttachedSource };
type Page = { items: FileEntry[]; next?: string };

export function UnmatchedFiles({
  attachedFiles,
  onCreate,
  onMatch,
}: {
  attachedFiles: string[];
  onCreate: (seed: ManualTitleSeed) => void;
  onMatch: (key: string) => void;
}) {
  const roots = useAsync((signal) => apiFetch<Root[]>("/metadata/manual-files", { signal }), []);
  if (roots.loading) return <Spinner label={t("Loading…")} />;
  if (roots.error) return <ErrorPanel error={roots.error} onRetry={() => void roots.reload()} />;
  if (!roots.data?.length)
    return <p className="text-sm text-fg-muted">{t("No granted folders")}</p>;
  return (
    <FolderFiles
      roots={roots.data}
      attachedFiles={attachedFiles}
      onCreate={onCreate}
      onMatch={onMatch}
    />
  );
}

function FolderFiles({
  roots,
  attachedFiles,
  onCreate,
  onMatch,
}: {
  roots: Root[];
  attachedFiles: string[];
  onCreate: (seed: ManualTitleSeed) => void;
  onMatch: (key: string) => void;
}) {
  const [match, setMatch] = useState<ManualTitleSeed>();
  const [rootIndex, setRootIndex] = useState(0);
  const [folders, setFolders] = useState<FileEntry[]>([]);
  const [cursor, setCursor] = useState("");
  const root = roots[rootIndex] ?? roots[0]!;
  const path = folders.at(-1)?.path ?? "";
  const params = new URLSearchParams({ plugin: root.plugin, root: root.root, path, cursor });
  const files = useAsync(
    (signal) => apiFetch<Page>(`/metadata/manual-files?${params}`, { signal }),
    [params.toString()],
  );
  const items =
    files.data?.items.filter(
      (item) => item.source == null || !attachedFiles.includes(item.source.ref),
    ) ?? [];
  return (
    <div className="grid gap-3">
      <label className="grid max-w-lg gap-1 text-sm">
        {t("Folder")}
        <Select
          value={String(rootIndex)}
          onChange={(event) => {
            setRootIndex(Number(event.target.value));
            setFolders([]);
            setCursor("");
          }}
        >
          {roots.map((value, i) => (
            <option key={`${value.plugin}:${value.root}`} value={i}>
              {value.name} · {value.root}
            </option>
          ))}
        </Select>
      </label>
      {folders.length ? (
        <Button
          size="sm"
          variant="outline"
          className="justify-self-start"
          onClick={() => {
            setFolders((old) => old.slice(0, -1));
            setCursor("");
          }}
        >
          {t("Back")}
        </Button>
      ) : null}
      {path ? <p className="break-all text-sm text-fg-muted">{path}</p> : null}
      {files.loading ? (
        <Spinner label={t("Loading…")} />
      ) : files.error ? (
        <ErrorPanel
          error={files.error}
          onRetry={() => (cursor ? setCursor("") : void files.reload())}
        />
      ) : (
        <>
          {items.length ? (
            <ul className="divide-y divide-border rounded-lg border border-border">
              {items.map((item) => (
                <li
                  key={item.path}
                  className="flex flex-wrap items-center justify-between gap-2 p-3"
                >
                  <span className="flex min-w-0 items-center gap-2">
                    {item.directory ? <Folder size={16} /> : <FileVideo size={16} />}
                    <span className="break-all">{item.name}</span>
                  </span>
                  {item.directory ? (
                    <Button
                      size="sm"
                      variant="ghost"
                      onClick={() => {
                        setFolders([...folders, item]);
                        setCursor("");
                      }}
                    >
                      {t("Open folder")}
                    </Button>
                  ) : (
                    <div className="flex flex-wrap gap-1">
                      <Button
                        size="sm"
                        variant="ghost"
                        onClick={() =>
                          setMatch({
                            source: item.source,
                            title: item.name.replace(/\.[^.]+$/, ""),
                          })
                        }
                      >
                        {t("Fix match")}
                      </Button>
                      <Button
                        size="sm"
                        variant="outline"
                        onClick={() =>
                          onCreate({
                            source: item.source,
                            title: item.name.replace(/\.[^.]+$/, ""),
                          })
                        }
                      >
                        {t("Create title from this file")}
                      </Button>
                    </div>
                  )}
                </li>
              ))}
            </ul>
          ) : (
            <p className="text-sm text-fg-muted">{t("No unmatched files on this page")}</p>
          )}
          {files.data?.next ? (
            <Button
              size="sm"
              variant="outline"
              className="justify-self-end"
              onClick={() => {
                const next = files.data?.next;
                if (next === cursor) void files.reload();
                else setCursor(next ?? "");
              }}
            >
              {t("Next page")}
            </Button>
          ) : null}
        </>
      )}
      {match?.source ? (
        <FixMatchDrawer
          title={{ key: "", type: "movie", title: match.title ?? "" }}
          path="/metadata/manual-files"
          file={match.source}
          onClose={() => setMatch(undefined)}
          onMatch={(key) => {
            onMatch(key);
            files.setData((page) => ({
              items: (page?.items ?? []).filter((item) => item.source?.ref !== match.source?.ref),
              next: page?.next,
            }));
          }}
          onCreate={(title, year) => {
            onCreate({ ...match, title, year });
            setMatch(undefined);
          }}
        />
      ) : null}
    </div>
  );
}
