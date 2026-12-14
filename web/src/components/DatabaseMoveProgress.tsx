import { Alert, AlertDescription, AlertTitle, Progress } from "@braedonsaunders/appkit-ui";
import { Check, CircleAlert } from "lucide-react";
import { t } from "../i18n";
import type { DatabaseWork } from "../lib/database";
import { LevelBadge } from "./status";

export function DatabaseMoveProgress({
  stage,
  tables = 0,
  total = 0,
  rows = 0,
  state = "running",
  message,
}: DatabaseWork & { state?: "running" | "complete" | "failed"; message?: string }) {
  const steps = [
    { key: "backup", label: t("Back up database") },
    { key: "prepare", label: t("Prepare PostgreSQL") },
    { key: "copy", label: t("Copy data") },
    { key: "verify", label: t("Verify data") },
    { key: "restart", label: t("Restart Ether") },
  ];
  const step = steps.findIndex(({ key }) => key === stage);

  return (
    <div className="space-y-4" aria-live="polite">
      {state === "failed" && (
        <Alert variant="destructive" role="alert">
          <AlertTitle>{t("The database move stopped")}</AlertTitle>
          <AlertDescription>
            {message && <p>{t(message)}</p>}
            <p className="mt-1">{t("Ether is still using SQLite. Your data is safe.")}</p>
          </AlertDescription>
        </Alert>
      )}
      {state === "complete" && <LevelBadge level="ok" label={t("Ether now uses PostgreSQL.")} />}
      <ol className="divide-y divide-border overflow-hidden rounded-lg border border-border">
        {steps.map(({ key, label }, i) => (
          <li
            key={key}
            className="space-y-2 px-4 py-3 text-sm"
            aria-current={i === step && state !== "complete" ? "step" : undefined}
          >
            <div className="flex items-center justify-between gap-3">
              <span className={i === step ? "font-semibold" : "text-fg-muted"}>{label}</span>
              {(i < step || state === "complete") && (
                <Check className="text-success" size={16} aria-label={t("Done")} />
              )}
              {state === "failed" && i === step && (
                <CircleAlert className="text-danger" size={16} aria-label={t("Failed")} />
              )}
              {state === "running" && stage === "copy" && key === "copy" && total > 0 && (
                <span className="tabular-nums text-fg-muted">
                  {t("{done} of {total} tables copied", { done: tables, total })}
                </span>
              )}
            </div>
            {state === "running" && stage === "copy" && key === "copy" && total > 0 && (
              <>
                <Progress aria-label={label} value={(tables / total) * 100} className="h-1.5" />
                {rows > 0 && (
                  <p className="text-xs text-fg-muted">
                    {t("Rows copied in the current table: {count}", { count: rows })}
                  </p>
                )}
              </>
            )}
          </li>
        ))}
      </ol>
    </div>
  );
}
