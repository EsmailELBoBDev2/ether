import { Badge, Button, toast } from "@braedonsaunders/appkit-ui";
import { CheckCircle2, CircleAlert, CircleDashed, SkipForward } from "lucide-react";
import { useEffect, useId, useState } from "react";
import { Drawer } from "../../components/Drawer";
import { ErrorPanel, LoadingRows } from "../../components/feedback";
import { useViewers } from "../../components/pickers";
import { t } from "../../i18n";
import { useLocale } from "../../i18n/react";
import { errorMessage } from "../../lib/api";
import { useAsync } from "../../lib/hooks";
import { loadPluginStaticOptions, usePluginOptions } from "../plugins/options";
import { schemaToFieldGroups } from "../plugins/types";
import { SchemaField, type FieldDef } from "../settings/SchemaForm";
import { librariesApi, type PluginSetup, type SetupStep } from "./api";

function StepIcon({ step }: { step: SetupStep }) {
  if (step.status === "ok") return <CheckCircle2 size={16} aria-hidden />;
  if (step.status === "failed") return <CircleAlert size={16} aria-hidden />;
  if (step.status === "skipped") return <SkipForward size={16} aria-hidden />;
  return <CircleDashed size={16} aria-hidden />;
}

/**
 * Guided setup drawer (spec §8): walks the plugin's declared steps,
 * saving each step's settings through the sealed plugin settings path
 * and running its test. Required steps block the plugin's libraries
 * until they pass or the owner skips them.
 */
export function SetupWizard({ pluginId, onClose }: { pluginId: string; onClose: () => void }) {
  const setup = useAsync((signal) => librariesApi.setup(pluginId, signal), [pluginId]);
  return (
    <Drawer open onClose={onClose} title={t("Plugin setup")} size="lg">
      {setup.loading && !setup.data ? <LoadingRows /> : null}
      {setup.error ? <ErrorPanel error={setup.error} onRetry={() => void setup.reload()} /> : null}
      {setup.data ? (
        <SetupSteps data={setup.data} reload={() => void setup.reload()} onClose={onClose} />
      ) : null}
    </Drawer>
  );
}

function SetupSteps({
  data,
  reload,
  onClose,
}: {
  data: PluginSetup;
  reload: () => void;
  onClose: () => void;
}) {
  const stepLabelId = useId();
  const firstOpen = data.steps.findIndex((s) => s.status !== "ok" && s.status !== "skipped");
  const [active, setActive] = useState(firstOpen === -1 ? 0 : firstOpen);
  const [values, setValues] = useState<Record<string, unknown>>(data.settings);
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [details, setDetails] = useState<Record<string, string>>({});
  useEffect(() => setValues(data.settings), [data.settings]);
  const step: SetupStep | undefined = data.steps[active];
  const schema = data.schema ?? {};
  const { viewers } = useViewers();
  const searchOptions = usePluginOptions(data.pluginId);
  const { locale } = useLocale();
  const { data: options } = useAsync(
    (signal) => loadPluginStaticOptions(data.pluginId, schema, locale, signal),
    [data.pluginId, data.schema, locale],
  );
  const fields = new Map<string, FieldDef>();
  function collect(field: FieldDef) {
    fields.set(field.key, field);
    if (field.kind === "group") field.fields.forEach(collect);
  }
  for (const group of schemaToFieldGroups(schema, values, options ?? {}, viewers)) {
    group.fields.forEach(collect);
  }
  const stepFields = step?.fields ?? [];
  const stepDetail = step ? (details[step.key] ?? step.detail) : "";

  if (!data.steps.length) {
    return <p className="text-sm text-fg-muted">{t("This plugin needs no setup.")}</p>;
  }

  const saveAndTest = async () => {
    if (!step) return;
    setBusy(true);
    setDetails((prev) => ({ ...prev, [step.key]: "" }));
    try {
      const picked: Record<string, unknown> = {};
      for (const k of stepFields) if (k in values) picked[k] = values[k];
      const saved = await librariesApi.saveSetupSettings(data.pluginId, step.key, {
        ...data.settings,
        ...picked,
      });
      if (saved.fieldErrors && Object.keys(saved.fieldErrors).length) {
        setFieldErrors(saved.fieldErrors);
        return;
      }
      setFieldErrors({});
      const res = await librariesApi.testSetupStep(data.pluginId, step.key);
      if (res.fields) setFieldErrors(res.fields);
      setDetails((prev) => ({ ...prev, [step.key]: res.detail || "" }));
      if (res.ok) {
        toast.success(res.detail || t("That worked"));
        reload();
        if (active < data.steps.length - 1) setActive(active + 1);
      } else {
        toast.error(res.detail || t("That did not work yet"));
        reload();
      }
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };

  const skip = async () => {
    if (!step) return;
    setBusy(true);
    try {
      await librariesApi.skipSetupStep(data.pluginId, step.key);
      reload();
      if (active < data.steps.length - 1) setActive(active + 1);
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-4">
      <ol aria-label={t("Setup progress")} className="flex flex-col gap-1.5">
        {data.steps.map((s, i) => (
          <li key={s.key}>
            <button
              type="button"
              className="flex w-full items-center gap-2 rounded-lg border border-transparent px-3 py-2 text-start text-sm font-medium hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50 aria-[current=step]:border-border aria-[current=step]:bg-surface-hover"
              aria-current={i === active ? "step" : undefined}
              onClick={() => setActive(i)}
            >
              <span className="inline-flex shrink-0 text-fg-muted">
                <StepIcon step={s} />
              </span>
              <span id={`${stepLabelId}-${i}`} className="min-w-0 break-words">
                {s.label}
              </span>
              {s.required ? (
                <Badge variant="secondary" className="shrink-0">
                  {t("Required")}
                </Badge>
              ) : null}
            </button>
          </li>
        ))}
      </ol>
      {step ? (
        <section aria-labelledby={`${stepLabelId}-${active}`} className="flex flex-col gap-3">
          {step.hint ? <p className="text-sm text-fg-muted">{step.hint}</p> : null}
          {stepFields.length ? (
            <div className="divide-y divide-border rounded-xl border border-border bg-surface">
              {stepFields.map((key) => {
                const field: FieldDef = fields.get(key) ?? { key, label: key, kind: "text" };
                return (
                  <SchemaField
                    key={key}
                    def={{ ...field, environmentLock: data.settingLocks?.[key] }}
                    path={`settings.${key}`}
                    errors={fieldErrors}
                    searchOptions={searchOptions}
                    value={values[key]}
                    error={fieldErrors[key]}
                    onChange={(v) => setValues((prev) => ({ ...prev, [key]: v }))}
                  />
                );
              })}
            </div>
          ) : (
            <p className="text-sm text-fg-muted">{t("Nothing to fill in for this step.")}</p>
          )}
          {stepDetail ? (
            <p role="status" className="text-sm">
              {stepDetail}
            </p>
          ) : null}
          <div className="flex flex-wrap gap-2">
            <Button disabled={busy} onClick={() => void saveAndTest()}>
              {step.test ? t("Save and test") : t("Save and continue")}
            </Button>
            <Button variant="ghost" disabled={busy} onClick={() => void skip()}>
              {t("Skip for now")}
            </Button>
            {active === data.steps.length - 1 && data.blockers.length === 0 ? (
              <Button variant="outline" onClick={onClose}>
                {t("Done")}
              </Button>
            ) : null}
          </div>
        </section>
      ) : null}
    </div>
  );
}
