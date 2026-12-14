import { Button, Label, Select, Spinner, toast } from "@braedonsaunders/appkit-ui";
import { useEffect, useId, useState, type ReactNode } from "react";
import { ActionMenu } from "../../components/ActionMenu";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { SettingsRow } from "../../components/SettingsRow";
import { t } from "../../i18n";
import { apiFetch, errorMessage } from "../../lib/api";
import { canonicalRating, RATING_LEVELS } from "../../lib/contentRatings";
import { useAsync } from "../../lib/hooks";
import {
  BedtimeRows,
  ContentGuideRows,
  KIDS_AGES,
  LimitMessageRows,
  ParentsRow,
  WatchTimeRows,
  WeekendRow,
  type ViewerSafety,
} from "./KidsAccount";
import type { ViewerGroup } from "./ViewerGroups";
import { normalizePolicy, type SafetyPolicy } from "./shared";

export function useViewerKid(id: number, enabled: boolean) {
  return useAsync(
    (signal) =>
      enabled ? apiFetch<ViewerSafety>(`/safety/viewers/${id}`, { signal }) : Promise.resolve(null),
    [id, enabled],
  );
}

export function ViewerKidControls({
  id,
  rating,
  details,
  groups,
  onChanged,
  onSaved,
  formId,
  onBusy,
}: {
  id: number;
  rating: string;
  details: ViewerSafety;
  groups: ViewerGroup[];
  onChanged: (result: ViewerSafety) => void;
  onSaved: () => void;
  formId: string;
  onBusy: (busy: boolean) => void;
}) {
  const p = useAsync(
    (signal) => apiFetch<SafetyPolicy>(`/safety/policies/${id}`, { signal }),
    [id],
  );
  const [draft, setDraft] = useState<SafetyPolicy>();
  const [ratingDraft, setRatingDraft] = useState(canonicalRating(rating));
  useEffect(() => {
    if (p.data) setDraft(normalizePolicy(p.data));
  }, [p.data]);
  useEffect(() => setRatingDraft(canonicalRating(rating)), [rating]);
  if (p.error) return <ErrorPanel error={p.error} onRetry={() => void p.reload()} />;
  if (!draft) return <Spinner label={t("Loading")} />;
  const patch = (next: Partial<SafetyPolicy>) => setDraft({ ...draft, ...next });
  const save = async () => {
    onBusy(true);
    try {
      await apiFetch(`/safety/policies/${id}`, { method: "PUT", body: JSON.stringify(draft) });
      if (ratingDraft !== canonicalRating(rating)) {
        await apiFetch(`/users/${id}`, {
          method: "PATCH",
          body: JSON.stringify({ maxContentRating: ratingDraft }),
        });
      }
      toast.success(t("Saved"));
      onSaved();
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      onBusy(false);
    }
  };
  return (
    <form
      id={formId}
      className="space-y-5"
      onSubmit={(event) => {
        event.preventDefault();
        void save();
      }}
    >
      <KidSection title={t("Watch time")}>
        <WatchTimeRows
          viewerId={id}
          policy={draft}
          watch={details.watch}
          onChange={patch}
          onWatch={(watch) => onChanged({ ...details, watch })}
        />
        <WeekendRow policy={draft} onChange={patch} />
        <BedtimeRows policy={draft} onChange={patch} />
      </KidSection>
      <KidSection title={t("Rating limit")}>
        <SettingsRow
          title={t("Content rating limit")}
          control={
            <Select
              aria-label={t("Content rating limit")}
              value={ratingDraft}
              onChange={(event) => setRatingDraft(event.target.value)}
            >
              <option value="">{t("No limit")}</option>
              {ratingDraft && !RATING_LEVELS.some((level) => level.value === ratingDraft) && (
                <option value={ratingDraft}>{ratingDraft}</option>
              )}
              {RATING_LEVELS.map((level) => (
                <option value={level.value} key={level.value}>
                  {level.name} ({level.labels})
                </option>
              ))}
            </Select>
          }
        />
        <ContentGuideRows
          enabled={!!draft.contentGuideEnabled}
          limits={draft.contentGuideMax ?? {}}
          unknown={draft.contentGuideUnknown ?? "block"}
          available={!!details.contentGuideAvailable}
          onChange={patch}
        />
      </KidSection>
      <KidSection title={t("Parents")}>
        <ParentsRow
          viewerId={id}
          parents={details.parents ?? []}
          choices={details.parentChoices ?? []}
          groups={groups}
          groupIds={details.parentGroupIds ?? []}
          onChanged={onChanged}
        />
      </KidSection>
      <KidSection title={t("Messages")}>
        <LimitMessageRows policy={draft} onChange={patch} />
      </KidSection>
    </form>
  );
}

function KidSection({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section>
      <h2 className="border-b border-border pb-2 font-semibold text-fg">{title}</h2>
      <div className="divide-y divide-border [&>div]:px-0">{children}</div>
    </section>
  );
}

export function KidProfileSwitch({
  id,
  details,
  onChanged,
  onClose,
}: {
  id: number;
  details: ViewerSafety;
  onClose: () => void;
  onChanged: (result: ViewerSafety) => void;
}) {
  const ageId = useId();
  const [age, setAge] = useState(details.kids.age || "family");
  const [busy, setBusy] = useState(false);
  const enabled = details.kids.state === "kids";
  const save = async (enabled: boolean, undo = false) => {
    setBusy(true);
    try {
      const result = await apiFetch<ViewerSafety>(`/safety/viewers/${id}/kids`, {
        method: "POST",
        body: JSON.stringify({
          enabled,
          undo,
          age,
          timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone,
        }),
      });
      onChanged(result);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Drawer
      open
      title={t("Kid profile")}
      onClose={onClose}
      headerActions={
        enabled && (
          <ActionMenu
            disabled={busy}
            items={[
              { key: "off", label: t("Turn off kid profile"), onSelect: () => void save(false) },
              {
                key: "clear",
                label: t("Turn off and clear default limits"),
                onSelect: () => void save(false, true),
              },
            ]}
          />
        )
      }
      footer={
        <div className="flex w-full items-center justify-between gap-2">
          <Button variant="outline" disabled={busy} onClick={onClose}>
            {t("Cancel")}
          </Button>
          <Button
            disabled={busy || (enabled && age === details.kids.age)}
            onClick={() => void save(true)}
          >
            {enabled ? t("Save") : t("Mark as kid profile")}
          </Button>
        </div>
      }
    >
      <div className="space-y-2">
        <Label htmlFor={ageId}>{t("Age group")}</Label>
        <Select id={ageId} value={age} onChange={(event) => setAge(event.target.value)}>
          {KIDS_AGES.map((group) => (
            <option key={group.value} value={group.value}>
              {group.label}
            </option>
          ))}
        </Select>
      </div>
    </Drawer>
  );
}
