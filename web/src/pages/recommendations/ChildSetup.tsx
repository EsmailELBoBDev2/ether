import { Button, Input, Spinner, Switch, toast } from "@braedonsaunders/appkit-ui";
import { useRef, useState } from "react";
import { Artwork } from "../../components/Artwork";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { viewerName } from "../../components/pickers";
import { RatingLimitRow } from "../../components/UserLimits";
import { t } from "../../i18n";
import { api, apiFetch, errorMessage } from "../../lib/api";
import type { Viewer } from "../../lib/contract";
import { useAsync } from "../../lib/hooks";
import { librariesApi } from "../libraries/api";
import { KID_PRESETS, ListText, normalizePolicy, type SafetyPolicy } from "../viewers/shared";

type Limits = { rating: string; policy: SafetyPolicy };
type Preset = (typeof KID_PRESETS)[number]["value"] | "none";

type ChosenRow = { id: string; title: string; poster?: string };

function ChosenRows({ rows }: { rows: ChosenRow[] }) {
  if (!rows.length) return <p className="text-fg-muted">{t("No rows chosen yet")}</p>;
  return (
    <ul className="space-y-1.5">
      {rows.map((row) => (
        <li key={row.id} className="flex items-center gap-2 rounded-lg bg-bg-subtle p-1.5">
          {row.poster ? (
            <Artwork src={row.poster} alt="" className="h-11 w-8 shrink-0 rounded object-cover" />
          ) : null}
          <span>{row.title}</span>
        </li>
      ))}
    </ul>
  );
}

export function ChildSetup({
  viewer,
  chosenRows,
  onClose,
  onSavePage,
  onComplete,
}: {
  viewer: Viewer;
  chosenRows: ChosenRow[];
  onClose: () => void;
  onComplete: () => void;
  onSavePage: (rating: string, onlyFixed: boolean, libraryPages: string[]) => Promise<void>;
}) {
  const setup = useAsync(
    async (signal) => {
      const [users, libraries, pages] = await Promise.all([
        api.users(),
        librariesApi.list(signal),
        api.pages(),
      ]);
      const user = users.find((entry) => entry.id === viewer.id);
      if (!user || user.isOwner) throw new Error(t("This viewer’s limits aren’t available."));
      return { libraries, pages, allowed: user.allowedLibraries ?? [] };
    },
    [viewer.id],
  );
  const [preset, setPreset] = useState<Preset>("family");
  const [edited, setEdited] = useState<Limits>();
  const defaults = useAsync(
    async (signal) => {
      const { maxContentRating, ...policy } = await apiFetch<
        Partial<SafetyPolicy> & { maxContentRating?: string }
      >(
        preset === "none"
          ? `/safety/policies/${viewer.id}`
          : `/safety/policies/presets/kids?age=${preset}`,
        { signal },
      );
      return { preset, rating: maxContentRating ?? "", policy: normalizePolicy(policy) };
    },
    [preset, viewer.id],
  );
  const limits = edited ?? (defaults.data?.preset === preset ? defaults.data : undefined);
  const rating = limits?.rating;
  const eligibility = useAsync(
    async (signal) => {
      if (rating === undefined) return;
      return { rating, choices: await librariesApi.childChoices(rating, signal) };
    },
    [rating],
  );
  const choices = eligibility.data?.rating === rating ? eligibility.data?.choices : undefined;
  const [decisions, setDecisions] = useState<Record<number, boolean>>({});
  const [step, setStep] = useState(0);
  const [onlyFixed, setOnlyFixed] = useState(true);
  const [libraryOnlyFixed, setLibraryOnlyFixed] = useState(false);
  const [saving, setSaving] = useState(false);
  const inFlight = useRef(false);
  const [accessSaved, setAccessSaved] = useState(false);
  const selected =
    setup.data?.libraries.filter(
      (library) =>
        decisions[library.id] ??
        (choices?.[library.id] === "fits" &&
          !library.hidden &&
          (!setup.data?.allowed.length || setup.data.allowed.includes(library.id))),
    ) ?? [];
  const allLibraries = Boolean(setup.data && selected.length === setup.data.libraries.length);
  const libraryPages =
    setup.data?.pages.filter(
      (page) => page.catalogue && selected.some((library) => library.id === page.library),
    ) ?? [];
  const patchPolicy = (policy: Partial<SafetyPolicy>) => {
    if (limits) setEdited({ ...limits, policy: { ...limits.policy, ...policy } });
  };
  const steps = [
    t("Content rating limit"),
    t("Libraries this viewer can open"),
    t("Home rows"),
    t("Check what they’ll see"),
  ];
  const save = async () => {
    if (inFlight.current || !limits || !setup.data || !selected.length || !choices) return;
    inFlight.current = true;
    setSaving(true);
    try {
      if (!accessSaved) {
        await api.updateUser(viewer.id, {
          maxContentRating: limits.rating,
          allowedLibraries:
            allLibraries && !setup.data.allowed.length ? [] : selected.map((l) => l.id),
        });
        await apiFetch(`/safety/policies/${viewer.id}`, {
          method: "PUT",
          body: JSON.stringify(limits.policy),
        });
        setAccessSaved(true);
      }
      await onSavePage(
        limits.rating,
        onlyFixed,
        libraryOnlyFixed ? libraryPages.map((page) => page.key) : [],
      );
      onComplete();
    } catch (error) {
      toast.error(t("Couldn’t finish setup. You can try again."), {
        description: errorMessage(error),
      });
    } finally {
      inFlight.current = false;
      setSaving(false);
    }
  };
  return (
    <Drawer
      open
      onClose={() => {
        if (!saving) onClose();
      }}
      title={t("Set up {viewer} as a child", { viewer: viewerName(viewer) })}
      size="md"
      footer={
        <>
          <Button variant="ghost" disabled={saving} onClick={onClose}>
            {t("Cancel")}
          </Button>
          {step > 0 ? (
            <Button
              variant="outline"
              disabled={saving || accessSaved}
              onClick={() => setStep(step - 1)}
            >
              {t("Back")}
            </Button>
          ) : null}
          {step < steps.length - 1 ? (
            <Button
              disabled={!setup.data || !limits || (step === 1 && (!choices || !selected.length))}
              onClick={() => setStep(step + 1)}
            >
              {t("Next")}
            </Button>
          ) : (
            <Button disabled={saving || !selected.length} onClick={() => void save()}>
              {saving ? t("Saving…") : t("Save")}
            </Button>
          )}
        </>
      }
    >
      {setup.error ? (
        <ErrorPanel error={setup.error} onRetry={() => void setup.reload()} />
      ) : !setup.data ? (
        <Spinner size={20} label={t("Loading…")} />
      ) : (
        <div className="space-y-5">
          <p className="text-sm text-warning">
            {accessSaved
              ? t("Viewer limits saved. Save again to finish setting up their pages.")
              : t("Suggested, not applied yet")}
          </p>
          <h3 className="text-lg font-semibold">
            {step + 1} / {steps.length} · {steps[step]}
          </h3>
          {step === 0 ? (
            <div className="space-y-4">
              <fieldset className="flex flex-wrap gap-2">
                <legend className="mb-2 text-sm text-fg-muted">
                  {t("Choose a starting point, then review the settings below.")}
                </legend>
                {[...KID_PRESETS, { value: "none" as const, label: t("No rating limit") }].map(
                  (option) => (
                    <label
                      key={option.value}
                      className="flex items-center gap-2 rounded-lg border border-border p-2 text-sm"
                    >
                      <Input
                        type="radio"
                        name="child-preset"
                        className="size-4"
                        checked={preset === option.value}
                        onChange={() => {
                          setEdited(undefined);
                          setDecisions({});
                          setPreset(option.value);
                        }}
                      />
                      {option.label}
                    </label>
                  ),
                )}
              </fieldset>
              {defaults.error && !limits ? (
                <ErrorPanel error={defaults.error} onRetry={() => void defaults.reload()} />
              ) : !limits ? (
                <Spinner size={18} label={t("Loading…")} />
              ) : (
                <div className="space-y-3 rounded-xl border border-border p-3">
                  <RatingLimitRow
                    value={limits.rating}
                    onChange={(rating) => {
                      setEdited({ ...limits, rating });
                      setDecisions({});
                    }}
                  />
                  <label className="flex items-center gap-2 text-sm font-medium">
                    <Switch
                      checked={Boolean(limits.policy.bedtime)}
                      onChange={(event) =>
                        patchPolicy({
                          bedtime: event.currentTarget.checked
                            ? { time: "20:00", wakeTime: "06:00", timezone: "" }
                            : null,
                        })
                      }
                    />
                    {t("Bedtime")}
                  </label>
                  {limits.policy.bedtime ? (
                    <div className="flex flex-wrap gap-3">
                      {(
                        [
                          ["time", t("Bedtime starts")],
                          ["wakeTime", t("Wake time")],
                        ] as const
                      ).map(([field, label]) => (
                        <label key={field} className="space-y-1 text-sm">
                          <span className="block">{label}</span>
                          <Input
                            type="time"
                            required
                            value={limits.policy.bedtime?.[field] ?? ""}
                            onChange={(event) => {
                              if (limits.policy.bedtime)
                                patchPolicy({
                                  bedtime: {
                                    ...limits.policy.bedtime,
                                    [field]: event.currentTarget.value,
                                  },
                                });
                            }}
                          />
                        </label>
                      ))}
                    </div>
                  ) : null}
                  <div className="space-y-1 text-sm">
                    <p>{t("Blocked keywords")}</p>
                    <ListText
                      ariaLabel={t("Blocked keywords")}
                      value={limits.policy.blockedKeywords}
                      onChange={(blockedKeywords) => patchPolicy({ blockedKeywords })}
                    />
                  </div>
                  {limits.policy.blockedGenres.length ? (
                    <div className="space-y-1 text-sm">
                      <p>{t("Blocked genres")}</p>
                      <ListText
                        ariaLabel={t("Blocked genres")}
                        value={limits.policy.blockedGenres}
                        onChange={(blockedGenres) => patchPolicy({ blockedGenres })}
                      />
                    </div>
                  ) : null}
                </div>
              )}
            </div>
          ) : null}
          {step === 1 ? (
            eligibility.error && !choices ? (
              <ErrorPanel error={eligibility.error} onRetry={() => void eligibility.reload()} />
            ) : !choices ? (
              <Spinner size={18} label={t("Checking library ratings")} />
            ) : (
              <fieldset className="space-y-2">
                <p className="text-sm text-fg-muted">
                  {t("Check the libraries this viewer should be allowed to open.")}
                </p>
                {setup.data.libraries.map((library) => (
                  <label
                    key={library.id}
                    className="flex items-start gap-2 rounded-lg border border-border p-2 text-sm"
                  >
                    <Input
                      type="checkbox"
                      className="mt-0.5 size-4 shrink-0"
                      checked={selected.some(({ id }) => id === library.id)}
                      onChange={(event) =>
                        setDecisions({ ...decisions, [library.id]: event.currentTarget.checked })
                      }
                    />
                    <span>
                      {library.name}
                      {choices[library.id] === "above" ? (
                        <span className="block text-warning">
                          {rating
                            ? t("Above the {rating} limit", { rating })
                            : t("No titles available")}
                        </span>
                      ) : choices[library.id] === "unknown" ? (
                        <span className="block text-warning">
                          {t("Couldn’t check title ratings")}
                        </span>
                      ) : null}
                    </span>
                  </label>
                ))}
                {!selected.length ? (
                  <p className="text-sm text-warning">
                    {t("Choose at least one library to keep open.")}
                  </p>
                ) : allLibraries ? (
                  <p className="rounded-lg bg-warning-subtle p-3 text-sm text-warning">
                    {t("Can still open every library")}
                  </p>
                ) : null}
              </fieldset>
            )
          ) : null}
          {step === 2 ? (
            <div className="space-y-4 text-sm">
              <label className="flex items-center gap-3">
                <Switch
                  checked={onlyFixed}
                  onChange={(event) => setOnlyFixed(event.currentTarget.checked)}
                />
                {t("Only rows I choose")}
              </label>
              <ChosenRows rows={chosenRows} />
              {libraryPages.length ? (
                <label className="flex items-center gap-3">
                  <Switch
                    checked={libraryOnlyFixed}
                    onChange={(event) => setLibraryOnlyFixed(event.currentTarget.checked)}
                  />
                  {t("Also use only your chosen rows on library pages")}
                </label>
              ) : null}
            </div>
          ) : null}
          {step === 3 && limits ? (
            <dl className="space-y-3 rounded-xl border border-border p-4 text-sm">
              <div>
                <dt className="font-medium">
                  {t("{viewer} can open", { viewer: viewerName(viewer) })}
                </dt>
                <dd>{selected.map((library) => library.name).join(", ")}</dd>
                {allLibraries ? (
                  <dd className="text-warning">{t("Can still open every library")}</dd>
                ) : null}
              </div>
              <div>
                <dt className="font-medium">{t("Content rating limit")}</dt>
                <dd className={rating ? "" : "text-warning"}>
                  {rating
                    ? t("Every page, search and library only shows {rating} and below.", { rating })
                    : t("No rating limit")}
                </dd>
              </div>
              <div>
                <dt className="font-medium">{t("Bedtime")}</dt>
                <dd>
                  {limits.policy.bedtime
                    ? t("{start} to {end}", {
                        start: limits.policy.bedtime.time,
                        end: limits.policy.bedtime.wakeTime,
                      })
                    : t("Off")}
                </dd>
              </div>
              <div>
                <dt className="font-medium">{t("Blocked keywords")}</dt>
                <dd>{limits.policy.blockedKeywords.join(", ") || t("None")}</dd>
              </div>
              {limits.policy.blockedGenres.length ? (
                <div>
                  <dt className="font-medium">{t("Blocked genres")}</dt>
                  <dd>{limits.policy.blockedGenres.join(", ")}</dd>
                </div>
              ) : null}
              <div>
                <dt className="mb-1 font-medium">{t("Home")}</dt>
                <dd>
                  {onlyFixed
                    ? t("Rows you chose: {count}", { count: chosenRows.length })
                    : t("Let Ether add rows")}
                  <ChosenRows rows={chosenRows} />
                </dd>
              </div>
              {libraryPages.length ? (
                <div>
                  <dt className="font-medium">{t("Library pages")}</dt>
                  <dd>
                    {libraryOnlyFixed
                      ? t("Only rows you chose on {pages}", {
                          pages: libraryPages.map((page) => page.name).join(", "),
                        })
                      : t("Library pages still have their own rows within this viewer’s limits.")}
                  </dd>
                </div>
              ) : null}
            </dl>
          ) : null}
        </div>
      )}
    </Drawer>
  );
}
