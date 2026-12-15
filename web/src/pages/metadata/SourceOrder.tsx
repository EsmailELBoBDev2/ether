import { Button } from "@braedonsaunders/appkit-ui";
import { ArrowDown, ArrowUp } from "lucide-react";
import { Link } from "react-router-dom";
import { t } from "../../i18n";

export type SourceChoice = { id: string; label: string; setup?: string; mark?: string };

export function SourceOrder({
  label,
  sources,
  order,
  onChange,
  disabled,
  keepOne,
}: {
  label: string;
  sources: SourceChoice[];
  order: string[];
  onChange: (order: string[]) => void;
  disabled?: boolean;
  keepOne?: boolean;
}) {
  const byId = new Map(sources.map((source) => [source.id, source]));
  const active = order.filter((id) => byId.has(id) && !byId.get(id)?.setup);
  const displayed = [
    ...active.map((id) => byId.get(id)!),
    ...sources.filter(({ id }) => !active.includes(id)),
  ];

  function move(id: string, next: string | undefined) {
    if (next === undefined) return;
    const updated = [...order];
    [updated[order.indexOf(id)], updated[order.indexOf(next)]] = [next, id];
    onChange(updated);
  }

  return (
    <ul aria-label={label} className="divide-y divide-border rounded-lg border border-border">
      {displayed.map(({ id, label: name, setup, mark }) => {
        const index = active.indexOf(id);
        return (
          <li key={id} className="flex min-h-10 items-center justify-between gap-2 px-3 py-1">
            {setup ? (
              <>
                <span className="min-w-0 text-sm">{name}</span>
                <Link
                  className="shrink-0 text-sm font-medium text-primary hover:underline"
                  to={setup}
                >
                  {t("Set up")}
                </Link>
              </>
            ) : (
              <>
                <label className="flex min-w-0 items-center gap-2 text-sm">
                  <input
                    type="checkbox"
                    className="size-4 shrink-0 accent-primary"
                    checked={index >= 0}
                    disabled={disabled || (keepOne && index >= 0 && active.length === 1)}
                    onChange={() =>
                      onChange(index < 0 ? [...order, id] : order.filter((source) => source !== id))
                    }
                  />
                  <span>{name}</span>
                  {mark && mark !== name ? (
                    <span aria-hidden className="rounded bg-surface-2 px-1 text-xs text-fg-muted">
                      {mark}
                    </span>
                  ) : null}
                </label>
                {index >= 0 && active.length > 1 ? (
                  <div className="flex shrink-0">
                    <Button
                      type="button"
                      size="icon"
                      variant="ghost"
                      aria-label={t("Move {source} up", { source: name })}
                      disabled={disabled || index === 0}
                      onClick={() => move(id, active[index - 1])}
                    >
                      <ArrowUp size={14} />
                    </Button>
                    <Button
                      type="button"
                      size="icon"
                      variant="ghost"
                      aria-label={t("Move {source} down", { source: name })}
                      disabled={disabled || index === active.length - 1}
                      onClick={() => move(id, active[index + 1])}
                    >
                      <ArrowDown size={14} />
                    </Button>
                  </div>
                ) : null}
              </>
            )}
          </li>
        );
      })}
    </ul>
  );
}
