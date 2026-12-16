import { Button, Input } from "@braedonsaunders/appkit-ui";
import { ArrowLeft, ArrowUp, ChevronRight, ExternalLink, Folder } from "lucide-react";
import { Fragment, useEffect, useState, type ReactNode } from "react";
import { MutationError } from "../../components/feedback";
import { t, tn } from "../../i18n";
import { formatNumber } from "../../lib/format";
import {
  localFoldersApi,
  type LocalPreviewCounts,
  type ServerFolderListing,
} from "./localFoldersApi";

/** Renders a filesystem path so narrow viewports wrap after "/" or "\" instead of mid-word. */
export function BreakablePath({ path, className = "" }: { path: string; className?: string }) {
  const parts = path.split(/(?<=[/\\])/u);
  return (
    <span className={`[overflow-wrap:break-word] ${className}`.trim()}>
      {parts.map((part, index) => (
        <Fragment key={index}>
          {index > 0 ? <wbr /> : null}
          {part}
        </Fragment>
      ))}
    </span>
  );
}

function ServerFolderBrowser({
  listing,
  busy,
  error,
  onBrowse,
  pathDraft,
  onPathDraft,
}: {
  listing: ServerFolderListing | null;
  busy: boolean;
  error: unknown;
  onBrowse: (path: string) => void;
  pathDraft: string;
  onPathDraft: (next: string) => void;
}) {
  return (
    <div className="space-y-4">
      <form
        className="flex items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          const target = pathDraft.trim();
          if (target) onBrowse(target);
        }}
      >
        <Button
          type="button"
          size="sm"
          variant="ghost"
          aria-label={t("Up")}
          title={t("Up")}
          disabled={busy || !listing || !listing.parent || listing.parent === listing.path}
          onClick={() => {
            if (listing?.parent) onBrowse(listing.parent);
          }}
        >
          <ArrowUp size={16} />
        </Button>
        <div className="min-w-0 flex-1">
          <Input
            value={pathDraft}
            onChange={(e) => onPathDraft(e.target.value)}
            placeholder={t("/mnt/media or \\\\nas\\share")}
            aria-label={t("Go to folder path")}
          />
        </div>
        <Button type="submit" size="sm" variant="outline" disabled={busy || !pathDraft.trim()}>
          {t("Go")}
        </Button>
      </form>

      <a
        href="https://github.com/braedonsaunders/ether/blob/main/docs/local-files.md"
        target="_blank"
        rel="noreferrer noopener"
        className="inline-flex items-center gap-1 text-xs text-primary hover:underline max-md:min-h-10"
      >
        {t("How to add local files")} <ExternalLink size={12} aria-hidden />
      </a>

      {error ? <MutationError error={error} /> : null}

      {listing ? (
        listing.folders.length === 0 ? (
          <p className="py-4 text-center text-sm text-fg-muted">
            {t("No subfolders in this folder.")}
          </p>
        ) : (
          <ul
            aria-label={t("Subfolders")}
            className="max-h-96 divide-y divide-border overflow-auto rounded-xl border border-border bg-surface"
          >
            {listing.folders.map((entry) => (
              <li key={entry.path}>
                <button
                  type="button"
                  disabled={busy}
                  className="flex w-full items-center gap-3 px-4 py-3 text-left text-sm text-fg hover:bg-surface-hover disabled:opacity-50"
                  onClick={() => onBrowse(entry.path)}
                >
                  <Folder size={18} className="shrink-0 text-fg-muted" aria-hidden />
                  <span className="min-w-0 flex-1 break-words">{entry.name}</span>
                  <ChevronRight size={16} className="shrink-0 text-fg-subtle" aria-hidden />
                </button>
              </li>
            ))}
          </ul>
        )
      ) : null}
    </div>
  );
}

export interface FolderSourceBrowserState {
  listing: ServerFolderListing | null;
  pathDraft: string;
  setPathDraft: (next: string) => void;
  browseBusy: boolean;
  previewing: boolean;
  saving: boolean;
  error: unknown;
  chosen: string;
  counts: LocalPreviewCounts | undefined;
  loadFolder: (path: string) => Promise<void>;
  previewFolder: () => Promise<void>;
  submit: () => Promise<void>;
}

export function useFolderSourceBrowser({
  active = true,
  initialPath = "",
  onClose,
  onSave,
}: {
  active?: boolean;
  initialPath?: string;
  onClose: () => void;
  onSave: (path: string, preview?: LocalPreviewCounts) => Promise<void>;
}): FolderSourceBrowserState {
  const [listing, setListing] = useState<ServerFolderListing | null>(null);
  const [pathDraft, setPathDraft] = useState(initialPath);
  const [browseBusy, setBrowseBusy] = useState(false);
  const [preview, setPreview] = useState<{ path: string; counts: LocalPreviewCounts } | null>(null);
  const [previewing, setPreviewing] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const loadFolder = async (path: string) => {
    setBrowseBusy(true);
    setError(null);
    try {
      const res = await localFoldersApi.folders(path);
      setListing(res);
      setPathDraft(res.path);
    } catch (e) {
      setError(e);
    } finally {
      setBrowseBusy(false);
    }
  };

  useEffect(() => {
    if (!active) return;
    setPreview(null);
    setPathDraft(initialPath);
    void loadFolder(initialPath);
  }, [active, initialPath]);

  const chosen = pathDraft.trim() || listing?.path || "";

  const previewFolder = async () => {
    if (!chosen) return;
    setPreviewing(true);
    setError(null);
    try {
      const next = await localFoldersApi.preview(chosen);
      setPreview({ path: chosen, counts: next });
    } catch (e) {
      setError(e);
    } finally {
      setPreviewing(false);
    }
  };

  const counts = preview?.path === chosen ? preview.counts : undefined;

  const submit = async () => {
    if (!chosen) return;
    setSaving(true);
    setError(null);
    try {
      await onSave(chosen, counts);
      onClose();
    } catch (e) {
      setError(e);
    } finally {
      setSaving(false);
    }
  };

  return {
    listing,
    pathDraft,
    setPathDraft,
    browseBusy,
    previewing,
    saving,
    error,
    chosen,
    counts,
    loadFolder,
    previewFolder,
    submit,
  };
}

export function FolderSourceBrowserBody({ browser }: { browser: FolderSourceBrowserState }) {
  const nonZeroCounts = browser.counts
    ? [
        browser.counts.movies > 0
          ? tn(browser.counts.movies, "{count} movie", "{count} movies", {
              count: formatNumber(browser.counts.movies, 0),
            })
          : null,
        browser.counts.shows > 0
          ? tn(browser.counts.shows, "{count} show", "{count} shows", {
              count: formatNumber(browser.counts.shows, 0),
            })
          : null,
        browser.counts.needsLook > 0
          ? tn(browser.counts.needsLook, "{count} file not matched", "{count} files not matched", {
              count: formatNumber(browser.counts.needsLook, 0),
            })
          : null,
        browser.counts.personal > 0
          ? tn(browser.counts.personal, "{count} home video", "{count} home videos", {
              count: formatNumber(browser.counts.personal, 0),
            })
          : null,
        browser.counts.unreadable > 0
          ? tn(browser.counts.unreadable, "{count} unreadable file", "{count} unreadable files", {
              count: formatNumber(browser.counts.unreadable, 0),
            })
          : null,
      ].filter((item): item is string => item !== null)
    : null;

  return (
    <div className="space-y-4">
      <ServerFolderBrowser
        listing={browser.listing}
        busy={browser.browseBusy || browser.saving}
        error={browser.error}
        onBrowse={(p) => void browser.loadFolder(p)}
        pathDraft={browser.pathDraft}
        onPathDraft={browser.setPathDraft}
      />
      {nonZeroCounts ? (
        <p role="status" aria-label={t("Folder preview")} className="text-sm text-fg-muted">
          {nonZeroCounts.length > 0 ? nonZeroCounts.join(" · ") : t("No media files found")}
        </p>
      ) : null}
    </div>
  );
}

export function FolderSourceBrowserFooter({
  browser,
  submitLabel,
  onBack,
  onCancel,
  leading,
}: {
  browser: FolderSourceBrowserState;
  submitLabel: string;
  onBack?: () => void;
  onCancel?: () => void;
  leading?: ReactNode;
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div>
        {onBack ? (
          <Button variant="ghost" disabled={browser.saving} onClick={onBack}>
            <ArrowLeft size={14} />
            {t("Back")}
          </Button>
        ) : (
          leading
        )}
      </div>
      <div className="flex flex-wrap items-center justify-end gap-2">
        {onCancel ? (
          <Button variant="ghost" disabled={browser.saving} onClick={onCancel}>
            {t("Cancel")}
          </Button>
        ) : null}
        <Button
          variant="outline"
          disabled={browser.saving || browser.previewing || browser.browseBusy || !browser.chosen}
          onClick={() => void browser.previewFolder()}
        >
          {t("Preview")}
        </Button>
        <Button
          disabled={browser.saving || browser.browseBusy || !browser.chosen}
          onClick={() => void browser.submit()}
        >
          {submitLabel}
        </Button>
      </div>
    </div>
  );
}
