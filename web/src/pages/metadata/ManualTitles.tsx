import {
  Badge,
  Button,
  EmptyState,
  Spinner,
  toast,
  type ContextMenuEntry,
} from "@braedonsaunders/appkit-ui";
import { Check, Film, LockKeyhole, Pencil, Plus, RotateCcw } from "lucide-react";
import { useState } from "react";
import { ActionMenu } from "../../components/ActionMenu";
import { Artwork } from "../../components/Artwork";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { localized, t } from "../../i18n";
import { apiFetch } from "../../lib/api";
import type { TitleCard } from "../../lib/contract";
import { useAsync } from "../../lib/hooks";
import { CreateTitleDrawer } from "../libraries/browser/CreateTitleDrawer";
import { editTitleDetails } from "../libraries/browser/EditTitleDetails";
import { fieldLabels, type Fields } from "../libraries/browser/ManualTitleFields";
import { TitleInspector } from "../libraries/browser/TitleInspector";
import { MetadataWorkspace } from "./MetadataWorkspace";

type Filter = "all" | "manual" | "edited" | "suggestions";
type Match = TitleCard & { source: string; providerId: string };
type TitleKind = "manual" | "edited" | "suggestions";
type Title = TitleCard & { locked?: string[]; match?: Match; _kind?: TitleKind };
type Page = { items: Title[]; next?: string };

const FILTERS = localized(() => [
  { key: "all" as const, label: t("All") },
  { key: "manual" as const, label: t("Added") },
  { key: "edited" as const, label: t("Edited") },
  { key: "suggestions" as const, label: t("Suggestions") },
]);

function isInteractiveTarget(target: EventTarget | null): boolean {
  return (
    target instanceof Element &&
    Boolean(
      target.closest(
        "a, button, input, select, textarea, [role='menu'], [role='menuitem'], [data-ui-overlay]",
      ),
    )
  );
}

export function ManualTitles() {
  const [filter, setFilter] = useState<Filter>("all");
  const [cursor, setCursor] = useState("");
  const [selected, setSelected] = useState<string[]>([]);
  const [open, setOpen] = useState("");
  const [reviewingMatch, setReviewingMatch] = useState<Title | null>(null);
  const [creating, setCreating] = useState(false);
  const [busy, setBusy] = useState(false);

  const titles = useAsync<Page>(
    async (signal) => {
      if (filter === "all") {
        const [manual, edited, suggestions] = await Promise.all([
          apiFetch<Page>("/metadata/manual-titles?list=manual", { signal }),
          apiFetch<Page>("/metadata/manual-titles?list=edited", { signal }),
          apiFetch<Page>("/metadata/manual-titles?list=suggestions", { signal }),
        ]);
        const seen = new Map<string, Title>();
        for (const item of suggestions.items ?? []) {
          seen.set(item.key, { ...item, _kind: "suggestions" });
        }
        for (const item of manual.items ?? []) {
          if (!seen.has(item.key)) seen.set(item.key, { ...item, _kind: "manual" });
        }
        for (const item of edited.items ?? []) {
          if (!seen.has(item.key)) seen.set(item.key, { ...item, _kind: "edited" });
        }
        return { items: [...seen.values()] };
      }
      const query = new URLSearchParams({ list: filter, after: cursor });
      const page = await apiFetch<Page>(`/metadata/manual-titles?${query}`, { signal });
      return {
        ...page,
        items: (page.items ?? []).map((item) => ({ ...item, _kind: filter })),
      };
    },
    [filter, cursor],
  );

  const labels = fieldLabels();

  async function reset(keys: string[] = selected) {
    if (!keys.length) return;
    setBusy(true);
    try {
      for (const key of keys) await editTitleDetails(key, { resetAll: true });
      toast.success(t("Changes saved"));
    } catch {
      toast.error(t("Could not save changes"));
    } finally {
      setBusy(false);
      setSelected((prev) => prev.filter((k) => !keys.includes(k)));
      void titles.reload();
    }
  }

  async function applyMatch(title: Title) {
    if (!title.match) return;
    setBusy(true);
    try {
      const { key } = await apiFetch<{ key: string }>(
        `/catalog/title/${encodeURIComponent(title.key)}/match`,
        {
          method: "PUT",
          body: JSON.stringify({ source: title.match.source, providerId: title.match.providerId }),
        },
      );
      setReviewingMatch(null);
      setOpen(key);
      void titles.reload();
    } catch {
      toast.error(t("Could not apply match"));
    } finally {
      setBusy(false);
    }
  }

  const openTitle = (title: Title) => {
    if (title.match) setReviewingMatch(title);
    else setOpen(title.key);
  };

  const rowMenuItems = (title: Title): ContextMenuEntry[] => {
    if (title.match) {
      return [
        {
          key: "apply",
          label: t("Apply match"),
          icon: Check,
          disabled: busy,
          onSelect: () => void applyMatch(title),
        },
        {
          key: "inspect",
          label: t("Inspect title"),
          icon: Pencil,
          onSelect: () => setOpen(title.key),
        },
      ];
    }
    const items: ContextMenuEntry[] = [
      {
        key: "edit",
        label: t("Edit"),
        icon: Pencil,
        onSelect: () => setOpen(title.key),
      },
    ];
    if (title._kind === "edited" || Boolean(title.locked?.length)) {
      items.push(
        { key: "sep", separator: true },
        {
          key: "reset",
          label: t("Reset to source"),
          icon: RotateCcw,
          disabled: busy,
          onSelect: () => void reset([title.key]),
        },
      );
    }
    return items;
  };

  const kindLabel = (kind?: TitleKind) => {
    if (kind === "suggestions") return t("Suggestion");
    if (kind === "edited") return t("Edited");
    return t("Added");
  };

  return (
    <>
      <MetadataWorkspace
        fullWidth
        aside={null}
        actions={
          <Button size="sm" onClick={() => setCreating(true)}>
            <Plus size={15} />
            {t("Add title")}
          </Button>
        }
        main={
          <div className="mx-auto w-full max-w-4xl space-y-4 p-4 sm:p-6">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="metadata-view-switch" role="group" aria-label={t("Filter titles")}>
                {FILTERS.map((f) => (
                  <button
                    key={f.key}
                    type="button"
                    aria-pressed={filter === f.key}
                    onClick={() => {
                      setFilter(f.key);
                      setCursor("");
                      setSelected([]);
                      setReviewingMatch(null);
                    }}
                  >
                    {f.label}
                  </button>
                ))}
              </div>
              {filter === "edited" && selected.length > 0 ? (
                <Button size="sm" variant="outline" disabled={busy} onClick={() => void reset()}>
                  {t("Reset selected to source")}
                </Button>
              ) : null}
            </div>

            {titles.loading ? (
              <Spinner label={t("Loading…")} />
            ) : titles.error ? (
              <ErrorPanel error={titles.error} onRetry={() => void titles.reload()} />
            ) : titles.data?.items.length ? (
              <ul className="divide-y divide-border rounded-lg border border-border bg-surface">
                {titles.data.items.map((title) => (
                  <li
                    key={title.key}
                    className="flex cursor-pointer items-center gap-3 px-3 py-2.5 transition-colors hover:bg-surface-hover/50"
                    onClick={(e) => {
                      if (isInteractiveTarget(e.target)) return;
                      openTitle(title);
                    }}
                  >
                    {filter === "edited" ? (
                      <input
                        type="checkbox"
                        aria-label={title.title}
                        checked={selected.includes(title.key)}
                        disabled={busy}
                        onClick={(e) => e.stopPropagation()}
                        onChange={(event) =>
                          setSelected(
                            event.target.checked
                              ? [...selected, title.key]
                              : selected.filter((key) => key !== title.key),
                          )
                        }
                      />
                    ) : null}
                    <button
                      type="button"
                      className="flex min-w-0 flex-1 items-center gap-3 text-left focus-visible:outline-none focus-visible:underline"
                      onClick={() => openTitle(title)}
                    >
                      <Artwork
                        src={title.poster}
                        alt=""
                        className="aspect-[2/3] w-9 shrink-0 rounded"
                      />
                      <div className="min-w-0 flex-1 space-y-0.5">
                        <div className="flex items-center gap-2">
                          <span className="truncate text-sm font-medium text-fg">
                            {title.title}
                          </span>
                          {title.year ? (
                            <span className="shrink-0 text-xs text-fg-muted">{title.year}</span>
                          ) : null}
                        </div>
                        {title.match ? (
                          <p className="truncate text-xs text-fg-muted">
                            {t("Suggested match: {title}", {
                              title: title.match.year
                                ? `${title.match.title} (${title.match.year})`
                                : title.match.title,
                            })}
                          </p>
                        ) : title.locked?.length ? (
                          <p className="flex items-center gap-1 truncate text-xs text-fg-muted">
                            <LockKeyhole size={12} aria-label={t("Locked")} />
                            {title.locked
                              .map((field) =>
                                field === "stillImage"
                                  ? t("Still image")
                                  : labels[field as keyof Fields],
                              )
                              .filter(Boolean)
                              .join(" · ")}
                          </p>
                        ) : null}
                      </div>
                      <Badge
                        variant={title._kind === "suggestions" ? "warning" : "secondary"}
                        className="shrink-0"
                      >
                        {kindLabel(title._kind)}
                      </Badge>
                    </button>
                    <ActionMenu
                      label={t("More actions for {name}", { name: title.title })}
                      disabled={busy}
                      items={rowMenuItems(title)}
                    />
                  </li>
                ))}
              </ul>
            ) : (
              <EmptyState icon={<Film />} title={t("No titles found")} />
            )}

            {titles.data?.next ? (
              <div className="flex justify-end">
                <Button
                  size="sm"
                  variant="outline"
                  disabled={busy}
                  onClick={() => {
                    setCursor(titles.data?.next ?? "");
                    setSelected([]);
                  }}
                >
                  {t("Next page")}
                </Button>
              </div>
            ) : null}
          </div>
        }
      />

      <Drawer
        open={reviewingMatch !== null}
        onClose={() => setReviewingMatch(null)}
        title={reviewingMatch?.title ?? t("Suggested match")}
        size="md"
        footer={
          reviewingMatch?.match ? (
            <div className="flex w-full flex-wrap items-center justify-between gap-2">
              <Button
                variant="ghost"
                disabled={busy}
                onClick={() => {
                  const key = reviewingMatch.key;
                  setReviewingMatch(null);
                  setOpen(key);
                }}
              >
                {t("Inspect title")}
              </Button>
              <div className="flex flex-wrap gap-2">
                <Button variant="outline" disabled={busy} onClick={() => setReviewingMatch(null)}>
                  {t("Cancel")}
                </Button>
                <Button disabled={busy} onClick={() => void applyMatch(reviewingMatch)}>
                  {t("Apply match")}
                </Button>
              </div>
            </div>
          ) : null
        }
      >
        {reviewingMatch?.match ? (
          <div className="space-y-4">
            <div className="flex items-center gap-3">
              <Artwork
                src={reviewingMatch.match.poster}
                alt=""
                className="aspect-[2/3] w-14 shrink-0 rounded"
              />
              <div className="min-w-0">
                <p className="text-sm font-semibold text-fg">
                  {reviewingMatch.match.title}
                  {reviewingMatch.match.year ? ` (${reviewingMatch.match.year})` : ""}
                </p>
                <p className="text-xs text-fg-muted">
                  {reviewingMatch.match.source.toUpperCase()} · {reviewingMatch.match.providerId}
                </p>
              </div>
            </div>
            <p className="text-sm leading-relaxed text-fg-muted">
              {t("Watch history, favourites, collections and saved releases move to {title}.", {
                title: reviewingMatch.match.year
                  ? `${reviewingMatch.match.title} (${reviewingMatch.match.year})`
                  : reviewingMatch.match.title,
              })}
            </p>
          </div>
        ) : null}
      </Drawer>

      {creating ? (
        <CreateTitleDrawer
          seed={{}}
          onClose={() => setCreating(false)}
          onCreated={(key) => {
            setCreating(false);
            setOpen(key);
            void titles.reload();
          }}
        />
      ) : null}
      {open ? (
        <TitleInspector
          key={open}
          titleKey={open}
          onClose={() => setOpen("")}
          onMatch={setOpen}
          onLibraryChange={() => void titles.reload()}
        />
      ) : null}
    </>
  );
}
