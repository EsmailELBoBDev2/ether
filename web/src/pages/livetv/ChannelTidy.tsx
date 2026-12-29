import { Button, Checkbox, toast } from "@braedonsaunders/appkit-ui";
import { useEffect, useMemo, useRef, useState } from "react";
import { Artwork } from "../../components/Artwork";
import { t, tn } from "../../i18n";
import { formatNumber } from "../../lib/format";
import type { Channel, ChannelSummary } from "./model";
import {
  policyIndex,
  previewPageSize,
  tidy,
  type Page,
  type Policies,
  type Request,
  type TidyGroup,
} from "./tidy";

function label(restore = false) {
  return restore ? t("Restore names and logos") : t("Clean up");
}

export function useGroupPolicies(channels: ChannelSummary[] | null) {
  const [policies, setPolicies] = useState<Policies>();
  const [failed, setFailed] = useState(false);
  const [retry, setRetry] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    setFailed(false);
    tidy
      .policies(controller.signal)
      .then((data) => {
        if (controller.signal.aborted) return;
        setPolicies(data);
      })
      .catch(() => {
        if (!controller.signal.aborted) {
          setFailed(true);
          setPolicies(undefined);
        }
      });
    return () => controller.abort();
  }, [channels, retry]);
  return useMemo(
    () => ({
      policies,
      failed,
      reload: () => setRetry((n) => n + 1),
      clean: policyIndex(policies?.clean ?? {}),
    }),
    [policies, failed],
  );
}
type Rules = ReturnType<typeof useGroupPolicies>;
export type GroupControls = { rules: Rules; review: (request: Request) => void };

export function GroupState({ rules, group }: { rules: Rules; group: TidyGroup }) {
  return rules.clean(group) ? (
    <span className="block text-xs text-primary">{t("Clean up on")}</span>
  ) : null;
}

export function GroupActions({
  rules,
  review,
  groups,
  disabled,
}: { groups: TidyGroup[] | null; disabled: boolean } & GroupControls) {
  if (rules.failed)
    return (
      <Button size="sm" onClick={rules.reload}>
        {t("Try again")}
      </Button>
    );
  const scope = rules.policies?.clean;
  const some = groups ? groups.some(rules.clean) : scope?.all || scope?.groups?.length;
  const every = groups ? groups.every(rules.clean) : scope?.all && !scope.except?.length;
  return (
    <>
      {[false, true].map((restore) =>
        (restore ? !some : every) ? null : (
          <Button
            key={String(restore)}
            size="sm"
            variant="outline"
            className="h-auto max-w-full whitespace-normal text-primary"
            disabled={disabled || !scope || groups?.length === 0}
            onClick={() => review({ action: "clean", restore, ...(groups ? { groups } : { all: true }) })}
          >
            {label(restore)}
          </Button>
        ),
      )}
    </>
  );
}

// A collision can disappear and take the last page with it.
function returnToExistingPage(
  page: Page,
  history: number[],
  offset: number,
  move: (cursor: { offset: number; back: number[]; revision: string }) => void,
) {
  if (!offset || page.total > offset) return false;
  const back = history.filter((start) => start < page.total);
  move({ offset: back.at(-1) ?? 0, back: back.slice(0, -1), revision: page.revision });
  return true;
}

export function TidyPreview({
  request,
  onCancel,
  onSaved,
  disabled = false,
}: {
  request: Request;
  onCancel: () => void;
  onSaved: () => void;
  disabled?: boolean;
}) {
  const [page, setPage] = useState<Page>();
  const [cursor, setCursor] = useState<{
    offset: number;
    revision?: string;
    previousExclude?: string[];
    previousInclude?: string[];
    revisedOffset?: number;
    revisedRevision?: string;
    back: number[];
  }>({
    offset: 0,
    back: [],
  });
  const [include, setInclude] = useState(new Set<string>());
  const [exclude, setExclude] = useState(new Set<string>());
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const list = useRef<HTMLDivElement>(null);
  const keepPosition = useRef(false);
  const single = "channelIds" in request;
  const selectable = !single && !request.restore;
  const reviewing = !!page?.revised?.length;
  const returnScroll = useRef(0);
  const rows = (reviewing ? page?.revised : page?.rows) ?? [];
  const selected = page?.selected ?? (page?.total ?? 0) - exclude.size;
  const revisedOffset = cursor.revisedOffset ?? 0;
  const revisedTotal = page?.revisedTotal ?? rows.length;
  const moreRevisions = reviewing && revisedOffset + rows.length < revisedTotal;
  const fail = (err: unknown) => {
    setPage(undefined);
    if ((err as { code?: string })?.code === "group_removed") {
      setError(t("A selected group was removed during cleanup."));
      return;
    }
    setError(
      (err as { status?: number })?.status === 409
        ? t("Channels changed. Refresh the preview.")
        : t("Couldn't update the channels"),
    );
  };
  useEffect(() => {
    const controller = new AbortController();
    tidy
      .preview(
        {
          ...request,
          ...(include.size && { include: [...include] }),
          ...(cursor.previousInclude?.length && { previousInclude: cursor.previousInclude }),
          ...(revisedOffset && { revisedOffset }),
        },
        cursor.offset,
        controller.signal,
        cursor.revision,
        exclude,
        cursor.previousExclude,
      )
      .then((result) => {
        if (controller.signal.aborted) return;
        const expected = cursor.previousExclude ? cursor.revisedRevision : cursor.revision;
        if (expected && result.revision !== expected) {
          fail({ status: 409 });
          return;
        }
        if (result.revised?.length) {
          if (!cursor.revisedRevision) returnScroll.current = list.current?.scrollTop ?? 0;
          keepPosition.current = false;
        } else if (
          cursor.previousExclude &&
          returnToExistingPage(result, cursor.back, cursor.offset, setCursor)
        ) {
          return;
        }
        setPage(result);
        if (keepPosition.current) {
          keepPosition.current = false;
        } else if (list.current) {
          list.current.scrollTop = 0;
          const scroller = list.current.closest<HTMLElement>(".workspace-scroll-root");
          if (scroller && !single) scroller.scrollTop = 0;
        }
      })
      .catch((err) => {
        if (!controller.signal.aborted) fail(err);
      });
    return () => controller.abort();
  }, [request, cursor, single, exclude, include, revisedOffset]);
  useEffect(() => {
    const escape = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !single) {
        e.preventDefault();
        e.stopPropagation();
        if (!saving) onCancel();
      }
    };
    window.addEventListener("keydown", escape, true);
    return () => window.removeEventListener("keydown", escape, true);
  }, [onCancel, saving, single]);
  function move(offset: number) {
    setPage(undefined);
    setCursor({
      offset,
      revision: page?.revision,
      back: offset > cursor.offset ? [...cursor.back, cursor.offset] : cursor.back.slice(0, -1),
    });
  }
  async function apply() {
    if (!page || reviewing || saving || disabled) return;
    setSaving(true);
    try {
      const result = await tidy.apply(
        include.size ? { ...request, include: [...include] } : request,
        page.revision,
        exclude,
      );
      toast.success(t("Channels updated"), {
        description: t("Updated") + " · " + formatNumber(result.changed),
      });
      onSaved();
    } catch (err) {
      fail(err);
      setSaving(false);
    }
  }
  return (
    <section
      aria-label={t("Channel preview")}
      className="flex min-h-0 min-w-0 flex-1 flex-col text-sm"
    >
      <div ref={list} className="app-scroll min-h-0 flex-1 divide-y divide-border overflow-y-auto">
        {error ? (
          <p role="alert" className="p-3">
            {error}
          </p>
        ) : !page ? (
          <p role="status" className="p-3">
            {t("Loading preview…")}
          </p>
        ) : !rows.length ? (
          <p className="p-3">{t("No changes")}</p>
        ) : (
          rows.map((row) => (
            <label
              key={row.id}
              className="flex items-center gap-2 px-3 py-3 hover:bg-surface-hover"
            >
              {selectable && !reviewing && !row.related && (
                <Checkbox
                  checked={!row.excluded && !exclude.has(row.id)}
                  disabled={saving || !page?.revision}
                  onChange={() => {
                    if (!page?.revision) return;
                    keepPosition.current = true;
                    setPage({ ...page, revision: "" });
                    setCursor({
                      offset: cursor.offset,
                      back: cursor.back,
                      revision: page.revision,
                      previousExclude: [...exclude],
                      previousInclude: [...include],
                    });
                    const next = new Set(exclude);
                    const checked = new Set(include);
                    if (next.delete(row.id) || row.excluded) {
                      if (row.excluded) checked.add(row.id);
                    } else {
                      checked.delete(row.id);
                      next.add(row.id);
                    }
                    setInclude(checked);
                    setExclude(next);
                  }}
                />
              )}
              <span className="text-xs tabular-nums text-fg-muted">{row.number}</span>
              <span className="grid min-w-0 flex-1 gap-1 text-start [overflow-wrap:anywhere] lg:grid-cols-2 lg:items-center">
                <span className="flex items-center gap-2 text-xs text-fg-muted">
                  {row.logo && (
                    <Artwork
                      alt=""
                      icon={false}
                      className="size-8 shrink-0"
                      imgClassName="object-contain"
                      src={
                        row.logo.startsWith("/ether/api/livetv/tidy/logo/")
                          ? row.logo
                          : "/ether/api/livetv/channels/" + encodeURIComponent(row.id) + "/logo"
                      }
                    />
                  )}
                  {row.name}
                </span>
                <span className="flex items-center gap-2">
                  {row.nextLogo?.startsWith("/ether/api/livetv/tidy/logo/") && (
                    <Artwork
                      alt=""
                      icon={false}
                      className="size-8 shrink-0"
                      imgClassName="object-contain"
                      src={row.nextLogo}
                    />
                  )}
                  <span>
                    {row.nextName}
                    {row.hidden && (
                      <span className="block text-xs text-fg-muted">{t("Hidden")}</span>
                    )}
                  </span>
                </span>
              </span>
            </label>
          ))
        )}
      </div>
      <div className="sticky bottom-0 flex flex-wrap items-center gap-2 rounded-xl border border-border bg-surface p-3">
        <strong>{label(request.restore)}</strong>
        {selectable && page && (
          <span aria-live="polite">
            {tn(selected, "{count} selected", "{count} selected")}
          </span>
        )}
        {reviewing && page && revisedTotal > rows.length && (
          <>
            <Button
              variant="outline"
              size="sm"
              disabled={!revisedOffset}
              onClick={() => {
                setPage(undefined);
                setCursor({
                  ...cursor,
                  revisedOffset: Math.max(0, revisedOffset - previewPageSize),
                });
              }}
            >
              {t("Previous")}
            </Button>
            <span>
              {revisedOffset + 1}–{revisedOffset + rows.length} / {revisedTotal}
            </span>
          </>
        )}
        {!reviewing && page && (cursor.offset > 0 || page.total > rows.length) && (
          <>
            <Button
              variant="outline"
              size="sm"
              disabled={saving || !page.revision || !cursor.offset}
              onClick={() => move(cursor.back.at(-1) ?? 0)}
            >
              {t("Previous")}
            </Button>
            <span>
              {cursor.offset + 1}–{cursor.offset + rows.length} / {page.total}
            </span>
            <Button
              variant="outline"
              size="sm"
              disabled={saving || !page.revision || !rows.length || cursor.offset + rows.length >= page.total}
              onClick={() => move(cursor.offset + rows.length)}
            >
              {t("Next")}
            </Button>
          </>
        )}
        <Button className="ms-auto" variant="ghost" size="sm" disabled={saving} onClick={onCancel}>
          {t("Cancel")}
        </Button>
        {error ? (
          <Button
            size="sm"
            onClick={() => {
              keepPosition.current = false;
              setExclude(new Set());
              setInclude(new Set());
              setError("");
              setCursor({ offset: 0, back: [] });
            }}
          >
            {t("Refresh preview")}
          </Button>
        ) : reviewing && page ? (
          <Button
            size="sm"
            onClick={() => {
              if (moreRevisions) {
                setPage(undefined);
                setCursor({
                  ...cursor,
                  revisedOffset: revisedOffset + rows.length,
                  revisedRevision: page.revision,
                });
                return;
              }
              if (returnToExistingPage(page, cursor.back, cursor.offset, setCursor)) {
                setPage(undefined);
                return;
              }
              setPage({ ...page, revised: undefined });
              const scroll = returnScroll.current;
              requestAnimationFrame(() => {
                if (list.current) list.current.scrollTop = scroll;
              });
            }}
          >
            {moreRevisions ? t("Next") : t("Done")}
          </Button>
        ) : (
          <Button
            size="sm"
            disabled={saving || disabled || !page?.revision || (selectable && selected === 0)}
            onClick={() => void apply()}
          >
            {t("Apply")}
          </Button>
        )}
      </div>
    </section>
  );
}

export function ChannelExceptions({
  channel,
  dirty,
  onSaved,
}: {
  channel: Channel;
  dirty?: boolean;
  onSaved: () => void;
}) {
  const [request, setRequest] = useState<Request>();
  const state = channel.tidy;
  if (!state) return null;
  if (request)
    return (
      <TidyPreview
        request={request}
        disabled={dirty}
        onCancel={() => setRequest(undefined)}
        onSaved={() => {
          setRequest(undefined);
          onSaved();
        }}
      />
    );
  return (
    <div className="text-xs text-fg-muted [overflow-wrap:anywhere]">
      {channel.providerName && (
        <span>
          {t("Original")} · {channel.providerName}
        </span>
      )}
      {(state.keepOriginal || state.heading || state.cleanLogo || state.cleanName) && (
        <Button
          size="sm"
          variant="ghost"
          className="text-primary"
          disabled={dirty}
          onClick={() =>
            setRequest({ action: "clean", restore: !state.keepOriginal, channelIds: [channel.id] })
          }
        >
          {state.keepOriginal ? t("Clean up") : t("Restore")}
        </Button>
      )}
    </div>
  );
}
