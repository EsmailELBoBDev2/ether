import { Button, Popover, confirmDialog, toast } from "@braedonsaunders/appkit-ui";
import { Ellipsis, Folder, FolderOpen, Link2, Trash2 } from "lucide-react";
import { useState, type ReactNode } from "react";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { MenuItem } from "../plugins/MenuItem";
import { t, tn } from "../../i18n";
import { errorMessage } from "../../lib/api";
import { formatNumber, parseTime, relativeTime } from "../../lib/format";
import { useAsync, useInterval } from "../../lib/hooks";
import { FolderSourceBrowser } from "./FolderSourceBrowser";
import { LocalNeedsLookTab } from "./LocalFoldersLibrary";
import { localFoldersApi, plainOfflineReason, type LocalFolderRoot } from "./localFoldersApi";

function folderScanLabel(root: LocalFolderRoot): string | null {
  const progress = root.progress;
  if (progress?.phase === "walking") return t("Looking for files…");
  if (progress?.phase === "matching" || progress?.phase === "probing") {
    if (progress.total > 0) {
      const counts = {
        done: formatNumber(progress.done, 0),
        total: formatNumber(progress.total, 0),
      };
      return progress.phase === "matching"
        ? t("Matching titles · {done} / {total} folders", counts)
        : t("Checking file details · {done} / {total}", counts);
    }
    return progress.phase === "matching" ? t("Matching titles…") : t("Checking file details…");
  }
  const finished = parseTime(root.lastScanFinished);
  const started = parseTime(root.lastScanStarted);
  if (root.progress === undefined && started && (!finished || started > finished)) {
    return t("Scanning…");
  }
  return finished ? t("Last scan {time}", { time: relativeTime(finished) }) : null;
}

export function FolderSourceRows({
  libraryId,
  sources,
  onChanged,
  children,
}: {
  libraryId: number;
  sources: string[];
  onChanged?: () => void;
  children?: ReactNode;
}) {
  const folderIDs = sources.filter((id) => id.startsWith("folder:")).join(",");
  const roots = useAsync(
    (signal) => (folderIDs ? localFoldersApi.listRoots(libraryId, signal) : Promise.resolve([])),
    [libraryId, folderIDs],
  );
  const [drawer, setDrawer] = useState<{
    root: LocalFolderRoot;
    mode: "change" | "links" | "unmatched";
  } | null>(null);
  const [menuRoot, setMenuRoot] = useState<number | null>(null);
  const [busy, setBusy] = useState<number | null>(null);
  const scanning = (root: LocalFolderRoot) =>
    Boolean(root.progress) ||
    (root.progress === undefined &&
      (parseTime(root.lastScanStarted)?.getTime() ?? 0) >
        (parseTime(root.lastScanFinished)?.getTime() ?? 0));
  useInterval(roots.reloadIfIdle, roots.data?.some(scanning) ? 1500 : null);
  const mutate = async (root: LocalFolderRoot, action: () => Promise<unknown>) => {
    setBusy(root.id);
    try {
      await action();
      await roots.reload();
      onChanged?.();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(null);
    }
  };
  const remove = async (root: LocalFolderRoot) => {
    const confirmed = await confirmDialog({
      title: t("Remove folder"),
      message: t("Stop using “{path}” in this library?", { path: root.path }),
      confirmLabel: t("Remove folder"),
      cancelLabel: t("Cancel"),
      tone: "danger",
    });
    if (confirmed) await mutate(root, () => localFoldersApi.removeRoot(root.id));
  };
  return (
    <>
      {roots.error ? <ErrorPanel error={roots.error} onRetry={() => void roots.reload()} /> : null}
      <ul aria-label={t("Library sources")} className="divide-y divide-border">
        {children}
        {roots.data?.map((root) => (
          <li key={root.id} className="flex flex-wrap items-center justify-between gap-3 px-5 py-3">
            <div className="flex min-w-0 flex-1 items-start gap-3">
              <Folder size={18} className="mt-0.5 shrink-0" aria-hidden />
              <div className="min-w-0 space-y-0.5">
                <p className="break-all font-medium">{root.path}</p>
                <div className="flex flex-wrap gap-x-3 text-sm text-fg-muted">
                  <span title={root.online ? undefined : plainOfflineReason(root.offlineReason)}>
                    {!root.online
                      ? t("Offline")
                      : scanning(root)
                        ? (folderScanLabel(root) ?? t("Scanning…"))
                        : t("Online")}
                  </span>
                  {root.online && !scanning(root) && folderScanLabel(root) ? (
                    <span>{folderScanLabel(root)}</span>
                  ) : null}
                  {root.needsLookCount > 0 ? (
                    <button
                      type="button"
                      className="text-link hover:underline"
                      onClick={() => setDrawer({ root, mode: "unmatched" })}
                    >
                      {tn(
                        root.needsLookCount,
                        "{count} file not matched",
                        "{count} files not matched",
                        { count: formatNumber(root.needsLookCount, 0) },
                      )}
                    </button>
                  ) : null}
                  {root.unreadableCount > 0 ? (
                    <span>
                      {tn(
                        root.unreadableCount,
                        "{count} unreadable file",
                        "{count} unreadable files",
                        {
                          count: formatNumber(root.unreadableCount, 0),
                        },
                      )}
                    </span>
                  ) : null}
                </div>
                {root.linkMount ? (
                  <p className="break-all text-sm text-fg-muted">
                    {t("Links can point to {path}", { path: root.linkMount })}
                  </p>
                ) : null}
              </div>
            </div>
            <div className="flex flex-wrap gap-2">
              <Button
                size="sm"
                variant="outline"
                disabled={busy === root.id || scanning(root)}
                onClick={() => void mutate(root, () => localFoldersApi.rescanRoot(root.id))}
              >
                {t("Rescan")}
              </Button>
              <Popover
                open={menuRoot === root.id}
                onOpenChange={(open) => setMenuRoot(open ? root.id : null)}
                align="end"
                className="w-52 p-1"
                trigger={
                  <Button
                    size="sm"
                    variant="ghost"
                    aria-label={t("More actions")}
                    aria-haspopup="menu"
                    aria-expanded={menuRoot === root.id}
                    onClick={() => setMenuRoot(menuRoot === root.id ? null : root.id)}
                  >
                    <Ellipsis size={18} />
                  </Button>
                }
              >
                <div role="menu" aria-label={root.path}>
                  <MenuItem
                    icon={<FolderOpen size={14} />}
                    label={t("Change folder")}
                    onClick={() => {
                      setMenuRoot(null);
                      setDrawer({ root, mode: "change" });
                    }}
                  />
                  <MenuItem
                    icon={<Link2 size={14} />}
                    label={t("Links may open…")}
                    onClick={() => {
                      setMenuRoot(null);
                      setDrawer({ root, mode: "links" });
                    }}
                  />
                  <MenuItem
                    icon={<Trash2 size={14} />}
                    label={t("Remove")}
                    danger
                    disabled={busy === root.id}
                    onClick={() => {
                      setMenuRoot(null);
                      void remove(root);
                    }}
                  />
                </div>
              </Popover>
            </div>
          </li>
        ))}
      </ul>
      {drawer ? (
        <Drawer
          open
          size="lg"
          onClose={() => setDrawer(null)}
          title={
            drawer.mode === "unmatched"
              ? t("Unmatched files")
              : drawer.mode === "links"
                ? t("Links may open…")
                : t("Change folder")
          }
        >
          {drawer.mode === "unmatched" ? (
            <LocalNeedsLookTab
              libraryId={libraryId}
              rootId={drawer.root.id}
              roots={[drawer.root]}
              onResolved={async () => {
                await roots.reload();
              }}
            />
          ) : (
            <>
              {drawer.mode === "links" && drawer.root.linkMount ? (
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() =>
                    void mutate(drawer.root, async () => {
                      await localFoldersApi.setLinkMount(drawer.root.id, "");
                      setDrawer(null);
                    })
                  }
                >
                  {t("Clear link folder")}
                </Button>
              ) : null}
              <FolderSourceBrowser
                initialPath={drawer.mode === "links" ? drawer.root.linkMount : drawer.root.path}
                submitLabel={t("Save folder")}
                onClose={() => setDrawer(null)}
                onSave={async (path) => {
                  if (drawer.mode === "links")
                    await localFoldersApi.setLinkMount(drawer.root.id, path);
                  else await localFoldersApi.editRoot(drawer.root.id, path);
                  await roots.reload();
                  onChanged?.();
                }}
              />
            </>
          )}
        </Drawer>
      ) : null}
    </>
  );
}
