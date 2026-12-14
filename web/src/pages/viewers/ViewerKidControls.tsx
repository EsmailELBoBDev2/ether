import { Button, Select, Spinner, toast } from "@braedonsaunders/appkit-ui";
import { useEffect, useState } from "react";
import { ErrorPanel } from "../../components/feedback";
import { SubtabNav } from "../../components/layout";
import { SettingsRow } from "../../components/SettingsRow";
import { t } from "../../i18n";
import { apiFetch, errorMessage } from "../../lib/api";
import { canonicalRating, RATING_LEVELS } from "../../lib/contentRatings";
import { useAsync } from "../../lib/hooks";
import type { Viewer } from "../../lib/contract";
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
  onChanged,
  onSaved,
}: {
  id: number;
  rating: string;
  details: ViewerSafety;
  onChanged: (result: ViewerSafety) => void;
  onSaved: () => void;
}) {
  const p = useAsync(
    (signal) => apiFetch<SafetyPolicy>(`/safety/policies/${id}`, { signal }),
    [id],
  );
  const viewers = useAsync((signal) => apiFetch<{ users: Viewer[] }>("/users", { signal }), []);
  const [draft, setDraft] = useState<SafetyPolicy>();
  const [ratingDraft, setRatingDraft] = useState(canonicalRating(rating));
  const [tab, setTab] = useState("time");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (p.data) setDraft(normalizePolicy(p.data));
  }, [p.data]);
  useEffect(() => setRatingDraft(canonicalRating(rating)), [rating]);
  if (p.error) return <ErrorPanel error={p.error} onRetry={() => void p.reload()} />;
  if (!draft) return <Spinner label={t("Loading")} />;
  const patch = (next: Partial<SafetyPolicy>) => setDraft({ ...draft, ...next });
  const save = async () => {
    setBusy(true);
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
      setBusy(false);
    }
  };
  return (
    <section className="space-y-3 rounded-xl border border-border bg-surface p-4">
      <h2 className="font-semibold">{t("Kid profile")}</h2>
      <SubtabNav
        ariaLabel={t("Kid profile")}
        active={tab}
        onSelect={setTab}
        tabs={[
          { key: "time", label: t("Watch time") },
          { key: "ratings", label: t("Rating limit") },
          { key: "parents", label: t("Parents") },
          { key: "messages", label: t("Messages") },
        ]}
      />
      {tab === "time" && (
        <>
          <WatchTimeRows
            viewerId={id}
            policy={draft}
            watch={details.watch}
            onChange={patch}
            onWatch={(watch) => onChanged({ ...details, watch })}
          />
          <WeekendRow policy={draft} onChange={patch} />
          <BedtimeRows policy={draft} onChange={patch} />
        </>
      )}
      {tab === "ratings" && (
        <>
          <SettingsRow
            title={t("Rating limit")}
            control={
              <Select
                aria-label={t("Rating limit")}
                value={ratingDraft}
                onChange={(event) => setRatingDraft(event.target.value)}
              >
                {!RATING_LEVELS.some((level) => level.value === ratingDraft) && (
                  <option value={ratingDraft}>{ratingDraft || t("No limit")}</option>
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
        </>
      )}
      {tab === "parents" && (
        <ParentsRow
          viewerId={id}
          status={details.kids}
          parents={details.parents ?? []}
          viewers={viewers.data?.users}
          kids={new Set()}
          onChanged={onChanged}
        />
      )}
      {tab === "messages" && <LimitMessageRows policy={draft} onChange={patch} />}
      {tab !== "parents" && (
        <div className="flex justify-end">
          <Button onClick={() => void save()} disabled={busy}>
            {t("Save limits")}
          </Button>
        </div>
      )}
    </section>
  );
}

export function KidProfileSwitch({
  id,
  details,
  onChanged,
}: {
  id: number;
  details: ViewerSafety;
  onChanged: (result: ViewerSafety) => void;
}) {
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
    <SettingsRow
      title={t("Age group")}
      control={
        <div className="space-y-3">
          <Select
            aria-label={t("Age group")}
            value={age}
            onChange={(event) => setAge(event.target.value)}
          >
            {KIDS_AGES.map((group) => (
              <option key={group.value} value={group.value}>
                {group.label}
              </option>
            ))}
          </Select>
          <div className="flex flex-wrap gap-2">
            <Button
              disabled={busy || (enabled && age === details.kids.age)}
              onClick={() => void save(true)}
            >
              {enabled ? t("Save") : t("Mark as kid profile")}
            </Button>
            {enabled && (
              <>
                <Button variant="outline" disabled={busy} onClick={() => void save(false)}>
                  {t("Turn off kid profile")}
                </Button>
                <Button variant="outline" disabled={busy} onClick={() => void save(false, true)}>
                  {t("Turn off and clear default limits")}
                </Button>
              </>
            )}
          </div>
        </div>
      }
    />
  );
}
