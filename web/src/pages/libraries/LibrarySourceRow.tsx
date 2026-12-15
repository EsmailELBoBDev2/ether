import { Input } from "@braedonsaunders/appkit-ui";
import { Check, ChevronRight } from "lucide-react";
import { useId, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { t } from "../../i18n";
import { textOf } from "../../lib/extend";
import { sourceOwner } from "./CatalogueSources";
import type { CatalogueSource } from "./api";

export function LibrarySourceRow({
  icon,
  title,
  description,
  singleLine,
  ...control
}: {
  icon: ReactNode;
  title: string;
  description: string;
  singleLine?: boolean;
} & (
  | { to: string; onClick: () => void }
  | { onClick: () => void; disabled?: boolean; current?: boolean }
)) {
  const titleId = useId();
  const descriptionId = useId();
  const disabled = "disabled" in control && control.disabled;
  const current = "current" in control && control.current;
  const props = {
    className: `flex w-full items-center gap-3 rounded-xl border p-4 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50 ${
      disabled ? "opacity-50" : "cursor-pointer hover:bg-surface-hover"
    } ${current ? "border-primary bg-surface-hover" : "border-border"}`,
    "aria-labelledby": titleId,
    "aria-describedby": descriptionId,
    onClick: control.onClick,
  };
  const content = (
    <>
      <span className="grid size-5 shrink-0 place-items-center" aria-hidden>
        {icon}
      </span>
      <span className="min-w-0 flex-1">
        <span id={titleId} className={`block font-medium ${singleLine ? "truncate" : ""}`}>
          {title}
        </span>
        <span
          id={descriptionId}
          className={`block text-sm text-fg-muted ${singleLine ? "truncate" : ""}`}
        >
          {description}
        </span>
      </span>
      {current ? (
        <Check size={16} className="shrink-0 text-primary" aria-hidden />
      ) : (
        <ChevronRight size={16} className="shrink-0 text-fg-muted" aria-hidden />
      )}
    </>
  );

  return "to" in control ? (
    <Link {...props} to={control.to}>
      {content}
    </Link>
  ) : (
    <button
      {...props}
      type="button"
      disabled={disabled}
      aria-current={current ? "true" : undefined}
    >
      {content}
    </button>
  );
}

export function pickerDescription(source: CatalogueSource) {
  switch (source.id) {
    case "tmdb-movies":
      return t("Every movie on TMDB");
    case "tmdb-tv":
      return t("Every show on TMDB");
    case "manual":
      return t("Titles you add yourself");
    case "stevenlu":
      return t("A public list of movies people are talking about");
  }
  if (source.group === "builtin" && source.enabled === false) return t("Manage in Integrations");
  if (source.group === "collection") return t("Choose a collection");
  if (source.group === "arr") return source.mediaTypes[0] === "show" ? t("TV shows") : t("Movies");
  return textOf(source.descriptor?.hint) || sourceOwner(source);
}

export function LibrarySourcePicker({
  heading,
  search,
  onSearch,
  children,
}: {
  heading?: string;
  search: string;
  onSearch: (value: string) => void;
  children: ReactNode;
}) {
  return (
    <div className="space-y-4">
      {heading ? <p className="font-medium">{heading}</p> : null}
      <Input
        aria-label={t("Search sources")}
        placeholder={t("Search sources")}
        value={search}
        onChange={(event) => onSearch(event.target.value)}
      />
      {children}
    </div>
  );
}
