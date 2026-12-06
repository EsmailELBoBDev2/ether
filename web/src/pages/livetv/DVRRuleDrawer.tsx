import { ToolbarPicker } from "../../components/ToolbarPicker";
import { Button, Input, Switch, confirmDialog, toast } from "@braedonsaunders/appkit-ui";
import { useId, useState, type FormEvent, type ReactNode } from "react";
import { Drawer } from "../../components/Drawer";
import { MutationError } from "../../components/feedback";
import { useUnsavedGuard } from "../../components/SaveBar";
import { getLocale, t } from "../../i18n";
import { dvr, NS_PER_MINUTE, type Rule } from "./dvr";
import type { ChannelSummary } from "./model";

export function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <label className="grid min-w-0 gap-1.5 text-sm font-medium">
      {label}
      {children}
    </label>
  );
}

const selectClass =
  "h-9 w-full min-w-0 rounded-md border border-border bg-surface px-2.5 text-sm text-fg";
const weekdays = Array.from({ length: 7 }, (_, i) => new Date(Date.UTC(2024, 0, 7 + i)));

export function DVRRuleDrawer({
  rule,
  channels,
  close,
  saved,
}: {
  rule: Rule;
  channels: ChannelSummary[];
  close: () => void;
  saved: () => void;
}) {
  const [draft, setDraft] = useState(rule);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const form = useId();
  const dirty = JSON.stringify(draft) !== JSON.stringify(rule);
  useUnsavedGuard(dirty);
  const update = (patch: Partial<Rule>) => setDraft((value) => ({ ...value, ...patch }));
  const title = rule.id ? t("Edit recording rule") : t("New recording rule");
  const limited = draft.keep.mode === "days" || draft.keep.mode === "latest";
  const dayFormat = new Intl.DateTimeFormat(getLocale(), { weekday: "short", timeZone: "UTC" });

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving) return;
    setSaving(true);
    setError(null);
    try {
      await dvr.saveRule(draft);
      toast.success(t("Recording rule saved"));
      saved();
    } catch (e) {
      setError(e);
    } finally {
      setSaving(false);
    }
  }

  async function discard() {
    if (saving) return;
    if (
      !dirty ||
      (await confirmDialog({
        title: t("Discard unsaved changes?"),
        message: t("You have unsaved changes"),
        confirmLabel: t("Discard"),
        tone: "danger",
      }))
    )
      close();
  }

  return (
    <Drawer
      open
      onClose={() => void discard()}
      size="md"
      title={title}
      documentTitle={title}
      footer={
        <Button className="ml-auto" form={form} type="submit" disabled={saving}>
          {saving ? t("Saving…") : t("Save rule")}
        </Button>
      }
    >
      <form id={form} onSubmit={(event) => void save(event)} className="space-y-3">
        <label className="flex items-center justify-between gap-3 rounded-lg border border-border bg-surface px-3 py-2.5 text-sm font-medium">
          {t("Enabled")}
          <Switch
            checked={draft.enabled}
            onChange={(e) => update({ enabled: e.currentTarget.checked })}
          />
        </label>
        <div className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1.6fr)]">
          <Field label={t("Record by")}>
            <select
              className={selectClass}
              value={draft.kind}
              onChange={(e) =>
                update({ kind: e.currentTarget.value as Rule["kind"], showGuid: undefined })
              }
            >
              <option value="series">{t("Series")}</option>
              <option value="movie">{t("Movie")}</option>
              <option value="keyword">{t("Keyword")}</option>
            </select>
          </Field>
          <Field
            label={
              draft.kind === "keyword"
                ? t("Rule name (optional)")
                : draft.kind === "movie"
                  ? t("Movie title")
                  : t("Series title")
            }
          >
            <Input
              required={draft.kind !== "keyword" && !draft.showGuid}
              value={draft.title}
              onChange={(e) => update({ title: e.currentTarget.value, showGuid: undefined })}
            />
          </Field>
        </div>
        {draft.kind === "keyword" && (
          <Field label={t("Word or phrase")}>
            <Input
              required
              value={draft.keyword ?? ""}
              onChange={(e) => update({ keyword: e.currentTarget.value })}
            />
          </Field>
        )}
        <Field label={t("Channel")}>
          <select
            className={selectClass}
            value={draft.channelId ?? ""}
            onChange={(e) => update({ channelId: e.currentTarget.value })}
          >
            <option value="">{t("Any channel")}</option>
            {draft.channelId && !channels.some((c) => c.id === draft.channelId) && (
              <option value={draft.channelId}>{t("Unavailable channel")}</option>
            )}
            {channels.map((c) => (
              <option key={c.id} value={c.id}>
                {c.number} · {c.name}
              </option>
            ))}
          </select>
        </Field>
        <fieldset className="space-y-2">
          <legend className="text-sm font-medium">{t("Days to record")}</legend>
          <div className="flex flex-wrap gap-1.5">
            {weekdays.map((day, i) => {
              const bit = 1 << i;
              const mask = draft.weekdays ?? 0;
              const selected = Boolean(mask & bit);
              return (
                <Button
                  key={i}
                  type="button"
                  size="sm"
                  variant={selected ? "default" : "outline"}
                  aria-pressed={selected}
                  onClick={() => update({ weekdays: mask ^ bit })}
                >
                  {dayFormat.format(day)}
                </Button>
              );
            })}
          </div>
          {!draft.weekdays && <p className="text-xs text-fg-muted">{t("Any day")}</p>}
        </fieldset>
        <div className="grid grid-cols-2 gap-3">
          <Field label={t("Around this time")}>
            <Input
              type="time"
              className="min-w-0 [color-scheme:light_dark]"
              value={
                draft.slotMinute < 0
                  ? ""
                  : `${String(Math.floor(draft.slotMinute / 60)).padStart(2, "0")}:${String(draft.slotMinute % 60).padStart(2, "0")}`
              }
              onChange={(e) => {
                const [h, m] = e.currentTarget.value.split(":").map(Number);
                update({ slotMinute: h !== undefined && m !== undefined ? h * 60 + m : -1 });
              }}
            />
          </Field>
          <Field label={t("Priority")}>
            <Input
              type="number"
              required
              step={1}
              value={Number.isFinite(draft.priority) ? draft.priority : ""}
              onChange={(e) => update({ priority: e.currentTarget.valueAsNumber })}
            />
          </Field>
        </div>
        <div className="grid gap-1.5 text-sm font-medium">
          <label htmlFor={form + "-keep"}>{t("Keep")}</label>
          <ToolbarPicker
            id={form + "-keep"}
            ariaLabel={t("Keep")}
            value={draft.keep.mode}
            options={[
              { value: "all", label: t("Keep all") },
              { value: "latest", label: t("Keep the latest N") },
              { value: "days", label: t("Keep N days") },
              { value: "watched", label: t("Delete after watched") },
              { value: "space", label: t("Keep until space is needed") },
            ]}
            onChange={(mode) => update({ keep: { mode, n: draft.keep.n ?? 5 } })}
            matchWidth
            className="h-9 w-full justify-between"
          />
        </div>
        {limited && (
          <Field label={draft.keep.mode === "days" ? t("Days to keep") : t("Recordings to keep")}>
            <Input
              type="number"
              required
              min={1}
              max={1000}
              step={1}
              value={Number.isFinite(draft.keep.n) ? draft.keep.n : ""}
              onChange={(e) =>
                update({ keep: { ...draft.keep, n: e.currentTarget.valueAsNumber } })
              }
            />
          </Field>
        )}
        <details className="rounded-lg border border-border bg-surface p-3">
          <summary className="cursor-pointer text-sm font-medium">{t("More options")}</summary>
          <div className="mt-3 space-y-3">
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label={t("Start recording early (minutes)")}>
                <Input
                  type="number"
                  min={0}
                  max={180}
                  step="any"
                  value={Number.isFinite(draft.prePad) ? draft.prePad / NS_PER_MINUTE : ""}
                  onChange={(e) =>
                    update({
                      prePad: e.currentTarget.value
                        ? Math.round(e.currentTarget.valueAsNumber * NS_PER_MINUTE)
                        : 0,
                    })
                  }
                />
              </Field>
              <Field label={t("Keep recording after (minutes)")}>
                <Input
                  type="number"
                  min={0}
                  max={180}
                  step="any"
                  value={Number.isFinite(draft.postPad) ? draft.postPad / NS_PER_MINUTE : ""}
                  onChange={(e) =>
                    update({
                      postPad: e.currentTarget.value
                        ? Math.round(e.currentTarget.valueAsNumber * NS_PER_MINUTE)
                        : 0,
                    })
                  }
                />
              </Field>
            </div>
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={Boolean(draft.newOnly)}
                onChange={(e) => update({ newOnly: e.currentTarget.checked })}
              />
              {t("Only record premieres")}
            </label>
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={Boolean(draft.recordAgain)}
                onChange={(e) => update({ recordAgain: e.currentTarget.checked })}
              />
              {t("Record repeats")}
            </label>
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={Boolean(draft.preferArchive)}
                onChange={(e) => update({ preferArchive: e.currentTarget.checked })}
              />
              {t("Use catch-up when available")}
            </label>
          </div>
        </details>
        {error ? <MutationError error={error} /> : null}
      </form>
    </Drawer>
  );
}
