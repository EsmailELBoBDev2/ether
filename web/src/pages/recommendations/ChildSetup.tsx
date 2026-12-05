import { Button, Input, Spinner, Switch, toast } from "@braedonsaunders/appkit-ui";
import { useState } from "react";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel } from "../../components/feedback";
import { viewerName } from "../../components/pickers";
import { t } from "../../i18n";
import { api, apiFetch, errorMessage } from "../../lib/api";
import type { Viewer } from "../../lib/contract";
import { useAsync } from "../../lib/hooks";
import { librariesApi } from "../libraries/api";
import { KID_PRESETS, normalizePolicy, type SafetyPolicy } from "../viewers/shared";

type Preset = "preschool" | "family" | "teens";

function presetDescription(preset: Preset) {
  switch (preset) {
    case "preschool":
      return t("TV-Y and below. Bedtime starts at 7 pm.");
    case "family":
      return t("PG and below. Bedtime starts at 8 pm.");
    case "teens":
      return t("PG-13 and below. Bedtime starts at 10 pm.");
  }
}

export function ChildSetup({
  viewer,
  chosenRows,
  onClose,
  onSavePage,
  onComplete,
}: {
  viewer: Viewer;
  chosenRows: number;
  onClose: () => void;
  onComplete: () => void;
  onSavePage: (rating: string, onlyFixed: boolean) => Promise<void>;
}) {
  const setup = useAsync(
    async (signal) => {
      const [users, libraries] = await Promise.all([api.users(), librariesApi.list(signal)]);
      const user = users.find((entry) => entry.id === viewer.id);
      if (!user || user.isOwner) throw new Error(t("This viewer’s limits aren’t available."));
      const allowed = user.allowedLibraries ?? [];
      return {
        libraries,
        unrestricted: allowed.length === 0,
        allowed: allowed.length
          ? libraries.filter((library) => allowed.includes(library.id)).map((library) => library.id)
          : libraries.map((library) => library.id),
      };
    },
    [viewer.id],
  );
  const [preset, setPreset] = useState<Preset | "none">("family");
  const [allowed, setAllowed] = useState<number[]>();
  const [step, setStep] = useState(0);
  const [onlyFixed, setOnlyFixed] = useState(true);
  const [saving, setSaving] = useState(false);
  const selected = allowed ?? setup.data?.allowed ?? [];
  const libraryNames =
    setup.data?.libraries
      .filter((library) => selected.includes(library.id))
      .map((library) => library.name) ?? [];
  const allLibraries = Boolean(setup.data && selected.length === setup.data.libraries.length);
  const rating =
    preset === "preschool"
      ? "TV-Y"
      : preset === "family"
        ? "PG"
        : preset === "teens"
          ? "PG-13"
          : "";
  const steps = [
    t("Content rating limit"),
    t("Libraries this viewer can open"),
    t("Home rows"),
    t("Check what they’ll see"),
  ];
  const save = async () => {
    setSaving(true);
    try {
      const { maxContentRating, ...policy } =
        preset === "none"
          ? { maxContentRating: "" }
          : await apiFetch<Partial<SafetyPolicy> & { maxContentRating: string }>(
              `/safety/policies/presets/kids?age=${preset}`,
            );
      await api.updateUser(viewer.id, {
        maxContentRating,
        allowedLibraries: allLibraries && setup.data?.unrestricted ? [] : selected,
      });
      if (preset !== "none")
        await apiFetch(`/safety/policies/${viewer.id}`, {
          method: "PUT",
          body: JSON.stringify(normalizePolicy(policy)),
        });
      await onSavePage(maxContentRating, onlyFixed);
      onComplete();
    } catch (error) {
      toast.error(t("Couldn’t finish setup. You can try again."), {
        description: errorMessage(error),
      });
    } finally {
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
            <Button variant="outline" disabled={saving} onClick={() => setStep(step - 1)}>
              {t("Back")}
            </Button>
          ) : null}
          {step < steps.length - 1 ? (
            <Button
              disabled={!setup.data || (step === 1 && !selected.length && !allLibraries)}
              onClick={() => setStep(step + 1)}
            >
              {t("Next")}
            </Button>
          ) : (
            <Button
              disabled={saving || (!selected.length && !allLibraries)}
              onClick={() => void save()}
            >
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
          <p className="text-sm text-warning">{t("Suggested, not applied yet")}</p>
          <h3 className="text-lg font-semibold">
            {step + 1} / {steps.length} · {steps[step]}
          </h3>
          {step === 0 ? (
            <fieldset disabled={saving} className="space-y-2">
              <p className="text-sm text-fg-muted">
                {t("The preset replaces this viewer’s current limits and allowed times.")}
              </p>
              {KID_PRESETS.map((option) => (
                <label
                  key={option.value}
                  className="flex items-start gap-3 rounded-lg border border-border p-3 text-sm"
                >
                  <Input
                    type="radio"
                    name="child-preset"
                    className="mt-0.5 size-4"
                    checked={preset === option.value}
                    onChange={() => setPreset(option.value)}
                  />
                  <span>
                    <span className="block font-medium">{option.label}</span>
                    <span className="text-fg-muted">{presetDescription(option.value)}</span>
                  </span>
                </label>
              ))}
              <label className="flex items-center gap-3 rounded-lg border border-border p-3 text-sm">
                <Input
                  type="radio"
                  name="child-preset"
                  className="size-4"
                  checked={preset === "none"}
                  onChange={() => setPreset("none")}
                />
                {t("No rating limit")}
              </label>
            </fieldset>
          ) : null}
          {step === 1 ? (
            <fieldset disabled={saving} className="space-y-2">
              <p className="text-sm text-fg-muted">
                {t("Check the libraries this viewer should be allowed to open.")}
              </p>
              <div className="grid gap-2 sm:grid-cols-2">
                {setup.data.libraries.map((library) => (
                  <label key={library.id} className="flex items-center gap-2 text-sm">
                    <Input
                      type="checkbox"
                      className="size-4"
                      checked={selected.includes(library.id)}
                      onChange={(event) =>
                        setAllowed(
                          event.currentTarget.checked
                            ? [...selected, library.id]
                            : selected.filter((id) => id !== library.id),
                        )
                      }
                    />
                    {library.name}
                  </label>
                ))}
              </div>
              {!selected.length && !allLibraries ? (
                <p className="text-sm text-warning">
                  {t("Choose at least one library to keep open.")}
                </p>
              ) : null}
              {allLibraries ? (
                <p className="rounded-lg bg-warning-subtle p-3 text-sm text-warning">
                  {t("Can still open every library")}
                </p>
              ) : null}
            </fieldset>
          ) : null}
          {step === 2 ? (
            <div className="space-y-3">
              <label className="flex items-center gap-3">
                <Switch
                  checked={onlyFixed}
                  onChange={(event) => setOnlyFixed(event.currentTarget.checked)}
                />
                {t("Only rows I choose")}
              </label>
              <p className="text-sm text-fg-muted">
                {t(
                  "Rows you choose still follow this viewer’s limits. Review shared rows before adding them to this Home.",
                )}
              </p>
            </div>
          ) : null}
          {step === 3 ? (
            <dl className="space-y-3 rounded-xl border border-border p-4 text-sm">
              <div>
                <dt className="font-medium">
                  {t("{viewer} can open", { viewer: viewerName(viewer) })}
                </dt>
                <dd>{libraryNames.join(", ") || t("No libraries")}</dd>
                {allLibraries ? (
                  <dd className="text-warning">{t("Can still open every library")}</dd>
                ) : null}
              </div>
              <div>
                <dt className="font-medium">{t("Content rating limit")}</dt>
                <dd className={rating ? "" : "text-warning"}>{rating || t("No rating limit")}</dd>
              </div>
              <div>
                <dt className="font-medium">{t("Home")}</dt>
                <dd>
                  {onlyFixed
                    ? t("Rows you chose: {count}", { count: chosenRows })
                    : t("Let Ether add rows")}
                </dd>
              </div>
            </dl>
          ) : null}
        </div>
      )}
    </Drawer>
  );
}
